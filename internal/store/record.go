package store

import (
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"slices"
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
	r.sequence, err = insert(tx, "INSERT INTO sequence (actor, at, scheme, host, port, base_id, call_id, sent_as, changed) VALUES (?, ?, ?, ?, ?, nullif(?, 0), nullif(?, 0), ?, ?)", p.Actor, now, p.Scheme, p.Host, p.Port, p.Base, p.Call, p.As, p.Changed)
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
		v.sequence, err = insert(tx, "INSERT INTO sequence (actor, at, ended_at, scheme, host, port, outcome, error, base_id, call_id, sent_as, changed) VALUES (?, ?, ?, ?, ?, ?, ?, ?, nullif(?, 0), nullif(?, 0), ?, ?)",
			plan.Actor, now, now, plan.Scheme, plan.Host, plan.Port, OutcomeRefused, reason, plan.Base, plan.Call, plan.As, plan.Changed)
		for _, c := range plan.Connections {
			if err == nil {
				err = v.saveUnsent(tx, nil, c, reason)
			}
		}
		return err
	})
	return v.sequence, err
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

func (r *Recording) position(id int64) int { return slices.Index(r.connections, id) }
