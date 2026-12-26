package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// recover completes what was in progress when Voight died, from what was
// recorded of it: the sequences, and the connections of the browser.
func (s *Store) recover() (Recovered, error) {
	var done Recovered
	sequences, err := s.interrupted("SELECT id, actor, at, scheme, host, port, coalesce(base_id, 0) FROM sequence WHERE ended_at IS NULL ORDER BY id")
	if err != nil {
		return done, err
	}
	for _, r := range sequences {
		if err := s.update(r.recover); err != nil {
			return done, err
		}
		done.Sequences++
	}
	browser, err := s.interrupted(`SELECT id, actor, coalesce(ready_at, connected_at, dialed_at, 0), scheme, host, port, 0
		FROM connection WHERE sequence_id IS NULL AND ended_at IS NULL ORDER BY id`)
	if err != nil {
		return done, err
	}
	for _, r := range browser {
		id := r.id
		r.id = 0 // it has no sequence
		if err := s.update(func(tx *sql.Tx) error { return r.recoverBrowser(tx, id, OutcomeInterrupted, interruptedReason) }); err != nil {
			return done, err
		}
		done.Browser++
	}
	// When they ended is not known.
	return done, s.update(func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE call SET ended_at = at, error = ? WHERE ended_at IS NULL", interruptedCall)
		return err
	})
}

func (s *Store) interrupted(query string) ([]*Recording, error) {
	rows, err := s.reads.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []*Recording
	for rows.Next() {
		r := &Recording{store: s}
		var at int64
		if err := rows.Scan(&r.id, &r.plan.Actor, &at, &r.plan.Scheme, &r.plan.Host, &r.plan.Port, &r.plan.Base); err != nil {
			return nil, err
		}
		r.clock.base = time.Unix(0, at)
		all = append(all, r)
	}
	return all, rows.Err()
}

const interruptedReason = "Voight stopped before the end"

func (r *Recording) recover(tx *sql.Tx) error {
	ids, err := column[int64](tx, "SELECT id FROM connection WHERE sequence_id = ? ORDER BY position", r.id)
	if err != nil {
		return err
	}
	last := r.clock.base.UnixNano()
	for _, id := range ids {
		ended, err := r.recoverConnection(tx, id)
		if err != nil {
			return err
		}
		last = max(last, ended)
	}
	_, err = tx.Exec("UPDATE sequence SET ended_at = ?, outcome = ?, error = ? WHERE id = ?",
		last, OutcomeInterrupted, interruptedReason, r.id)
	return err
}

func isHTTP2(tx *sql.Tx, connection int64) (streams bool, err error) {
	err = tx.QueryRow("SELECT protocol = ? FROM connection WHERE id = ?", engine.ProtocolHTTP2, connection).Scan(&streams)
	return streams, err
}

// recoverConnection returns when the last thing recorded happened.
func (r *Recording) recoverConnection(tx *sql.Tx, id int64) (last int64, err error) {
	if streams, err := isHTTP2(tx, id); err != nil {
		return 0, err
	} else if streams {
		return r.recoverStreams(tx, id)
	}
	journal, err := readJournal(tx, id)
	if err != nil {
		return 0, err
	}
	last = max(r.clock.base.UnixNano(), journal.last)
	transcript := engine.Transcript{Received: journal.received.data, Arrivals: journal.received.arrivals()}
	writes := map[int][]write{} // by step
	for _, p := range journal.sent.pieces {
		writes[p.step] = append(writes[p.step], write{Len: int(p.size), Start: p.startedAt, End: p.endedAt})
	}

	type send struct {
		step int
		data []byte
		size int
	}
	var sends []send
	rows, err := tx.Query("SELECT s.step, b.data, b.size FROM send s JOIN blob b ON b.id = s.blob_id WHERE s.connection_id = ? ORDER BY s.id", id)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var s send
		if err := rows.Scan(&s.step, &s.data, &s.size); err != nil {
			return 0, err
		}
		sends = append(sends, s)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if _, err := tx.Exec("UPDATE step SET outcome = ? WHERE connection_id = ?", OutcomeInterrupted, id); err != nil {
		return 0, err
	}
	// A send without all its writes may have left or not: it is kept whole, and
	// its count of bytes stays unknown.
	for _, s := range sends {
		start, done, list := len(transcript.Sent), 0, writes[s.step]
		for i := range list {
			list[i].Offset = start + done
			done += list[i].Len
			transcript.Writes = append(transcript.Writes, engine.Write{
				Offset: list[i].Offset, Len: list[i].Len, Start: time.Unix(0, list[i].Start), End: time.Unix(0, list[i].End),
			})
		}
		var written any
		if len(list) > 0 && done == s.size {
			written = done
			if _, err := tx.Exec("UPDATE step SET outcome = ?, started_at = ?, ended_at = ? WHERE connection_id = ? AND position = ?",
				engine.OutcomeComplete, list[0].Start, list[len(list)-1].End, id, s.step); err != nil {
				return 0, err
			}
		}
		if err := saveWrites(tx, id, s.step, start, written, list); err != nil {
			return 0, err
		}
		// Bytes past those kept are replaced, so that the offsets stay right.
		transcript.Sent = append(append(transcript.Sent, s.data...), make([]byte, s.size-len(s.data))...)
	}
	details, err := column[string](tx, "SELECT detail FROM step WHERE connection_id = ? AND kind = 'read'", id)
	if err != nil {
		return 0, err
	}
	for _, text := range details {
		var detail StepDetail
		if err := json.Unmarshal([]byte(text), &detail); err != nil {
			return 0, err
		}
		transcript.Expected += detail.Responses
	}
	return last, r.saveReading(tx, id, transcript.Read(), OutcomeInterrupted, OutcomeInterrupted, "", last)
}

// recoverBrowser completes a connection of the browser. Its exchanges in progress
// keep their identifiers.
func (r *Recording) recoverBrowser(tx *sql.Tx, id int64, outcome, reason string) error {
	journal, err := readJournal(tx, id)
	if err != nil {
		return err
	}
	ended := max(r.clock.base.UnixNano(), journal.last)
	if ended == 0 {
		ended = time.Now().UnixNano() // nothing is dated
	}
	if streams, err := isHTTP2(tx, id); err != nil {
		return err
	} else if streams {
		if err := r.recoverBrowserStreams(tx, id, outcome); err != nil {
			return err
		}
		return r.saveEnd(tx, id, nil, engine.Reading{}, 0, outcome, reason, ended)
	}
	open, err := openExchanges(tx, id)
	if err != nil {
		return err
	}
	// The requests that wait for the end of their answer, then the one on its way.
	// Those of a browser follow each other: past one whose end was not kept, the
	// others have no answer yet.
	transcript := engine.Transcript{Received: journal.received.data, Arrivals: journal.received.arrivals(), Expected: -1}
	base, cut := journal.sent.start(), tail{response: journal.received.missing()}
	left := false // the last request read is the one in the journal
	for i, e := range open {
		if !e.complete {
			break
		}
		if i == 0 {
			base = e.start
		}
		stored, err := sentBytes(context.Background(), tx, id, e.start, e.start+e.size)
		if err != nil {
			return err
		}
		transcript.Writes = append(transcript.Writes, engine.Write{
			Offset: len(transcript.Sent), Len: len(stored), Start: toTime(e.startedAt), End: toTime(e.endedAt),
		})
		transcript.Sent = append(transcript.Sent, stored...)
		if cut.request = e.size - int64(len(stored)); cut.request > 0 {
			break
		}
	}
	if len(journal.sent.pieces) > 0 && cut.request == 0 {
		left = true
		cut.request = journal.sent.missing()
		transcript.Writes = append(transcript.Writes, journal.sent.writes(len(transcript.Sent))...)
		transcript.Sent = append(transcript.Sent, journal.sent.data...)
	}
	if err := journal.sent.save(tx, id); err != nil {
		return err
	}

	reading := transcript.Read()
	// An answer to nobody that was read as one has its exchange. Without one, it is only
	// what came last, whatever it looks like.
	if n := len(open); n < len(reading.Exchanges) && reading.Exchanges[n].Request == nil {
		first := append(reading.Exchanges[n].Interim, reading.Exchanges[n].Response)[0]
		reading.Leftover, reading.LeftoverAt = transcript.Received[first.Offset:], first.Start
		reading.Exchanges = reading.Exchanges[:n]
	}
	missing := int64(0) // from the end of what came: of a tunnel, or of the last response
	if len(reading.Leftover) > 0 {
		missing, cut.response = cut.response, 0
	}
	var exchanges []int64
	lastRequest, lastResponse := -1, -1
	for i, e := range reading.Exchanges {
		if e.Request != nil {
			lastRequest = i
		}
		if e.Response != nil {
			lastResponse = i
		}
	}
	for i, e := range reading.Exchanges {
		var past tail
		if i == lastRequest {
			past.request = cut.request
			// A whole request whose end was not kept is whole all the same.
			e.Request.Complete = e.Request.Complete || !left
		}
		if i == lastResponse {
			past.response = cut.response
		}
		if e.Request != nil {
			e.Request.Offset += base
		}
		for _, p := range e.Interim {
			p.Offset += journal.received.start()
		}
		if e.Response != nil {
			e.Response.Offset += journal.received.start()
		}
		var known int64
		if i < len(open) {
			known = open[i].id
		}
		var changed sql.NullInt64 // what the browser received, if not the same
		if err := tx.QueryRow("SELECT max(changed_id) FROM response WHERE exchange_id = ? AND interim = 0", known).Scan(&changed); err != nil {
			return err
		}
		exchange, err := r.savePair(tx, id, known, e, outcome, past)
		if err != nil {
			return err
		}
		if changed.Valid {
			if _, err := tx.Exec("UPDATE response SET changed_id = ? WHERE exchange_id = ? AND interim = 0", changed, exchange); err != nil {
				return err
			}
		}
		exchanges = append(exchanges, exchange)
	}
	for _, e := range open[min(len(exchanges), len(open)):] {
		if _, err := tx.Exec("UPDATE exchange SET outcome = ? WHERE id = ?", outcome, e.id); err != nil {
			return err
		}
	}
	return r.saveEnd(tx, id, exchanges, reading, missing, outcome, reason, ended)
}

// An openExchange is an exchange of the browser without an end.
type openExchange struct {
	id, start, size    int64
	complete           bool // the request left whole
	startedAt, endedAt sql.NullInt64
}

func openExchanges(tx *sql.Tx, connection int64) ([]openExchange, error) {
	rows, err := tx.Query(`SELECT e.id, coalesce(q.start, 0), coalesce(q.size, 0), coalesce(q.complete, 0), q.started_at, q.ended_at
		FROM exchange e LEFT JOIN request q ON q.exchange_id = e.id
		WHERE e.connection_id = ? AND e.outcome IS NULL AND e.unsent = '' ORDER BY e.id`, connection)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []openExchange
	for rows.Next() {
		var e openExchange
		if err := rows.Scan(&e.id, &e.start, &e.size, &e.complete, &e.startedAt, &e.endedAt); err != nil {
			return nil, err
		}
		all = append(all, e)
	}
	return all, rows.Err()
}

// A journal is what the table of this name has of a connection.
type journal struct {
	sent, received direction
	last           int64 // when the last thing happened
}

// A direction is the bytes that went one way, which follow each other.
type direction struct {
	pieces []piece
	data   []byte // those kept
}

type piece struct {
	step               int // of the send that has the bytes
	start, size        int64
	kept               int
	startedAt, endedAt int64
}

func readJournal(tx *sql.Tx, connection int64) (*journal, error) {
	rows, err := tx.Query("SELECT outgoing, coalesce(step, 0), start, size, data, started_at, ended_at FROM journal WHERE connection_id = ? ORDER BY id", connection)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var j journal
	for rows.Next() {
		var p piece
		var outgoing bool
		var data []byte
		if err := rows.Scan(&outgoing, &p.step, &p.start, &p.size, &data, &p.startedAt, &p.endedAt); err != nil {
			return nil, err
		}
		j.last = max(j.last, p.endedAt)
		d := &j.received
		if outgoing {
			d = &j.sent
		}
		p.kept = len(data)
		d.pieces, d.data = append(d.pieces, p), append(d.data, data...)
	}
	return &j, rows.Err()
}

// start is the offset of the first byte.
func (d *direction) start() int64 {
	if len(d.pieces) == 0 {
		return 0
	}
	return d.pieces[0].start
}

// missing is how many bytes were not kept, after those that were.
func (d *direction) missing() (n int64) {
	for _, p := range d.pieces {
		n += p.size - int64(p.kept)
	}
	return n
}

func (d *direction) arrivals() []engine.Arrival {
	var all []engine.Arrival
	end := 0
	for _, p := range d.pieces {
		end += p.kept
		all = append(all, engine.Arrival{End: end, At: time.Unix(0, p.startedAt)})
	}
	return all
}

func (d *direction) writes(offset int) []engine.Write {
	var all []engine.Write
	for _, p := range d.pieces {
		all = append(all, engine.Write{Offset: offset, Len: p.kept, Start: time.Unix(0, p.startedAt), End: time.Unix(0, p.endedAt)})
		offset += p.kept
	}
	return all
}

// save records as a send what the browser was sending.
func (d *direction) save(tx *sql.Tx, connection int64) error {
	if len(d.pieces) == 0 {
		return nil
	}
	var writes []write
	for _, p := range d.pieces {
		writes = append(writes, write{Offset: int(p.start), Len: int(p.size), Start: p.startedAt, End: p.endedAt})
	}
	text, err := json.Marshal(writes)
	if err != nil {
		return err
	}
	size := int64(len(d.data)) + d.missing()
	blob, err := putCut(tx, d.data, size)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO send (connection_id, at, start, blob_id, written, writes) VALUES (?, ?, ?, ?, ?, ?)",
		connection, d.pieces[0].startedAt, d.start(), blob, size, string(text))
	return err
}

// column returns the values of a query with one column.
func column[T any](q querier, query string, args ...any) ([]T, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []T{}
	for rows.Next() {
		var value T
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		all = append(all, value)
	}
	return all, rows.Err()
}

type querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}
