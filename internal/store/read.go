package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// An Exchange is a line of the history.
type Exchange struct {
	ID         int64
	Sequence   int64 // 0 without one
	Connection int64 // 0 when none was opened
	Base       int64 // the exchange it replays, or 0
	BasePath   string
	Changed    string // what the replay changed outside of its address
	Actor      string
	At         time.Time
	Scheme     string
	Host       string
	Port       int
	Method     string
	Path       string
	Status     int
	Type       string
	Assumed    bool
	Unsent     string // why nothing left, or empty
	Outcome    string // how the response ended, or empty while it is open
	// Protocol is the one spoken with the target. In HTTP/2, Stream is the number of
	// the stream, and Reset why a side ended it, or empty.
	Protocol string
	Stream   uint32
	Reset    string
	// RequestSize is that of the whole request, ResponseSize that of the body.
	RequestSize, ResponseSize int64
	// Wait is from the last byte sent to the first received, negative when
	// unknown.
	Wait time.Duration
	// Whole is from the last byte sent to the end of the response, negative when unknown.
	Whole time.Duration
	// Gave is from the last byte sent to the end of the wait, for a response that ended by
	// timeout, and Opened how long its connection took to open. Negative when unknown.
	Gave, Opened time.Duration
	Tags         []string
	// Rules is what the rules of the proxy did, one sentence each.
	Rules []string
	// Callbacks counts by type what its hooks received.
	Callbacks map[string]int
}

const exchangeColumns = `e.id, coalesce(e.sequence_id, 0), coalesce(e.connection_id, 0), coalesce(e.base_id, 0),
	coalesce((SELECT b.path FROM exchange b WHERE b.id = e.base_id), ''),
	coalesce((SELECT q.changed FROM sequence q WHERE q.id = e.sequence_id), ''), e.actor, e.at,
	e.scheme, e.host, e.port, e.method, e.path, e.status, e.type, e.assumed, e.unsent, coalesce(e.outcome, ''),
	e.request_size, e.response_size, coalesce(e.wait, -1),
	coalesce(e.wait + (SELECT r.ended_at - r.started_at FROM response r WHERE r.exchange_id = e.id AND r.interim = 0), -1),
	(SELECT json_group_array(name) FROM (SELECT name FROM tag WHERE exchange_id = e.id ORDER BY name)), e.rules,
	e.protocol, e.stream, e.reset,
	(SELECT json_group_object(type, n) FROM (SELECT i.type, count(*) AS n FROM hook h JOIN interaction i ON i.hook_id = h.id
		WHERE h.exchange_id = e.id GROUP BY i.type)),
	CASE e.outcome WHEN 'timeout' THEN coalesce((SELECT min(t.ended_at) - q.ended_at FROM request q JOIN step t ON t.connection_id = e.connection_id
		WHERE q.exchange_id = e.id AND t.outcome = 'timeout' AND t.ended_at >= q.ended_at), -1) ELSE -1 END,
	CASE e.outcome WHEN 'timeout' THEN coalesce((SELECT c.ready_at - c.dialed_at FROM connection c WHERE c.id = e.connection_id), -1) ELSE -1 END`

func scanExchange(row interface{ Scan(...any) error }) (Exchange, error) {
	var e Exchange
	var at, wait, whole, gave, opened int64
	var tags, rules, callbacks string
	err := row.Scan(&e.ID, &e.Sequence, &e.Connection, &e.Base, &e.BasePath, &e.Changed, &e.Actor, &at, &e.Scheme, &e.Host, &e.Port, &e.Method, &e.Path,
		&e.Status, &e.Type, &e.Assumed, &e.Unsent, &e.Outcome, &e.RequestSize, &e.ResponseSize, &wait, &whole, &tags, &rules,
		&e.Protocol, &e.Stream, &e.Reset, &callbacks, &gave, &opened)
	if err != nil {
		return e, err
	}
	if callbacks != "{}" {
		if err := json.Unmarshal([]byte(callbacks), &e.Callbacks); err != nil {
			return e, err
		}
	}
	e.At, e.Wait, e.Whole = time.Unix(0, at), time.Duration(wait), time.Duration(whole)
	e.Gave, e.Opened = time.Duration(gave), time.Duration(opened)
	if rules != "" {
		if err := json.Unmarshal([]byte(rules), &e.Rules); err != nil {
			return e, err
		}
	}
	return e, json.Unmarshal([]byte(tags), &e.Tags)
}

// Exchange returns one exchange.
func (s *Store) Exchange(ctx context.Context, id int64) (Exchange, error) {
	e, err := scanExchange(s.reads.QueryRowContext(ctx, "SELECT "+exchangeColumns+" FROM exchange e WHERE e.id = ?", id))
	return e, notFound(err)
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// Streams tells whether the exchange is of HTTP/2. Its messages are then kept as
// listings: see [engine.List].
func (e *Exchange) Streams() bool { return e.Protocol == engine.ProtocolHTTP2 }

// A Request is the bytes of a request as recorded, or its listing in HTTP/2.
type Request struct {
	Bytes []byte
	// Size is the size of the request. It is larger than Bytes when the end was
	// not kept.
	Size     int64
	Complete bool
	// Listing is true in HTTP/2.
	Listing    bool
	Start, End time.Time
}

// Request returns the request of an exchange, as it left.
func (s *Store) Request(ctx context.Context, exchange int64) (r *Request, err error) {
	err = s.snapshot(ctx, func(tx *sql.Tx) (err error) {
		r, err = request(ctx, tx, exchange)
		return err
	})
	return r, err
}

// snapshot runs reads that see the same state of the file: a message in progress
// moves from the journal to its place when it ends.
func (s *Store) snapshot(ctx context.Context, read func(*sql.Tx) error) error {
	tx, err := s.reads.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return read(tx)
}

// arriving returns the bytes of a message still in the journal, from its first
// one, and how many there are.
func arriving(ctx context.Context, db reader, connection int64, outgoing bool, start int64) (data []byte, size int64, err error) {
	rows, err := db.QueryContext(ctx, "SELECT size, data FROM journal WHERE connection_id = ? AND outgoing = ? AND start >= ? ORDER BY id", connection, outgoing, start)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var n int64
		var piece []byte
		if err := rows.Scan(&n, &piece); err != nil {
			return nil, 0, err
		}
		data, size = append(data, piece...), size+n
	}
	return data, size, rows.Err()
}

func request(ctx context.Context, db reader, exchange int64) (*Request, error) {
	var r Request
	var connection, start, blob, listing, startedAt, endedAt sql.NullInt64
	var stream int64
	var open bool // it is in the journal
	err := db.QueryRowContext(ctx, `SELECT q.connection_id, q.start, q.size, q.blob_id, q.listing_id, q.started_at, q.ended_at, q.complete, e.stream,
		e.protocol = 'h2' AND e.unsent = '' AND q.listing_id IS NULL, e.protocol = 'h2' FROM request q JOIN exchange e ON e.id = q.exchange_id WHERE q.exchange_id = ?`, exchange).
		Scan(&connection, &start, &r.Size, &blob, &listing, &startedAt, &endedAt, &r.Complete, &stream, &open, &r.Listing)
	if err != nil {
		return nil, notFound(err)
	}
	r.Start, r.End = toTime(startedAt), toTime(endedAt)
	if open {
		l, err := readLane(ctx, db, connection.Int64, true, stream, nil)
		r.Bytes, r.Size = append(l.head, l.body...), int64(len(l.head))+l.bodySize
		return &r, err
	}
	if listing.Valid {
		blob = listing
	}
	if !start.Valid {
		err := db.QueryRowContext(ctx, "SELECT data FROM blob WHERE id = ?", blob.Int64).Scan(&r.Bytes)
		return &r, err
	}
	r.Bytes, err = sentBytes(ctx, db, connection.Int64, start.Int64, start.Int64+r.Size)
	if err == nil && len(r.Bytes) == 0 && !endedAt.Valid {
		var size int64
		if r.Bytes, size, err = arriving(ctx, db, connection.Int64, true, start.Int64); size > 0 {
			r.Size = size
		}
	}
	return &r, err
}

// BrowserSide returns what the browser sent, when a rule changed the request, and what
// it received, when one changed the response. A head that announces a body and
// has none means that the body went on unchanged. Both are nil without a change.
func (s *Store) BrowserSide(ctx context.Context, exchange int64) (sent, received *Request, err error) {
	read := func(query string) (*Request, error) {
		var r Request
		err := s.reads.QueryRowContext(ctx, query, exchange).Scan(&r.Bytes, &r.Size, &r.Listing)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return &r, err
	}
	if sent, err = read("SELECT b.data, b.size, (SELECT protocol FROM exchange WHERE id = q.exchange_id) = 'h2' FROM request q JOIN blob b ON b.id = q.blob_id WHERE q.exchange_id = ? AND (SELECT unsent FROM exchange WHERE id = q.exchange_id) = ''"); err != nil {
		return nil, nil, err
	}
	received, err = read("SELECT b.data, b.size, (SELECT protocol FROM exchange WHERE id = r.exchange_id) = 'h2' FROM response r JOIN blob b ON b.id = r.changed_id WHERE r.exchange_id = ? ORDER BY r.id DESC LIMIT 1")
	return sent, received, err
}

// maxNext is how far [Store.Next] looks.
const maxNext = 64 << 10

// Next returns, in HTTP/1.1, the start of what the connection sent after the request of an
// exchange, up to the end of its first line that is not blank, and how much it
// sent in all after it. It tells whether the request stops where it says.
func (s *Store) Next(ctx context.Context, exchange int64) (next []byte, size int64, err error) {
	var connection, end sql.NullInt64
	err = s.reads.QueryRowContext(ctx, "SELECT connection_id, start + size FROM request WHERE exchange_id = ?", exchange).Scan(&connection, &end)
	if err != nil || !end.Valid { // it did not leave, or it is a stream
		return nil, 0, notFound(err)
	}
	var total int64
	err = s.reads.QueryRowContext(ctx, `SELECT s.start + coalesce(s.written, b.size) FROM send s JOIN blob b ON b.id = s.blob_id
		WHERE s.connection_id = ? ORDER BY s.start DESC, s.id DESC LIMIT 1`, connection.Int64).Scan(&total)
	if err != nil {
		return nil, 0, notFound(err)
	}
	if total <= end.Int64 {
		return nil, 0, nil
	}
	err = sent(ctx, s.reads, connection.Int64, end.Int64, min(total, end.Int64+maxNext), func(data []byte) bool {
		next = append(next, data...)
		line := bytes.TrimLeft(next, "\r\n")
		return bytes.IndexByte(line, '\n') < 0
	})
	return next, total - end.Int64, err
}

// sentBytes returns the bytes sent on a connection between two offsets, up to the
// first that was not kept.
func sentBytes(ctx context.Context, db reader, connection, from, to int64) (all []byte, err error) {
	err = sent(ctx, db, connection, from, to, func(data []byte) bool {
		all = append(all, data...)
		return true
	})
	return all, err
}

// sent gives to yield the bytes sent on a connection between two offsets, one
// send after the other, until it returns false or some were not kept.
func sent(ctx context.Context, db reader, connection, from, to int64, yield func([]byte) bool) error {
	// The first send is the last one that starts at from or before: a connection
	// of the browser may have thousands.
	rows, err := db.QueryContext(ctx, `SELECT min(?3, s.start + coalesce(s.written, b.size)) - max(?2, s.start) AS wanted,
		substr(b.data, max(?2 - s.start, 0) + 1, max(min(?3, s.start + coalesce(s.written, b.size)) - max(?2, s.start), 0))
		FROM send s JOIN blob b ON b.id = s.blob_id WHERE s.connection_id = ?1 AND s.start < ?3
		AND s.start >= coalesce((SELECT max(start) FROM send WHERE connection_id = ?1 AND start <= ?2), 0) ORDER BY s.start, s.id`,
		connection, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var wanted int64
		var data []byte
		if err := rows.Scan(&wanted, &data); err != nil {
			return err
		}
		if wanted <= 0 {
			continue
		}
		if !yield(data) || int64(len(data)) < wanted {
			break
		}
	}
	return rows.Err()
}

// A Response is the bytes of a response as recorded, or its listing in HTTP/2, with
// its trailers in the head.
type Response struct {
	Listing bool
	Head    []byte
	Body    []byte // as on the wire
	// Blob identifies the body: two responses with the same body share it. It is 0
	// without a body.
	Blob int64
	// BodySize is larger than Body when the end was not kept.
	BodySize int64
	// Method is that of the request it was read as an answer to.
	Method     string
	Interim    bool
	Complete   bool
	Start, End time.Time
}

// Raw returns the head and the body in one piece.
func (r *Response) Raw() []byte { return append(r.Head[:len(r.Head):len(r.Head)], r.Body...) }

// Responses returns the responses of an exchange, the interim ones first. The one
// in progress is there with what came of it.
func (s *Store) Responses(ctx context.Context, exchange int64) (all []Response, err error) {
	err = s.snapshot(ctx, func(tx *sql.Tx) (err error) {
		all, err = responses(ctx, tx, exchange)
		return err
	})
	return all, err
}

// pagesBack is how many exchanges back [Store.SamePage] looks.
const pagesBack = 5000

// SamePage returns the first exchange among the last ones that got the same body as another
// one, from the same server and with the same status. After a success, it is for another
// path. An error of the client is the same everywhere: only one of the server is looked for.
// It is nil without one.
func (s *Store) SamePage(ctx context.Context, exchange, blob int64) (*Exchange, error) {
	const path = "substr(%[1]s.path, 1, instr(%[1]s.path || '?', '?') - 1)"
	var e Exchange
	err := s.reads.QueryRowContext(ctx, `SELECT o.id, o.path FROM exchange e JOIN exchange o
		ON o.id < e.id AND o.id >= e.id - ? AND o.host = e.host AND o.port = e.port AND o.scheme = e.scheme AND o.status = e.status AND o.response_size = e.response_size
		JOIN response r ON r.exchange_id = o.id AND r.interim = 0 AND r.blob_id = ?
		WHERE e.id = ? AND (e.status >= 500 OR e.status BETWEEN 200 AND 299 AND `+fmt.Sprintf(path, "o")+` <> `+fmt.Sprintf(path, "e")+`) ORDER BY o.id LIMIT 1`,
		pagesBack, blob, exchange).Scan(&e.ID, &e.Path)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

func responses(ctx context.Context, db reader, exchange int64) ([]Response, error) {
	rows, err := db.QueryContext(ctx, `SELECT r.head, b.data, coalesce(b.id, 0), coalesce(b.size, 0), r.method, r.interim, r.complete, r.started_at, r.ended_at,
		r.connection_id, r.start, e.outcome IS NULL, e.stream, e.protocol = 'h2'
		FROM response r JOIN exchange e ON e.id = r.exchange_id LEFT JOIN blob b ON b.id = r.blob_id WHERE r.exchange_id = ? ORDER BY r.id`, exchange)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Response
	var open bool
	var connection, at, stream int64
	for rows.Next() {
		var r Response
		var start, end sql.NullInt64
		if err := rows.Scan(&r.Head, &r.Body, &r.Blob, &r.BodySize, &r.Method, &r.Interim, &r.Complete, &start, &end,
			&connection, &at, &open, &stream, &r.Listing); err != nil {
			return nil, err
		}
		r.Start, r.End = toTime(start), toTime(end)
		all = append(all, r)
	}
	if err := rows.Err(); err != nil || !open || all[len(all)-1].Complete {
		return all, err
	}
	rows.Close()
	last := &all[len(all)-1]
	if stream != 0 {
		if last.Interim {
			return all, nil
		}
		l, err := readLane(ctx, db, connection, false, stream, last.Head)
		last.Head, last.Body, last.BodySize = l.head, l.body, l.bodySize
		return all, err
	}
	data, size, err := arriving(ctx, db, connection, false, at)
	if head := len(last.Head); len(data) > head {
		last.Body, last.BodySize = data[head:], size-int64(head)
	}
	return all, err
}

// A Message is a WebSocket message.
type Message struct {
	Number   int // from 1, in the exchange
	At       time.Time
	Outgoing bool // towards the target
	Opcode   int
	Data     []byte
	Size     int64  // larger than Data when the end was not kept
	Problem  string // why Data is not what the peers read
}

// Messages gives to yield the messages of the WebSocket that an exchange opened,
// from a number, until it returns false.
func (s *Store) Messages(ctx context.Context, exchange int64, from int, yield func(Message) bool) error {
	rows, err := s.reads.QueryContext(ctx, `SELECT m.at, m.outgoing, m.opcode, b.data, b.size, m.problem FROM exchange e
		JOIN message m ON m.connection_id = e.connection_id JOIN blob b ON b.id = m.blob_id
		WHERE e.id = ? AND e.status = 101 ORDER BY m.id LIMIT -1 OFFSET ?`, exchange, max(from-1, 0))
	if err != nil {
		return err
	}
	defer rows.Close()
	for number := max(from, 1); rows.Next(); number++ {
		m := Message{Number: number}
		var at int64
		if err := rows.Scan(&at, &m.Outgoing, &m.Opcode, &m.Data, &m.Size, &m.Problem); err != nil {
			return err
		}
		if m.At = time.Unix(0, at); !yield(m) {
			break
		}
	}
	return rows.Err()
}

// CountMessages returns how many messages the WebSocket of an exchange carried.
func (s *Store) CountMessages(ctx context.Context, exchange int64) (n int, err error) {
	err = s.reads.QueryRowContext(ctx, `SELECT count(*) FROM exchange e JOIN message m ON m.connection_id = e.connection_id WHERE e.id = ? AND e.status = 101`, exchange).Scan(&n)
	return n, err
}

// Gaps returns the times when exchanges of the browser were not recorded, the last
// ones first, among those between two times.
func (s *Store) Gaps(ctx context.Context, after, before time.Time, limit int) ([]Gap, error) {
	since := int64(0)
	if !after.IsZero() {
		since = after.UnixNano()
	}
	rows, err := s.reads.QueryContext(ctx, "SELECT started_at, ended_at, exchanges, reason FROM gap WHERE ended_at >= ? AND started_at <= ? ORDER BY id DESC LIMIT ?", since, before.UnixNano(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Gap
	for rows.Next() {
		var g Gap
		var from, to int64
		if err := rows.Scan(&from, &to, &g.Exchanges, &g.Reason); err != nil {
			return nil, err
		}
		g.From, g.To = time.Unix(0, from), time.Unix(0, to)
		all = append(all, g)
	}
	return all, rows.Err()
}

// A Leftover is what a connection received after the last response expected.
type Leftover struct {
	Bytes []byte
	Size  int64 // larger than Bytes when the end was not kept
	At    time.Time
}

// Leftover returns the leftover that is read with an exchange, or nil: the last
// exchange answered on a connection has it.
func (s *Store) Leftover(ctx context.Context, exchange int64) (*Leftover, error) {
	var l Leftover
	var at sql.NullInt64
	err := s.reads.QueryRowContext(ctx, `SELECT b.data, b.size, c.leftover_at FROM exchange e JOIN connection c ON c.id = e.connection_id
		JOIN blob b ON b.id = c.leftover_id WHERE e.id = ?1 AND c.leftover_exchange_id = ?1`, exchange).Scan(&l.Bytes, &l.Size, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	l.At = toTime(at)
	return &l, err
}

type reader interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}
