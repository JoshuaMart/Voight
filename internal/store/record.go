package store

import (
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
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
	// OutcomeUnwritten is a sequence that is over, and whose results cannot be
	// written for now. It is never in the file.
	OutcomeUnwritten = "unwritten"
)

// A Plan is a sequence about to run.
type Plan struct {
	Actor       string
	Scheme      string
	Host        string
	Port        int
	Connections []engine.Connection
	// Base is the exchange that this one replays, or 0.
	Base int64
	// As is the identity that the replay was asked as, or empty.
	As string
	// Call is the call of an agent that made it, or 0.
	Call int64
	// Templates are the bytes of the sends before the names of secrets were
	// replaced, by connection and step.
	Templates map[[2]int][]byte
	// Hooks are those whose addresses are in the bytes. Connection and Step say where,
	// as places in the plan.
	Hooks []PlannedHook
}

// A PlannedHook is a hook that a step is about to send.
type PlannedHook struct {
	Hook
	Connection, Step int
}

// A StepDetail is what a step was asked to do.
type StepDetail struct {
	Name      string  `json:"name,omitzero"`
	Responses int     `json:"responses,omitzero"`
	Split     []int   `json:"split,omitzero"`
	Millis    float64 `json:"ms,omitzero"` // the gap, the sleep, the timeout, or the time before a release
	// Those of HTTP/2: the end of a request is held back, its body does not wait for
	// the window, and the frames that were written.
	Hold         bool     `json:"hold,omitzero"`
	IgnoreWindow bool     `json:"ignore_window,omitzero"`
	Frames       []string `json:"frames,omitzero"`
}

// A StepFinding is what a step of HTTP/2 found.
type StepFinding struct {
	Unsent   int `json:"unsent,omitzero"`   // bytes of the body that did not leave
	Released int `json:"released,omitzero"` // streams that a release ended
	Early    int `json:"early,omitzero"`    // those of them that were answered before
	Packets  int `json:"packets,omitzero"`  // that their ends take, at least
	Bytes    int `json:"bytes,omitzero"`    // of these ends
}

// maxFrames is how many frames of a step are described.
const maxFrames = 20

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
	case engine.Submit:
		return "request", StepDetail{Hold: step.Hold, IgnoreWindow: step.IgnoreWindow}
	case engine.Release:
		settle := step.Settle
		if settle == 0 {
			settle = engine.DefaultSettle
		}
		return "release", StepDetail{Millis: max(millis(settle), 0)}
	case engine.Frames:
		var detail StepDetail
		for i, f := range step.Frames {
			if i == maxFrames {
				detail.Frames = append(detail.Frames, fmt.Sprintf("%d more", len(step.Frames)-i))
				break
			}
			detail.Frames = append(detail.Frames, fmt.Sprintf("%s on stream %d", engine.FrameTypeName(f.Type), f.Stream))
		}
		return "frames", detail
	}
	return "close", StepDetail{}
}

// A saver writes exchanges and the end of their connection. They have the same origin:
// a sequence, or the browser.
type saver struct {
	clock               clock
	sequence            int64 // 0 for the browser
	base                int64 // the exchange that the sequence replays, or 0
	actor, scheme, host string
	port                int
}

// saver returns that of the exchanges of a plan, which has no sequence yet.
func (p *Plan) saver() saver {
	return saver{clock: clock{time.Now()}, base: p.Base, actor: p.Actor, scheme: p.Scheme, host: p.Host, port: p.Port}
}

// A Recording is a sequence being recorded. It observes the engine, so that a
// crash loses nothing of what it reported.
type Recording struct {
	saver
	store       *Store
	plan        Plan
	connections []int64
	failed      func(error)
	received    []int64             // by connection, how many bytes came
	finish      func(*sql.Tx) error // records the results, once they are known

	mu     sync.Mutex
	events []func(*sql.Tx) error // seen, and not in the journal yet
	wake   chan struct{}
	stop   chan struct{}
	over   chan struct{}
}

// Begin records a sequence with all its bytes, and returns once they are on
// disk: nothing may be sent before. It fails while the results of an earlier one
// cannot be written. failed is called when what happens next cannot be recorded.
func (s *Store) Begin(plan Plan, failed func(error)) (*Recording, error) {
	if err := s.writeResults(); err != nil {
		return nil, err
	}
	r := &Recording{
		saver: plan.saver(), store: s, plan: plan, failed: failed,
		received: make([]int64, len(plan.Connections)),
		wake:     make(chan struct{}, 1), stop: make(chan struct{}), over: make(chan struct{}),
	}
	if err := s.update(r.begin); err != nil {
		return nil, err
	}
	go r.flush()
	return r, nil
}

// ID identifies the sequence.
func (r *Recording) ID() int64 { return r.sequence }

func (r *Recording) begin(tx *sql.Tx) (err error) {
	p, now := r.plan, r.clock.at(r.clock.base)
	r.sequence, err = insert(tx, "INSERT INTO sequence (actor, at, scheme, host, port, base_id, call_id, sent_as) VALUES (?, ?, ?, ?, ?, nullif(?, 0), nullif(?, 0), ?)", p.Actor, now, p.Scheme, p.Host, p.Port, p.Base, p.Call, p.As)
	if err != nil {
		return err
	}
	r.connections = nil
	for i, c := range p.Connections {
		id, err := insert(tx, "INSERT INTO connection (sequence_id, position, name, actor, scheme, host, port, protocol) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
			r.sequence, i, c.ID, p.Actor, p.Scheme, p.Host, p.Port, protocolOf(c))
		if err != nil {
			return err
		}
		r.connections = append(r.connections, id)
		start, streams := 0, c.Streams()
		for j, step := range c.Steps {
			kind, detail := describe(step)
			text, err := json.Marshal(detail)
			if err != nil {
				return err
			}
			if _, err := tx.Exec("INSERT INTO step (connection_id, position, kind, detail) VALUES (?, ?, ?, ?)", id, j, kind, string(text)); err != nil {
				return err
			}
			if data, sends := sentBy(step); sends {
				blob, err := putBlob(tx, data)
				if err != nil {
					return err
				}
				var template any
				if data, found := p.Templates[[2]int{i, j}]; found {
					if template, err = putBlob(tx, data); err != nil {
						return err
					}
				}
				if _, err := tx.Exec("INSERT INTO send (connection_id, step, at, start, blob_id, template_id, stream) VALUES (?, ?, ?, ?, ?, ?, nullif(?, 0))", id, j, now, start, blob, template, streams[j]); err != nil {
					return err
				}
				start += len(data)
			}
		}
	}
	for i := range p.Hooks {
		h := &p.Hooks[i]
		if _, err := insertHook(tx, &h.Hook, r.sequence, r.connections[h.Connection], h.Step); err != nil {
			return err
		}
	}
	return nil
}

func protocolOf(c engine.Connection) string {
	if c.Protocol == "" {
		return engine.ProtocolHTTP1
	}
	return c.Protocol
}

// sentBy returns what is kept of a step that sends: its bytes, or the listing of its
// request.
func sentBy(step engine.Step) (data []byte, sends bool) {
	switch step := step.(type) {
	case engine.Send:
		return step.Data, true
	case engine.Submit:
		return engine.List(step.Fields, step.Trailers, step.Body), true
	case engine.Frames:
		for _, f := range step.Frames {
			data = f.Append(data)
		}
		return data, true
	}
	return nil, false
}

// Opened implements [engine.Observer].
func (r *Recording) Opened(connection int, info engine.ConnInfo) {
	r.observe(func(tx *sql.Tx) error { return r.saveInfo(tx, r.connections[connection], info) })
}

// Wrote implements [engine.Observer].
func (r *Recording) Wrote(connection, step int, w engine.Write) {
	r.observe(func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO journal (connection_id, outgoing, step, start, size, started_at, ended_at) VALUES (?, 1, ?, ?, ?, ?, ?)",
			r.connections[connection], step, w.Offset, w.Len, r.clock.at(w.Start), r.clock.at(w.End))
		return err
	})
}

// Received implements [engine.Observer].
func (r *Recording) Received(connection int, data []byte, at time.Time) {
	data = slices.Clone(data)
	start := r.received[connection] // one goroutine reads each connection
	r.received[connection] += int64(len(data))
	r.observe(func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO journal (connection_id, outgoing, start, size, data, started_at, ended_at) VALUES (?, 0, ?, ?, ?, ?, ?)",
			r.connections[connection], start, len(data), data, r.clock.at(at), r.clock.at(at))
		return err
	})
}

// ReceivedPart implements [engine.StreamObserver].
func (r *Recording) ReceivedPart(connection int, part engine.StreamPart) {
	p := newPart(part)
	r.observe(func(tx *sql.Tx) error {
		return p.insert(tx, r.connections[connection], false, int64(len(p.data)), r.clock)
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
		if err := r.write(); err != nil {
			r.failed(err)
			return
		}
	}
}

// write adds to the journal what was seen since the last time. What cannot be
// written waits for the next one.
func (r *Recording) write() error {
	r.mu.Lock()
	events := r.events
	r.events = nil
	r.mu.Unlock()
	if len(events) == 0 {
		return nil
	}
	err := r.store.update(func(tx *sql.Tx) error {
		for _, event := range events {
			if err := event(tx); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		r.mu.Lock()
		r.events = append(events, r.events...)
		r.mu.Unlock()
	}
	return err
}

func (r *Recording) saveInfo(tx *sql.Tx, connection int64, info engine.ConnInfo) error {
	_, err := tx.Exec("UPDATE connection SET local = ?, remote = ?, dialed_at = ?, connected_at = ?, ready_at = ?, tls = ? WHERE id = ?",
		address(info.LocalAddr), address(info.RemoteAddr), r.clock.at(info.DialStart), r.clock.at(info.Connected), r.clock.at(info.Ready),
		newTLS(info.TLS).column(), connection)
	return err
}

func address(a net.Addr) string {
	if a == nil {
		return ""
	}
	return a.String()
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
	// Valid tells whether the system trusts the certificate for this name, and
	// Problem why not. It is absent when nobody checked.
	Valid   *bool  `json:"valid,omitempty"`
	Problem string `json:"problem,omitempty"`
	// Offered is the protocols that a browser proposed.
	Offered []string `json:"offered,omitempty"`
}

func newTLS(state *tls.ConnectionState) *TLS {
	if state == nil {
		return nil
	}
	t := &TLS{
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
	return t
}

// column is the JSON of a handshake, NULL without one.
func (t *TLS) column() any {
	if t == nil {
		return nil
	}
	text, err := json.Marshal(t)
	if err != nil {
		return nil // no field can fail
	}
	return string(text)
}

// Finish records what [engine.Run] returned. After an error, the results are
// kept, and written as soon as they can be: the sequence reads as
// [OutcomeUnwritten] until then.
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
	now := r.clock.at(time.Now())
	r.finish = func(tx *sql.Tx) error {
		outcome := outcome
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
		_, err := tx.Exec("UPDATE sequence SET ended_at = ?, outcome = ?, error = ? WHERE id = ?", now, outcome, reason, r.sequence)
		return err
	}
	err := r.store.update(r.finish)
	if err != nil {
		r.store.keep(r, err)
	}
	return err
}

// abandon records a sequence that sent nothing.
func (r *Recording) abandon(tx *sql.Tx, runErr error) error {
	var dial *engine.DialError
	var limit *engine.StreamLimitError
	errors.As(runErr, &dial)
	errors.As(runErr, &limit)
	for i, c := range r.plan.Connections {
		outcome, reason := engine.OutcomeSkipped, ""
		if dial != nil && dial.Connection == c.ID || limit != nil && limit.Connection == c.ID {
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
	v := plan.saver()
	err := s.update(func(tx *sql.Tx) (err error) {
		now := v.clock.at(v.clock.base)
		v.sequence, err = insert(tx, "INSERT INTO sequence (actor, at, ended_at, scheme, host, port, outcome, error, base_id, call_id, sent_as) VALUES (?, ?, ?, ?, ?, ?, ?, ?, nullif(?, 0), nullif(?, 0), ?)",
			plan.Actor, now, now, plan.Scheme, plan.Host, plan.Port, OutcomeRefused, reason, plan.Base, plan.Call, plan.As)
		for _, c := range plan.Connections {
			if err == nil {
				err = v.saveUnsent(tx, nil, c, reason)
			}
		}
		return err
	})
	return v.sequence, err
}

// saveUnsent records the requests of a connection that sent nothing.
func (v *saver) saveUnsent(tx *sql.Tx, connection any, plan engine.Connection, reason string) error {
	if plan.Protocol == engine.ProtocolHTTP2 {
		return v.saveUnsentStreams(tx, connection, plan, reason)
	}
	var data []byte
	for _, step := range plan.Steps {
		if send, ok := step.(engine.Send); ok {
			data = append(data, send.Data...)
		}
	}
	requests, rest := engine.ParseRequests(data)
	for i, req := range requests {
		if i == engine.MaxRequests-1 && len(rest) > 0 {
			// Nothing else has them.
			req.Raw = append(req.Raw[:len(req.Raw):len(req.Raw)], rest...)
			reason += fmt.Sprintf(" (the last %d bytes of this record are not read as requests)", len(rest))
		}
		exchange, err := v.saveExchange(tx, connection, 0, engine.Exchange{Request: req}, "", reason, tail{})
		if err != nil {
			return err
		}
		if err := saveUnsentRequest(tx, exchange, connection, req.Raw, req.Complete); err != nil {
			return err
		}
	}
	return nil
}

func saveUnsentRequest(tx *sql.Tx, exchange int64, connection any, data []byte, complete bool) error {
	blob, err := putBlob(tx, data)
	if err != nil {
		return err
	}
	if _, err := tx.Exec("INSERT INTO request (exchange_id, connection_id, size, blob_id, complete) VALUES (?, ?, ?, ?, ?)", exchange, connection, len(data), blob, complete); err != nil {
		return err
	}
	return linkHooks(tx, connection, exchange, data)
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
	sent := 0
	for i, step := range c.Steps {
		if _, err := tx.Exec("UPDATE step SET started_at = ?, ended_at = ?, outcome = ?, responses = ?, error = ? WHERE connection_id = ? AND position = ?",
			r.clock.at(step.Start), r.clock.at(step.End), step.Outcome, step.Responses, text(step.Err), id, i); err != nil {
			return err
		}
		planned := r.plan.Connections[r.position(id)].Steps[i]
		if err := saveFinding(tx, id, i, planned, &step); err != nil {
			return err
		}
		data, sends := sentBy(planned)
		if !sends {
			continue
		}
		start, writes := sent, []write{}
		for _, w := range step.Writes {
			sent += w.Len
			writes = append(writes, write{w.Offset, w.Len, r.clock.at(w.Start).(int64), r.clock.at(w.End).(int64)})
		}
		written := sent - start
		if _, ok := planned.(engine.Submit); ok && len(writes) > 0 {
			written = len(data) - step.Unsent
		}
		if err := saveWrites(tx, id, i, start, written, writes); err != nil {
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
	reason := text(c.Err)
	if reason == "" && c.GoAway != nil {
		reason = c.GoAway.Error()
	}
	return r.saveReading(tx, id, c.Reading, string(c.Outcome), ending, reason, r.clock.at(c.EndedAt))
}

func saveFinding(tx *sql.Tx, connection int64, position int, planned engine.Step, step *engine.StepResult) error {
	found := StepFinding{Released: step.Released, Early: step.Early, Packets: step.Packets}
	switch planned.(type) {
	case engine.Submit:
		found.Unsent = step.Unsent
	case engine.Release:
		for _, w := range step.Writes {
			found.Bytes += w.Len
		}
	}
	if found == (StepFinding{}) {
		return nil
	}
	list, err := json.Marshal(found)
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE step SET result = ? WHERE connection_id = ? AND position = ?", string(list), connection, position)
	return err
}

func (r *Recording) position(id int64) int { return slices.Index(r.connections, id) }

func saveWrites(tx *sql.Tx, connection int64, step, start int, written any, writes []write) error {
	list, err := json.Marshal(writes)
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE send SET start = ?, written = ?, writes = ? WHERE connection_id = ? AND step = ?", start, written, string(list), connection, step)
	return err
}

// saveReading records the exchanges of a connection and its end, and forgets its
// journal.
func (v *saver) saveReading(tx *sql.Tx, id int64, reading engine.Reading, outcome, ending, reason string, endedAt any) error {
	var exchanges []int64
	for _, e := range reading.Exchanges {
		exchange, err := v.savePair(tx, id, 0, e, ending, tail{})
		if err != nil {
			return err
		}
		exchanges = append(exchanges, exchange)
	}
	return v.saveEnd(tx, id, exchanges, reading, 0, outcome, reason, endedAt)
}

// saveEnd records the end of a connection, whose exchanges are recorded. missing is how
// many bytes of the leftover were not kept.
func (v *saver) saveEnd(tx *sql.Tx, id int64, exchanges []int64, reading engine.Reading, missing int64, outcome, reason string, endedAt any) error {
	var leftover, with any
	if len(reading.Leftover) > 0 {
		blob, err := putCut(tx, reading.Leftover, int64(len(reading.Leftover))+missing)
		if err != nil {
			return err
		}
		exchange, err := v.leftoverExchange(tx, id, exchanges, reading)
		if err != nil {
			return err
		}
		leftover, with = blob, exchange
	}
	if _, err := tx.Exec(`UPDATE connection SET outcome = ?, error = ?, ended_at = ?, unparsed = ?, leftover_id = ?, leftover_at = ?,
		leftover_exchange_id = ? WHERE id = ?`,
		outcome, reason, endedAt, len(reading.Unparsed), leftover, v.clock.at(reading.LeftoverAt), with, id); err != nil {
		return err
	}
	_, err := tx.Exec("DELETE FROM journal WHERE connection_id = ?", id)
	return err
}

// leftoverExchange returns the exchange that a leftover is read and searched
// with: the last one answered, else the last one. A target that speaks without
// being asked anything gets one, without a request nor a response.
func (v *saver) leftoverExchange(tx *sql.Tx, id int64, exchanges []int64, reading engine.Reading) (int64, error) {
	for i := len(exchanges) - 1; i >= 0; i-- {
		if reading.Exchanges[i].Response != nil {
			return exchanges[i], nil
		}
	}
	if n := len(exchanges); n > 0 {
		return exchanges[n-1], nil
	}
	// The browser may have had its answers long before.
	var answered sql.NullInt64
	if err := tx.QueryRow("SELECT max(exchange_id) FROM response WHERE connection_id = ? AND interim = 0", id).Scan(&answered); err != nil || answered.Valid {
		return answered.Int64, err
	}
	exchange, err := v.saveExchange(tx, id, 0, engine.Exchange{}, OutcomeUnread, "", tail{})
	if err != nil || reading.LeftoverAt.IsZero() {
		return exchange, err
	}
	_, err = tx.Exec("UPDATE exchange SET at = ? WHERE id = ?", v.clock.at(reading.LeftoverAt), exchange)
	return exchange, err
}

// A tail is what a request and a response have past the bytes kept of them. Only
// the journal of the browser drops bytes before the end of a message.
type tail struct{ request, response int64 }

// savePair records an exchange, or completes the one known.
func (v *saver) savePair(tx *sql.Tx, connection, known int64, e engine.Exchange, ending string, cut tail) (int64, error) {
	if e.Response != nil && e.Response.Complete {
		ending = string(engine.OutcomeComplete)
	} else if e.Reset != "" {
		ending = string(engine.OutcomeReset)
	} else if ending == string(engine.OutcomeComplete) {
		ending = OutcomeUnread
	}
	id, err := v.saveExchange(tx, connection, known, e, ending, "", cut)
	if err != nil {
		return 0, err
	}
	if q := e.Request; q != nil && q.Framing == engine.FramingStream {
		listing := q.Listing()
		size := int64(len(listing)) + cut.request
		blob, err := putCut(tx, listing, size)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec("INSERT INTO request (exchange_id, connection_id, listing_id, size, started_at, ended_at, complete) VALUES (?, ?, ?, ?, ?, ?, ?)",
			id, connection, blob, size, v.clock.at(q.Start), v.clock.at(q.End), q.Complete); err != nil {
			return 0, err
		}
		if err := linkHooks(tx, connection, id, listing); err != nil {
			return 0, err
		}
	} else if q != nil {
		if _, err := tx.Exec(`INSERT INTO request (exchange_id, connection_id, start, size, started_at, ended_at, complete) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (exchange_id) DO UPDATE SET start = excluded.start, size = excluded.size, started_at = excluded.started_at,
			ended_at = excluded.ended_at, complete = excluded.complete`,
			id, connection, q.Offset, int64(len(q.Raw))+cut.request, v.clock.at(q.Start), v.clock.at(q.End), q.Complete); err != nil {
			return 0, err
		}
		if err := linkHooks(tx, connection, id, q.Raw); err != nil {
			return 0, err
		}
	}
	responses := e.Interim
	if e.Response != nil {
		responses = append(slices.Clip(responses), e.Response)
	}
	for _, p := range responses {
		var body any
		size := int64(len(p.Body.Bytes))
		if p == e.Response {
			size += cut.response
		}
		if size > 0 {
			if body, err = putCut(tx, p.Body.Bytes, size); err != nil {
				return 0, err
			}
		}
		if _, err := tx.Exec("INSERT INTO response (exchange_id, connection_id, interim, start, head, blob_id, method, started_at, ended_at, complete) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			id, connection, p != e.Response, p.Offset, headOf(p), body, methodOf(e.Request), v.clock.at(p.Start), v.clock.at(p.End), p.Complete); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// headOf returns the bytes of a response before its body, or the listing of them.
func headOf(p *engine.Response) []byte {
	if p.Framing == engine.FramingStream {
		fields, trailers := p.Fields()
		return engine.List(fields, trailers, nil)
	}
	return p.Raw[:p.Body.Offset]
}

func methodOf(req *engine.Request) string {
	if req == nil {
		return ""
	}
	return req.Method.String()
}

// saveExchange records the line of an exchange, or completes the one known.
func (v *saver) saveExchange(tx *sql.Tx, connection any, known int64, e engine.Exchange, outcome, unsent string, cut tail) (int64, error) {
	at := v.clock.at(v.clock.base)
	var requestSize, responseSize int64
	var wait any
	if q := e.Request; q != nil {
		requestSize = int64(sizeOf(q)) + cut.request
		if !q.Start.IsZero() {
			at = v.clock.at(q.Start)
		}
	}
	if p := e.Response; p != nil {
		responseSize = int64(len(p.Body.Bytes)) + cut.response
		if e.Request != nil && !e.Request.End.IsZero() && !p.Start.IsZero() {
			wait = max(0, int64(p.Start.Sub(e.Request.End)))
		} else if e.Request == nil && !p.Start.IsZero() {
			at = v.clock.at(p.Start)
		}
	}
	d := derive(e.Request, e.Response)
	if known != 0 {
		_, err := tx.Exec(`UPDATE exchange SET assumed = ?, outcome = ?, request_size = ?, response_size = ?, wait = ?, method = ?, path = ?, status = ?, type = ? WHERE id = ?`,
			e.Assumed, outcome, requestSize, responseSize, wait, d.method, d.path, d.status, d.contentType, known)
		if err == nil {
			// Its response is written again, now that all is known of it.
			_, err = tx.Exec("DELETE FROM response WHERE exchange_id = ? AND interim = 0", known)
		}
		return known, err
	}
	var sequence, base any // NULL for the browser
	if v.sequence != 0 {
		sequence = v.sequence
	}
	if v.base != 0 {
		base = v.base
	}
	protocol := engine.ProtocolHTTP1
	if e.Request != nil && e.Request.Framing == engine.FramingStream || e.Stream != 0 {
		protocol = engine.ProtocolHTTP2
	}
	return insert(tx, `INSERT INTO exchange (sequence_id, connection_id, base_id, actor, at, scheme, host, port, assumed, unsent, outcome,
		request_size, response_size, wait, method, path, status, type, protocol, stream, reset) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sequence, connection, base, v.actor, at, v.scheme, v.host, v.port, e.Assumed, unsent, outcome,
		requestSize, responseSize, wait, d.method, d.path, d.status, d.contentType, protocol, e.Stream, e.Reset)
}

// sizeOf is that of a request, or of its listing.
func sizeOf(q *engine.Request) int {
	if q.Framing == engine.FramingStream {
		return len(q.Listing())
	}
	return len(q.Raw)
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
