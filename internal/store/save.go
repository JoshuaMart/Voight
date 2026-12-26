package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/JoshuaMart/voight/engine"
)

// A saver writes exchanges and the end of their connection. They have the same origin:
// a sequence, or the browser.
type saver struct {
	clock               clock
	sequence            int64 // 0 for the browser
	base                int64 // the exchange that the sequence replays, or 0
	actor, scheme, host string
	port                int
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
