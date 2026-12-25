package store

import (
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// The outcomes that the engine does not have.
const (
	// OutcomeRefused is a sequence that Voight did not send.
	OutcomeRefused = "refused"
	// OutcomeUnopened is a sequence whose connections could not all open.
	OutcomeUnopened = "unopened"
	// OutcomeInterrupted is a sequence cut by the death of Voight. What it sent
	// after the last write recorded is not known.
	OutcomeInterrupted = "interrupted"
	// OutcomeUnread is an exchange whose response was not awaited to its end: the
	// steps asked for less.
	OutcomeUnread = "unread"
)

// A Plan is a sequence about to run.
type Plan struct {
	Actor       string
	Scheme      string
	Host        string
	Port        int
	Connections []engine.Connection
}

// A StepDetail is what a step was asked to do.
type StepDetail struct {
	Name      string  `json:"name,omitzero"`
	Responses int     `json:"responses,omitzero"`
	Split     []int   `json:"split,omitzero"`
	Millis    float64 `json:"ms,omitzero"` // the gap, the sleep, or the timeout
}

func describe(step engine.Step) (kind string, detail StepDetail) {
	millis := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	switch step := step.(type) {
	case engine.Send:
		return "send", StepDetail{Split: step.Split, Millis: millis(step.Gap)}
	case engine.Read:
		return "read", StepDetail{Responses: step.Responses, Millis: millis(step.Timeout)}
	case engine.Sleep:
		return "sleep", StepDetail{Millis: millis(step.Duration)}
	case engine.Signal:
		return "signal", StepDetail{Name: step.Name}
	case engine.Wait:
		return "wait", StepDetail{Name: step.Name, Millis: millis(step.Timeout)}
	case engine.Barrier:
		return "barrier", StepDetail{Name: step.Name, Millis: millis(step.Timeout)}
	}
	return "close", StepDetail{}
}

// A Recording is a sequence being recorded. It observes the engine, so that a
// crash loses nothing of what it reported.
type Recording struct {
	store       *Store
	clock       clock
	id          int64
	plan        Plan
	connections []int64
	failed      func(error)

	mu     sync.Mutex
	events []func(*sql.Tx) error
	wake   chan struct{}
	stop   chan struct{}
	over   chan struct{}
}

// Begin records a sequence with all its bytes, and returns once they are on
// disk: nothing may be sent before. failed is called when what happens next
// cannot be recorded.
func (s *Store) Begin(plan Plan, failed func(error)) (*Recording, error) {
	r := &Recording{
		store: s, clock: clock{time.Now()}, plan: plan, failed: failed,
		wake: make(chan struct{}, 1), stop: make(chan struct{}), over: make(chan struct{}),
	}
	if err := s.update(r.begin); err != nil {
		return nil, err
	}
	go r.flush()
	return r, nil
}

// ID identifies the sequence.
func (r *Recording) ID() int64 { return r.id }

func (r *Recording) begin(tx *sql.Tx) (err error) {
	p, now := r.plan, r.clock.at(r.clock.base)
	r.id, err = insert(tx, "INSERT INTO sequence (actor, at, scheme, host, port) VALUES (?, ?, ?, ?, ?)", p.Actor, now, p.Scheme, p.Host, p.Port)
	if err != nil {
		return err
	}
	r.connections = nil
	for i, c := range p.Connections {
		id, err := insert(tx, "INSERT INTO connection (sequence_id, position, name, actor, scheme, host, port) VALUES (?, ?, ?, ?, ?, ?, ?)",
			r.id, i, c.ID, p.Actor, p.Scheme, p.Host, p.Port)
		if err != nil {
			return err
		}
		r.connections = append(r.connections, id)
		for j, step := range c.Steps {
			kind, detail := describe(step)
			text, err := json.Marshal(detail)
			if err != nil {
				return err
			}
			if _, err := tx.Exec("INSERT INTO step (connection_id, position, kind, detail) VALUES (?, ?, ?, ?)", id, j, kind, string(text)); err != nil {
				return err
			}
			if send, ok := step.(engine.Send); ok {
				blob, err := putBlob(tx, send.Data)
				if err != nil {
					return err
				}
				if _, err := tx.Exec("INSERT INTO send (connection_id, step, at, blob_id) VALUES (?, ?, ?, ?)", id, j, now, blob); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// Opened implements [engine.Observer].
func (r *Recording) Opened(connection int, info engine.ConnInfo) {
	r.observe(func(tx *sql.Tx) error { return r.saveInfo(tx, r.connections[connection], info) })
}

// Wrote implements [engine.Observer].
func (r *Recording) Wrote(connection, step int, w engine.Write) {
	r.observe(func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO journal (connection_id, step, started_at, ended_at, size) VALUES (?, ?, ?, ?, ?)",
			r.connections[connection], step, r.clock.at(w.Start), r.clock.at(w.End), w.Len)
		return err
	})
}

// Received implements [engine.Observer].
func (r *Recording) Received(connection int, data []byte, at time.Time) {
	data = slices.Clone(data)
	r.observe(func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO journal (connection_id, started_at, ended_at, size, data) VALUES (?, ?, ?, ?, ?)",
			r.connections[connection], r.clock.at(at), r.clock.at(at), len(data), data)
		return err
	})
}

func (r *Recording) observe(event func(*sql.Tx) error) {
	r.mu.Lock()
	r.events = append(r.events, event)
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// flush writes the events as fast as the disk accepts them, without making the
// engine wait.
func (r *Recording) flush() {
	defer close(r.over)
	for {
		select {
		case <-r.wake:
		case <-r.stop:
			return // Finish records everything
		}
		r.mu.Lock()
		events := r.events
		r.events = nil
		r.mu.Unlock()
		err := r.store.update(func(tx *sql.Tx) error {
			for _, event := range events {
				if err := event(tx); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			r.failed(err)
			return
		}
	}
}

func (r *Recording) saveInfo(tx *sql.Tx, connection int64, info engine.ConnInfo) error {
	var local, remote string
	if info.LocalAddr != nil {
		local = info.LocalAddr.String()
	}
	if info.RemoteAddr != nil {
		remote = info.RemoteAddr.String()
	}
	_, err := tx.Exec("UPDATE connection SET local = ?, remote = ?, dialed_at = ?, connected_at = ?, ready_at = ?, tls = ? WHERE id = ?",
		local, remote, r.clock.at(info.DialStart), r.clock.at(info.Connected), r.clock.at(info.Ready), describeTLS(info.TLS), connection)
	return err
}

// TLS is what is kept of a TLS handshake.
type TLS struct {
	Version     string    `json:"version"`
	Cipher      string    `json:"cipher"`
	Protocol    string    `json:"protocol,omitempty"`
	ServerName  string    `json:"server_name,omitempty"`
	Subject     string    `json:"subject,omitempty"`
	Issuer      string    `json:"issuer,omitempty"`
	Names       []string  `json:"names,omitempty"`
	NotBefore   time.Time `json:"not_before,omitzero"`
	NotAfter    time.Time `json:"not_after,omitzero"`
	Fingerprint string    `json:"sha256,omitempty"` // of the certificate
}

func describeTLS(state *tls.ConnectionState) any {
	if state == nil {
		return nil
	}
	t := TLS{
		Version: tls.VersionName(state.Version), Cipher: tls.CipherSuiteName(state.CipherSuite),
		Protocol: state.NegotiatedProtocol, ServerName: state.ServerName,
	}
	if len(state.PeerCertificates) > 0 {
		c := state.PeerCertificates[0]
		hash := sha256.Sum256(c.Raw)
		t.Subject, t.Issuer, t.NotBefore, t.NotAfter = c.Subject.String(), c.Issuer.String(), c.NotBefore, c.NotAfter
		t.Fingerprint = hex.EncodeToString(hash[:])
		t.Names = append(t.Names, c.DNSNames...)
		for _, ip := range c.IPAddresses {
			t.Names = append(t.Names, ip.String())
		}
	}
	text, err := json.Marshal(t)
	if err != nil {
		return nil // no field can fail
	}
	return string(text)
}

// Finish records what [engine.Run] returned. The recording is over, whatever
// the error.
func (r *Recording) Finish(result *engine.Result, runErr error) error {
	close(r.stop)
	<-r.over
	outcome, reason := string(engine.OutcomeComplete), ""
	if runErr != nil {
		reason = runErr.Error()
		outcome = string(engine.OutcomeCancelled)
		if result == nil {
			outcome = OutcomeUnopened
		}
	}
	return r.store.update(func(tx *sql.Tx) error {
		if result == nil {
			if err := r.abandon(tx, runErr); err != nil {
				return err
			}
		} else {
			for i, c := range result.Connections {
				if runErr == nil && c.Outcome == engine.OutcomeTimeout {
					outcome = string(engine.OutcomeTimeout)
				}
				if err := r.saveConnection(tx, r.connections[i], &c); err != nil {
					return err
				}
			}
		}
		_, err := tx.Exec("UPDATE sequence SET ended_at = ?, outcome = ?, error = ? WHERE id = ?", r.clock.at(time.Now()), outcome, reason, r.id)
		return err
	})
}

// abandon records a sequence that sent nothing.
func (r *Recording) abandon(tx *sql.Tx, runErr error) error {
	var dial *engine.DialError
	errors.As(runErr, &dial)
	for i, c := range r.plan.Connections {
		outcome, reason := engine.OutcomeSkipped, ""
		if dial != nil && dial.Connection == c.ID {
			outcome, reason = engine.OutcomeFailed, runErr.Error()
		}
		id := r.connections[i]
		if _, err := tx.Exec("UPDATE connection SET outcome = ?, error = ?, ended_at = ? WHERE id = ?", outcome, reason, r.clock.at(time.Now()), id); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE step SET outcome = ? WHERE connection_id = ?", engine.OutcomeSkipped, id); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE send SET written = 0, writes = '[]' WHERE connection_id = ?", id); err != nil {
			return err
		}
		if err := r.saveUnsent(tx, id, c, runErr.Error()); err != nil {
			return err
		}
	}
	return nil
}

// Refuse records a sequence that Voight does not send, with the reason, and
// returns its identifier.
func (s *Store) Refuse(plan Plan, reason string) (int64, error) {
	r := &Recording{store: s, clock: clock{time.Now()}, plan: plan}
	err := s.update(func(tx *sql.Tx) (err error) {
		now := r.clock.at(r.clock.base)
		r.id, err = insert(tx, "INSERT INTO sequence (actor, at, ended_at, scheme, host, port, outcome, error) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
			plan.Actor, now, now, plan.Scheme, plan.Host, plan.Port, OutcomeRefused, reason)
		for _, c := range plan.Connections {
			if err == nil {
				err = r.saveUnsent(tx, nil, c, reason)
			}
		}
		return err
	})
	return r.id, err
}

// saveUnsent records the requests of a connection that sent nothing.
func (r *Recording) saveUnsent(tx *sql.Tx, connection any, plan engine.Connection, reason string) error {
	var data []byte
	for _, step := range plan.Steps {
		if send, ok := step.(engine.Send); ok {
			data = append(data, send.Data...)
		}
	}
	requests, _ := engine.ParseRequests(data)
	for _, req := range requests {
		exchange, err := r.saveExchange(tx, connection, engine.Exchange{Request: req}, "", reason)
		if err != nil {
			return err
		}
		blob, err := putBlob(tx, req.Raw)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO request (exchange_id, connection_id, size, blob_id, complete) VALUES (?, ?, ?, ?, ?)",
			exchange, connection, len(req.Raw), blob, req.Complete); err != nil {
			return err
		}
	}
	return nil
}

// A write is an [engine.Write] in the column send.writes. Its offset is in the
// bytes sent on the connection.
type write struct {
	Offset int   `json:"offset"`
	Len    int   `json:"len"`
	Start  int64 `json:"start"`
	End    int64 `json:"end"`
}

// saveConnection records all that happened on a connection, and forgets what
// was observed of it.
func (r *Recording) saveConnection(tx *sql.Tx, id int64, c *engine.ConnectionResult) error {
	if err := r.saveInfo(tx, id, c.Info); err != nil {
		return err
	}
	for i, step := range c.Steps {
		if _, err := tx.Exec("UPDATE step SET started_at = ?, ended_at = ?, outcome = ?, responses = ?, error = ? WHERE connection_id = ? AND position = ?",
			r.clock.at(step.Start), r.clock.at(step.End), step.Outcome, step.Responses, text(step.Err), id, i); err != nil {
			return err
		}
		if _, ok := r.plan.Connections[r.position(id)].Steps[i].(engine.Send); !ok {
			continue
		}
		written, writes := 0, []write{}
		for _, w := range step.Writes {
			written += w.Len
			writes = append(writes, write{w.Offset, w.Len, r.clock.at(w.Start).(int64), r.clock.at(w.End).(int64)})
		}
		if err := saveWrites(tx, id, i, written, writes); err != nil {
			return err
		}
	}
	// A response that is not whole ended like the last read of the connection.
	ending := string(c.Outcome)
	for i, step := range c.Steps {
		if _, ok := r.plan.Connections[r.position(id)].Steps[i].(engine.Read); ok && step.Outcome != engine.OutcomeComplete && step.Outcome != engine.OutcomeSkipped {
			ending = string(step.Outcome)
		}
	}
	return r.saveReading(tx, id, c.Reading, string(c.Outcome), ending, text(c.Err), r.clock.at(c.EndedAt))
}

func (r *Recording) position(id int64) int { return slices.Index(r.connections, id) }

func saveWrites(tx *sql.Tx, connection int64, step int, written any, writes []write) error {
	list, err := json.Marshal(writes)
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE send SET written = ?, writes = ? WHERE connection_id = ? AND step = ?", written, string(list), connection, step)
	return err
}

func (r *Recording) saveReading(tx *sql.Tx, id int64, reading engine.Reading, outcome, ending, reason string, endedAt any) error {
	for _, e := range reading.Exchanges {
		if err := r.savePair(tx, id, e, ending); err != nil {
			return err
		}
	}
	var leftover any
	if len(reading.Leftover) > 0 {
		blob, err := putBlob(tx, reading.Leftover)
		if err != nil {
			return err
		}
		leftover = blob
	}
	if _, err := tx.Exec("UPDATE connection SET outcome = ?, error = ?, ended_at = ?, leftover_id = ?, leftover_at = ? WHERE id = ?",
		outcome, reason, endedAt, leftover, r.clock.at(reading.LeftoverAt), id); err != nil {
		return err
	}
	_, err := tx.Exec("DELETE FROM journal WHERE connection_id = ?", id)
	return err
}

func (r *Recording) savePair(tx *sql.Tx, connection int64, e engine.Exchange, ending string) error {
	if e.Response != nil && e.Response.Complete {
		ending = string(engine.OutcomeComplete)
	} else if ending == string(engine.OutcomeComplete) {
		ending = OutcomeUnread
	}
	id, err := r.saveExchange(tx, connection, e, ending, "")
	if err != nil {
		return err
	}
	if q := e.Request; q != nil {
		if _, err := tx.Exec("INSERT INTO request (exchange_id, connection_id, start, size, started_at, ended_at, complete) VALUES (?, ?, ?, ?, ?, ?, ?)",
			id, connection, q.Offset, len(q.Raw), r.clock.at(q.Start), r.clock.at(q.End), q.Complete); err != nil {
			return err
		}
	}
	responses := e.Interim
	if e.Response != nil {
		responses = append(slices.Clip(responses), e.Response)
	}
	for _, p := range responses {
		var body any
		if len(p.Body.Bytes) > 0 {
			if body, err = putBlob(tx, p.Body.Bytes); err != nil {
				return err
			}
		}
		if _, err := tx.Exec("INSERT INTO response (exchange_id, connection_id, interim, start, head, blob_id, method, started_at, ended_at, complete) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			id, connection, p != e.Response, p.Offset, p.Raw[:p.Body.Offset], body, methodOf(e.Request), r.clock.at(p.Start), r.clock.at(p.End), p.Complete); err != nil {
			return err
		}
	}
	return nil
}

func methodOf(req *engine.Request) string {
	if req == nil {
		return ""
	}
	return req.Method.String()
}

func (r *Recording) saveExchange(tx *sql.Tx, connection any, e engine.Exchange, outcome, unsent string) (int64, error) {
	at := r.clock.at(r.clock.base)
	var requestSize, responseSize int
	var wait any
	if q := e.Request; q != nil {
		requestSize = len(q.Raw)
		if !q.Start.IsZero() {
			at = r.clock.at(q.Start)
		}
	}
	if p := e.Response; p != nil {
		responseSize = len(p.Body.Bytes)
		if e.Request != nil && !e.Request.End.IsZero() && !p.Start.IsZero() {
			wait = max(0, int64(p.Start.Sub(e.Request.End)))
		} else if e.Request == nil && !p.Start.IsZero() {
			at = r.clock.at(p.Start)
		}
	}
	d := derive(e.Request, e.Response)
	return insert(tx, `INSERT INTO exchange (sequence_id, connection_id, actor, at, scheme, host, port, assumed, unsent, outcome,
		request_size, response_size, wait, method, path, status, type) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.id, connection, r.plan.Actor, at, r.plan.Scheme, r.plan.Host, r.plan.Port, e.Assumed, unsent, outcome,
		requestSize, responseSize, wait, d.method, d.path, d.status, d.contentType)
}

// derived is the columns that a better parser may change.
type derived struct {
	method, path string
	status       int
	contentType  string
}

func derive(req *engine.Request, resp *engine.Response) derived {
	var d derived
	if req != nil {
		d.method, d.path = req.Method.String(), req.Target.String()
	}
	if resp != nil {
		d.status = resp.Status
		if types := resp.Lookup("Content-Type"); len(types) > 0 {
			kind, _, _ := strings.Cut(types[0].Value.String(), ";")
			d.contentType = strings.ToLower(strings.TrimSpace(kind))
		}
	}
	return d
}

func text(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
