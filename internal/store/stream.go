package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// The kinds of the rows of the journal in HTTP/2.
const (
	rowHead     = "head"
	rowTrailers = "trailers"
	rowData     = "data"
	rowReset    = "reset"
)

// A part is a row of the journal in HTTP/2.
type part struct {
	stream   uint32
	kind     string
	data     []byte
	final    bool
	from, to time.Time
}

func newPart(p engine.StreamPart) part {
	r := part{stream: p.Stream, kind: string(p.Kind), final: p.End, from: p.Start, to: p.At}
	switch p.Kind {
	case engine.PartHead:
		r.data = engine.List(p.Fields, nil, nil)
	case engine.PartReset:
		r.data = []byte(p.Reason)
	default:
		r.data = slices.Clone(p.Data)
	}
	return r
}

func (p *part) insert(tx *sql.Tx, connection int64, outgoing bool, size int64, c clock) error {
	data := p.data
	if data == nil {
		data = []byte{}
	}
	_, err := tx.Exec("INSERT INTO journal (connection_id, outgoing, start, size, data, started_at, ended_at, stream, kind, final) VALUES (?, ?, 0, ?, ?, ?, ?, ?, ?, ?)",
		connection, outgoing, size, data, c.at(p.from), c.at(p.to), p.stream, p.kind, p.final)
	return err
}

// read returns what the part says.
func (p *part) read() engine.StreamPart {
	r := engine.StreamPart{Stream: p.stream, Kind: engine.PartKind(p.kind), End: p.final, Start: p.from, At: p.to}
	switch p.kind {
	case rowHead:
		r.Fields, _, _, _ = engine.ReadListing(p.data)
	case rowReset:
		r.Reason = string(p.data)
	default:
		r.Data = p.data
	}
	return r
}

// A lane is what the journal has of a stream, one way.
type lane struct {
	head     []byte // its listing, with the trailers in their place
	body     []byte // what was kept of it
	bodySize int64
}

// readLane reads what the journal has of a stream one way. known is the listing of
// the head, when the journal does not have it.
func readLane(ctx context.Context, db reader, connection int64, outgoing bool, stream int64, known []byte) (lane, error) {
	l := lane{head: known}
	rows, err := db.QueryContext(ctx, "SELECT kind, size, data FROM journal WHERE connection_id = ? AND outgoing = ? AND stream = ? ORDER BY id", connection, outgoing, stream)
	if err != nil {
		return l, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind string
		var size int64
		var data []byte
		if err := rows.Scan(&kind, &size, &data); err != nil {
			return l, err
		}
		switch kind {
		case rowHead:
			l.head = data
		case rowTrailers:
			l.head = withTrailers(l.head, data)
		case rowData:
			l.body, l.bodySize = append(l.body, data...), l.bodySize+size
		}
	}
	return l, rows.Err()
}

// withTrailers returns the listing of a head with trailers, given as a listing too.
func withTrailers(head, trailers []byte) []byte {
	fields, _, _, _ := engine.ReadListing(head)
	last, _, _, _ := engine.ReadListing(trailers)
	return engine.List(fields, last, nil)
}

func dropLane(tx *sql.Tx, connection int64, outgoing bool, stream uint32) error {
	_, err := tx.Exec("DELETE FROM journal WHERE connection_id = ? AND outgoing = ? AND stream = ?", connection, outgoing, stream)
	return err
}

// saveUnsentStreams records the requests of a connection of HTTP/2 that sent
// nothing.
func (r *Recording) saveUnsentStreams(tx *sql.Tx, connection any, plan engine.Connection, reason string) error {
	var sends []streamSend
	streams := plan.Streams()
	for i, step := range plan.Steps {
		if data, sent := sentBy(step); sent {
			sends = append(sends, streamSend{data: data, stream: streams[i]})
		}
	}
	reading := (&engine.StreamTranscript{Sent: plannedParts(sends)}).Read()
	for _, e := range reading.Exchanges {
		id, err := r.saveExchange(tx, connection, 0, engine.Exchange{Request: e.Request}, "", reason, tail{})
		if err != nil {
			return err
		}
		if err := saveUnsentRequest(tx, id, connection, e.Request.Listing(), e.Request.Complete); err != nil {
			return err
		}
	}
	return nil
}

// A streamSend is what a step of a connection of HTTP/2 sends.
type streamSend struct {
	data       []byte // a listing when it has a stream, else frames
	stream     uint32
	start, end time.Time // when it left, if known
}

// plannedParts reads what steps send as if all of it had left.
func plannedParts(sends []streamSend) (all []engine.StreamPart) {
	var frames []byte
	for _, s := range sends {
		if s.stream == 0 {
			frames = append(frames, s.data...) // they share the tables of their blocks
		}
	}
	raw, _ := engine.ReadStreams(frames)
	for _, s := range sends {
		if s.stream == 0 {
			all = append(all, raw...)
			raw = nil
			continue
		}
		fields, trailers, body, _ := engine.ReadListing(s.data)
		head := engine.StreamPart{Stream: s.stream, Kind: engine.PartHead, Fields: fields, Start: s.start, At: s.end}
		all = append(all, head)
		if len(body) > 0 {
			all = append(all, engine.StreamPart{Stream: s.stream, Kind: engine.PartData, Data: body, Start: s.start, At: s.end})
		}
		if len(trailers) > 0 {
			head.Fields = trailers
			all = append(all, head)
		}
		all[len(all)-1].End = true
	}
	return all
}

// recoverStreams completes a connection of a sequence in HTTP/2. A step without its
// writes may have left or not: its request is kept whole.
func (r *Recording) recoverStreams(tx *sql.Tx, id int64) (last int64, err error) {
	last = r.clock.base.UnixNano()
	type span struct {
		writes   []write
		from, to int64
	}
	spans := map[int]*span{}
	transcript := engine.StreamTranscript{}
	rows, err := tx.Query("SELECT outgoing, coalesce(step, -1), start, size, data, started_at, ended_at, stream, kind, final FROM journal WHERE connection_id = ? ORDER BY id", id)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var p part
		var outgoing bool
		var step int
		var start, size, from, to int64
		if err := rows.Scan(&outgoing, &step, &start, &size, &p.data, &from, &to, &p.stream, &p.kind, &p.final); err != nil {
			return 0, err
		}
		last = max(last, to)
		if !outgoing {
			p.from, p.to = time.Unix(0, from), time.Unix(0, to)
			transcript.Received = append(transcript.Received, p.read())
			continue
		}
		if spans[step] == nil {
			spans[step] = &span{from: from}
		}
		s := spans[step]
		s.to = to
		s.writes = append(s.writes, write{Offset: int(start), Len: int(size), Start: from, End: to})
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, err
	}
	if _, err := tx.Exec("UPDATE step SET outcome = ? WHERE connection_id = ?", OutcomeInterrupted, id); err != nil {
		return 0, err
	}
	// The end of a request that was held is that of the release after it.
	released := func(step int) *span {
		var first *span
		at := -1
		for i, s := range spans {
			if i > step && (at < 0 || i < at) {
				if kind := ""; tx.QueryRow("SELECT kind FROM step WHERE connection_id = ? AND position = ?", id, i).Scan(&kind) == nil && kind == "release" {
					first, at = s, i
				}
			}
		}
		return first
	}
	type sent struct {
		streamSend
		step   int
		size   int64
		detail StepDetail
	}
	var sends []sent
	list, err := tx.Query(`SELECT s.step, b.data, b.size, coalesce(s.stream, 0), t.detail FROM send s JOIN blob b ON b.id = s.blob_id
		JOIN step t ON t.connection_id = s.connection_id AND t.position = s.step WHERE s.connection_id = ? ORDER BY s.id`, id)
	if err != nil {
		return 0, err
	}
	defer list.Close()
	for list.Next() {
		var s sent
		var detail string
		if err := list.Scan(&s.step, &s.data, &s.size, &s.stream, &detail); err != nil {
			return 0, err
		}
		if err := json.Unmarshal([]byte(detail), &s.detail); err != nil {
			return 0, err
		}
		sends = append(sends, s)
	}
	if err := errors.Join(list.Err(), list.Close()); err != nil {
		return 0, err
	}
	planned := make([]streamSend, 0, len(sends))
	cut := map[uint32]int64{}
	for _, s := range sends {
		if missing := s.size - int64(len(s.data)); missing > 0 {
			cut[s.stream] = missing
		}
		span := spans[s.step]
		if span == nil {
			planned = append(planned, s.streamSend)
			continue
		}
		done := 0
		for _, w := range span.writes {
			done += w.Len
		}
		var written any // unknown, unless all of the bytes given were written
		if s.stream == 0 && int64(done) == s.size {
			written = done
		}
		if err := saveWrites(tx, id, s.step, span.writes[0].Offset, written, span.writes); err != nil {
			return 0, err
		}
		s.start, s.end = time.Unix(0, span.from), time.Unix(0, span.to)
		if s.detail.Hold {
			if end := released(s.step); end != nil {
				s.end = time.Unix(0, end.to)
			}
		}
		planned = append(planned, s.streamSend)
	}
	transcript.Sent = plannedParts(planned)
	reading := transcript.Read()
	var exchanges []int64
	for _, e := range reading.Exchanges {
		exchange, err := r.savePair(tx, id, 0, e, OutcomeInterrupted, tail{request: cut[e.Stream]})
		if err != nil {
			return 0, err
		}
		exchanges = append(exchanges, exchange)
	}
	return last, r.saveEnd(tx, id, exchanges, reading, 0, OutcomeInterrupted, "", last)
}

// recoverBrowserStreams completes the exchanges in progress on a connection of the
// browser in HTTP/2.
func (r *Recording) recoverBrowserStreams(tx *sql.Tx, id int64, outcome string) error {
	open, err := column[int64](tx, "SELECT id FROM exchange WHERE connection_id = ? AND outcome IS NULL AND unsent = ''", id)
	if err != nil {
		return err
	}
	for _, exchange := range open {
		var stream uint32
		if err := tx.QueryRow("SELECT stream FROM exchange WHERE id = ?", exchange).Scan(&stream); err != nil {
			return err
		}
		if err := finishRequest(tx, id, exchange, stream, whole{size: -1}, nil); err != nil {
			return err
		}
		if err := finishResponse(tx, id, exchange, stream, whole{size: -1}, false); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE exchange SET outcome = ? WHERE id = ?", outcome, exchange); err != nil {
			return err
		}
	}
	return nil
}

// A whole is what is known of a message past what the journal has of it: the size of
// its body, or -1, and a hash, or nil.
type whole struct {
	size int64
	sum  []byte
}

// finishRequest moves the request of a stream from the journal to its place, if it
// is still there. The hash is that of its listing.
func finishRequest(tx *sql.Tx, connection, exchange int64, stream uint32, all whole, end any) error {
	l, err := readLane(context.Background(), tx, connection, true, int64(stream), nil)
	if err != nil || l.head == nil {
		return err
	}
	size := int64(len(l.head)) + max(l.bodySize, all.size)
	blob, err := putMessage(tx, append(l.head[:len(l.head):len(l.head)], l.body...), size, all.sum)
	if err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE request SET listing_id = ?, size = ?, ended_at = coalesce(?, ended_at) WHERE exchange_id = ?", blob, size, end, exchange); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE exchange SET request_size = ? WHERE id = ?", size, exchange); err != nil {
		return err
	}
	return dropLane(tx, connection, true, stream)
}

// finishResponse does the same for the body of a response, and its trailers. The hash
// is that of the body.
func finishResponse(tx *sql.Tx, connection, exchange int64, stream uint32, all whole, complete bool) error {
	var head []byte
	err := tx.QueryRow("SELECT head FROM response WHERE exchange_id = ? AND interim = 0", exchange).Scan(&head)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	l, err := readLane(context.Background(), tx, connection, false, int64(stream), head)
	if err != nil {
		return err
	}
	var blob any
	size := max(l.bodySize, all.size)
	if size > 0 {
		if blob, err = putMessage(tx, l.body, size, all.sum); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE response SET head = ?, blob_id = ?, complete = ?,
		ended_at = max(ended_at, coalesce((SELECT max(ended_at) FROM journal WHERE connection_id = ? AND outgoing = 0 AND stream = ?), 0))
		WHERE exchange_id = ? AND interim = 0`, l.head, blob, complete, connection, stream, exchange); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE exchange SET response_size = ? WHERE id = ?", size, exchange); err != nil {
		return err
	}
	return dropLane(tx, connection, false, stream)
}

// A LiveStream is a request of the browser and its answer in HTTP/2, recorded as
// they happen. As with [Live], the methods that take what goes on return once it is
// in the file.
//
// One goroutine may report the request while another reports the response.
type LiveStream struct {
	live *Live
	id   uint32 // on the side of the target

	mu       sync.Mutex
	x        *liveExchange
	out, in  flow
	trailers bool // of the request: the hash of its listing is not known then
	answered bool // the final response started
	over     bool
}

// Stream starts the record of an exchange on a connection of HTTP/2. fields are
// those of the request, about to leave on a stream. original is the listing of what
// the browser sent, when a rule changed it: its head, and its body when that changed
// too. rules says what the rules did.
func (l *Live) Stream(id uint32, fields []engine.Field, original []byte, rules []string) *LiveStream {
	now := time.Now()
	head := engine.List(fields, nil, nil)
	req := engine.ParseListedRequest(head, false)
	l.mu.Lock()
	if l.conn.lost && l.store.browser.healthy() {
		l.open()
	}
	c := l.conn
	x := &liveExchange{conn: c, known: true, req: req, start: now, head: len(head), rules: rules}
	s := &LiveStream{live: l, id: id, x: x}
	if c.lost {
		x.conn = nil
		l.store.browser.miss(c.why)
		l.mu.Unlock()
		return s
	}
	s.out.begin(MaxBody, 0)
	s.in.begin(MaxBody, 0)
	s.out.take(head, now)
	original = slices.Clone(original)
	row := part{stream: id, kind: rowHead, data: head, from: now, to: now}
	n := l.add(c, len(head)+len(original), func(tx *sql.Tx) (err error) {
		d, at, o := derive(req, nil), l.clock.at(now), l.opened
		x.id, err = insert(tx, `INSERT INTO exchange (connection_id, actor, at, scheme, host, port, request_size, method, path, rules, protocol, stream)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, c.id, o.Actor, at, o.Scheme, o.Host, o.Port, len(head), d.method, d.path, list(rules), engine.ProtocolHTTP2, id)
		if err != nil {
			return err
		}
		var blob any
		if len(original) > 0 {
			if blob, err = putBlob(tx, original); err != nil {
				return err
			}
		}
		if _, err := tx.Exec("INSERT INTO request (exchange_id, connection_id, size, blob_id, started_at, complete) VALUES (?, ?, ?, ?, ?, 0)",
			x.id, c.id, len(head), blob, at); err != nil {
			return err
		}
		x.stored.Store(x.id)
		return row.insert(tx, c.id, true, int64(len(head)), l.clock)
	})
	if n == 0 {
		l.store.browser.miss(c.why)
	}
	l.mu.Unlock()
	l.store.browser.wait(n)
	return s
}

// Exchange returns the number of the exchange, 0 when it is not in the file.
func (s *LiveStream) Exchange() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.x.stored.Load()
}

// record adds a change, and returns its number. The caller holds the lock.
func (s *LiveStream) record(size int, apply func(*sql.Tx) error) uint64 {
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	if !s.x.recorded() {
		return 0
	}
	return s.live.add(s.x.conn, size, apply)
}

// piece adds a piece of a body to the journal.
func (s *LiveStream) piece(f *flow, outgoing bool, data []byte) uint64 {
	p := f.take(data, time.Now())
	if p == nil {
		return 0
	}
	row := part{stream: s.id, kind: rowData, data: p.data, from: p.from, to: p.to}
	return s.record(len(p.data), func(tx *sql.Tx) error {
		return row.insert(tx, s.x.conn.id, outgoing, p.size, s.live.clock)
	})
}

func (s *LiveStream) lastFields(outgoing bool, fields []engine.Field) uint64 {
	now := time.Now()
	row := part{stream: s.id, kind: rowTrailers, data: engine.List(fields, nil, nil), from: now, to: now}
	return s.record(len(row.data), func(tx *sql.Tx) error {
		return row.insert(tx, s.x.conn.id, outgoing, int64(len(row.data)), s.live.clock)
	})
}

// Sending reports a piece of the body about to leave, or the trailers.
func (s *LiveStream) Sending(data []byte, trailers []engine.Field) {
	var n uint64
	s.mu.Lock()
	if len(data) > 0 {
		n = s.piece(&s.out, true, data)
	}
	if len(trailers) > 0 {
		s.trailers = true
		n = max(n, s.lastFields(true, trailers))
	}
	s.mu.Unlock()
	s.live.store.browser.wait(n)
}

// Sent reports that the request has left, whole or not.
func (s *LiveStream) Sent(complete bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.x.sent.IsZero() {
		return
	}
	now := time.Now()
	s.x.sent = now
	all := whole{size: s.out.size() - int64(s.x.head), sum: s.out.sum()}
	if s.trailers {
		all.sum = nil // they are in the listing, before the body
	}
	s.record(0, func(tx *sql.Tx) error {
		if err := finishRequest(tx, s.x.conn.id, s.x.id, s.id, all, s.live.clock.at(now)); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE request SET complete = ? WHERE exchange_id = ?", complete, s.x.id)
		return err
	})
}

// Response reports the head of a response, interim or final, before it goes to the
// browser. changed is the listing of what the browser gets instead when a rule
// changed it: the head, and the body when that changed too.
func (s *LiveStream) Response(head engine.StreamHead, changed []byte, rules []string) {
	s.mu.Lock()
	x, now := s.x, time.Now()
	x.rules = append(x.rules, rules...)
	changed, all := slices.Clone(changed), list(x.rules)
	listing := engine.List(head.Fields, nil, nil)
	resp := engine.ParseListedResponse(listing, methodOf(x.req), false)
	interim := resp.Interim() && !head.End && !s.answered
	s.answered = s.answered || !interim
	wait := int64(0) // it came before the end of the request
	if !x.sent.IsZero() {
		wait = max(0, int64(head.Start.Sub(x.sent)))
	}
	n := s.record(len(listing)+len(changed), func(tx *sql.Tx) error {
		var other any
		if len(changed) > 0 {
			id, err := putBlob(tx, changed)
			if err != nil {
				return err
			}
			other = id
		}
		if _, err := tx.Exec(`INSERT INTO response (exchange_id, connection_id, interim, start, head, changed_id, method, started_at, ended_at, complete)
			VALUES (?, ?, ?, 0, ?, ?, ?, ?, ?, ?)`, x.id, x.conn.id, interim, listing, other, methodOf(x.req), s.live.clock.at(head.Start), s.live.clock.at(now), interim); err != nil {
			return err
		}
		if interim {
			return nil
		}
		d := derive(nil, resp)
		_, err := tx.Exec("UPDATE exchange SET status = ?, type = ?, wait = ?, rules = ? WHERE id = ?", d.status, d.contentType, wait, all, x.id)
		return err
	})
	s.mu.Unlock()
	s.live.store.browser.wait(n)
}

// Receiving reports a piece of the body of the response before it goes to the
// browser. end says that the response ends with it, and with the trailers if any.
func (s *LiveStream) Receiving(data []byte, trailers []engine.Field, end bool) {
	var n uint64
	s.mu.Lock()
	if len(data) > 0 {
		n = s.piece(&s.in, false, data)
	}
	if len(trailers) > 0 {
		n = max(n, s.lastFields(false, trailers))
	}
	if end && !s.over {
		s.over = true
		n = max(n, s.finish(true, string(engine.OutcomeComplete), ""))
	}
	s.mu.Unlock()
	s.live.store.browser.wait(n)
}

func (s *LiveStream) finish(complete bool, outcome, reset string) uint64 {
	all := whole{size: s.in.size(), sum: s.in.sum()}
	return s.record(0, func(tx *sql.Tx) error {
		if err := finishResponse(tx, s.x.conn.id, s.x.id, s.id, all, complete); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE exchange SET outcome = ?, reset = ? WHERE id = ?", outcome, reset, s.x.id)
		return err
	})
}

// Close ends the record. outcome is how the stream ended when its response is not
// whole, and reset why a side ended it, if one did.
func (s *LiveStream) Close(outcome, reset string) {
	s.Sent(false)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.over {
		s.over = true
		s.finish(false, outcome, reset)
	} else if reset != "" {
		s.record(0, func(tx *sql.Tx) error {
			_, err := tx.Exec("UPDATE exchange SET reset = ? WHERE id = ?", reset, s.x.id)
			return err
		})
	}
}
