package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// An Exchange is a line of the history.
type Exchange struct {
	ID         int64
	Sequence   int64 // 0 without one
	Connection int64 // 0 when none was opened
	Base       int64 // the exchange it replays, or 0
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
	Tags []string
	// Rules is what the rules of the proxy did, one sentence each.
	Rules []string
	// Callbacks counts by type what its hooks received.
	Callbacks map[string]int
}

const exchangeColumns = `e.id, coalesce(e.sequence_id, 0), coalesce(e.connection_id, 0), coalesce(e.base_id, 0), e.actor, e.at,
	e.scheme, e.host, e.port, e.method, e.path, e.status, e.type, e.assumed, e.unsent, coalesce(e.outcome, ''),
	e.request_size, e.response_size, coalesce(e.wait, -1),
	(SELECT json_group_array(name) FROM (SELECT name FROM tag WHERE exchange_id = e.id ORDER BY name)), e.rules,
	e.protocol, e.stream, e.reset,
	(SELECT json_group_object(type, n) FROM (SELECT i.type, count(*) AS n FROM hook h JOIN interaction i ON i.hook_id = h.id
		WHERE h.exchange_id = e.id GROUP BY i.type))`

func scanExchange(row interface{ Scan(...any) error }) (Exchange, error) {
	var e Exchange
	var at, wait int64
	var tags, rules, callbacks string
	err := row.Scan(&e.ID, &e.Sequence, &e.Connection, &e.Base, &e.Actor, &at, &e.Scheme, &e.Host, &e.Port, &e.Method, &e.Path,
		&e.Status, &e.Type, &e.Assumed, &e.Unsent, &e.Outcome, &e.RequestSize, &e.ResponseSize, &wait, &tags, &rules,
		&e.Protocol, &e.Stream, &e.Reset, &callbacks)
	if err != nil {
		return e, err
	}
	if callbacks != "{}" {
		if err := json.Unmarshal([]byte(callbacks), &e.Callbacks); err != nil {
			return e, err
		}
	}
	e.At, e.Wait = time.Unix(0, at), time.Duration(wait)
	if rules != "" {
		if err := json.Unmarshal([]byte(rules), &e.Rules); err != nil {
			return e, err
		}
	}
	return e, json.Unmarshal([]byte(tags), &e.Tags)
}

// A Filter selects exchanges. Its zero fields select all.
type Filter struct {
	Host   string // exact, or "*.example.com" for its subdomains, in the form of the scope
	Path   string // a part of the path, ignoring case
	Method string
	Status []Range
	Type   string // a part of the content type
	Size   *Range // of the response body
	Actor  string
	Tag    string
	Unsent *bool
	// Callback keeps those whose hooks received something, or the others.
	Callback *bool
	// Protocol is http/1.1 or h2.
	Protocol string
	// Sequence keeps the exchanges of one sequence.
	Sequence int64
	// Before keeps the exchanges older than this one.
	Before int64
	// Only keeps those of this list, unless it is nil.
	Only []int64
}

// A Range is two bounds, both included.
type Range struct{ Min, Max int64 }

func (f *Filter) where() (string, []any) {
	conditions, args := []string{"1"}, []any{}
	add := func(condition string, values ...any) {
		conditions, args = append(conditions, condition), append(args, values...)
	}
	if parent, wildcard := strings.CutPrefix(f.Host, "*"); wildcard {
		add("length(e.host) > length(?) AND substr(e.host, -length(?)) = ?", parent, parent, parent)
	} else if f.Host != "" {
		add("e.host = ?", f.Host)
	}
	if f.Path != "" {
		add("instr(lower(e.path), lower(?)) > 0", f.Path)
	}
	if f.Method != "" {
		add("e.method = ? COLLATE NOCASE", f.Method)
	}
	if len(f.Status) > 0 {
		var ranges []string
		var bounds []any
		for _, r := range f.Status {
			ranges, bounds = append(ranges, "e.status BETWEEN ? AND ?"), append(bounds, r.Min, r.Max)
		}
		add("("+strings.Join(ranges, " OR ")+")", bounds...)
	}
	if f.Type != "" {
		add("instr(e.type, lower(?)) > 0", f.Type)
	}
	if f.Size != nil {
		add("e.response_size BETWEEN ? AND ?", f.Size.Min, f.Size.Max)
	}
	if f.Actor != "" {
		add("e.actor = ?", f.Actor)
	}
	if f.Tag != "" {
		add("EXISTS (SELECT 1 FROM tag WHERE exchange_id = e.id AND name = ?)", f.Tag)
	}
	if f.Unsent != nil {
		add("(e.unsent <> '') = ?", *f.Unsent)
	}
	if f.Callback != nil {
		add("EXISTS (SELECT 1 FROM hook h JOIN interaction i ON i.hook_id = h.id WHERE h.exchange_id = e.id) = ?", *f.Callback)
	}
	if f.Protocol != "" {
		add("e.protocol = ?", f.Protocol)
	}
	if f.Sequence != 0 {
		add("e.sequence_id = ?", f.Sequence)
	}
	if f.Before != 0 {
		add("e.id < ?", f.Before)
	}
	if f.Only != nil {
		list, _ := json.Marshal(f.Only) // numbers always can be
		add("e.id IN (SELECT value FROM json_each(?))", string(list))
	}
	return strings.Join(conditions, " AND "), args
}

// Search returns the exchanges that match, the last ones first, at most limit.
func (s *Store) Search(ctx context.Context, filter Filter, limit int) ([]Exchange, error) {
	where, args := filter.where()
	rows, err := s.reads.QueryContext(ctx, "SELECT "+exchangeColumns+" FROM exchange e WHERE "+where+" ORDER BY e.id DESC LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []Exchange{}
	for rows.Next() {
		e, err := scanExchange(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, e)
	}
	return all, rows.Err()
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

// A Sequence is a sequence as recorded.
type Sequence struct {
	ID          int64
	Actor       string
	At, End     time.Time // End is zero while it runs
	Scheme      string
	Host        string
	Port        int
	Outcome     string
	Error       string
	Connections []Connection
	Exchanges   []Exchange
}

// A Connection is a connection as recorded.
type Connection struct {
	ID            int64
	Name          string
	Local, Remote string
	Dialed        time.Time
	Connected     time.Time
	Ready         time.Time
	End           time.Time
	TLS           *TLS
	// Protocol is the one spoken with the target, and ClientProtocol with the
	// browser. The second is empty without TLS, or for a sequence.
	Protocol, ClientProtocol string
	Outcome, Error           string
	Steps                    []Step
	// Unparsed is how many bytes were sent in which no request was read.
	Unparsed int64
	// Leftover is the exchange that has what came after the last response
	// expected, or 0.
	Leftover int64
}

// A Step is a step as recorded. The last fields are those of a send.
type Step struct {
	Kind       string
	Detail     StepDetail
	Outcome    string // empty while the sequence runs
	Error      string
	Start, End time.Time
	Responses  int
	Size       int64
	Written    int64 // -1 when unknown
	Writes     int
	Stream     uint32 // that the step opened, in HTTP/2
	Found      StepFinding
}

// Sequence returns one sequence with its steps and its exchanges.
func (s *Store) Sequence(ctx context.Context, id int64) (*Sequence, error) {
	q := Sequence{ID: id}
	// Asked first: results written meanwhile are in the answer.
	unwritten := s.whyUnwritten(id)
	var at, end sql.NullInt64
	err := s.reads.QueryRowContext(ctx, "SELECT actor, at, ended_at, scheme, host, port, coalesce(outcome, ''), error FROM sequence WHERE id = ?", id).
		Scan(&q.Actor, &at, &end, &q.Scheme, &q.Host, &q.Port, &q.Outcome, &q.Error)
	if err != nil {
		return nil, notFound(err)
	}
	q.At, q.End = toTime(at), toTime(end)
	if q.End.IsZero() && unwritten != nil {
		q.Outcome = OutcomeUnwritten
		q.Error = "it is over, and its results cannot be written yet: " + unwritten.Error()
	}
	if q.Connections, err = s.connections(ctx, "c.sequence_id = ? ORDER BY c.position", id); err != nil {
		return nil, err
	}
	for i := range q.Connections {
		if q.Connections[i].Steps, err = s.steps(ctx, q.Connections[i].ID); err != nil {
			return nil, err
		}
	}
	list, err := s.reads.QueryContext(ctx, "SELECT "+exchangeColumns+" FROM exchange e WHERE e.sequence_id = ? ORDER BY e.id", id)
	if err != nil {
		return nil, err
	}
	defer list.Close()
	for list.Next() {
		e, err := scanExchange(list)
		if err != nil {
			return nil, err
		}
		q.Exchanges = append(q.Exchanges, e)
	}
	return &q, list.Err()
}

// Connection returns one connection, without its steps.
func (s *Store) Connection(ctx context.Context, id int64) (*Connection, error) {
	all, err := s.connections(ctx, "c.id = ?", id)
	if err == nil && len(all) == 0 {
		err = ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &all[0], nil
}

func (s *Store) connections(ctx context.Context, where string, args ...any) ([]Connection, error) {
	rows, err := s.reads.QueryContext(ctx, `SELECT c.id, c.name, c.local, c.remote, c.dialed_at, c.connected_at, c.ready_at, c.ended_at, c.tls,
		coalesce(c.outcome, ''), c.error, c.unparsed, coalesce(c.leftover_exchange_id, 0),
		c.protocol, c.client_protocol FROM connection c WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Connection
	for rows.Next() {
		var c Connection
		var dialed, connected, ready, end sql.NullInt64
		var secured sql.NullString
		if err := rows.Scan(&c.ID, &c.Name, &c.Local, &c.Remote, &dialed, &connected, &ready, &end, &secured,
			&c.Outcome, &c.Error, &c.Unparsed, &c.Leftover, &c.Protocol, &c.ClientProtocol); err != nil {
			return nil, err
		}
		c.Dialed, c.Connected, c.Ready, c.End = toTime(dialed), toTime(connected), toTime(ready), toTime(end)
		if secured.Valid {
			if err := json.Unmarshal([]byte(secured.String), &c.TLS); err != nil {
				return nil, err
			}
		}
		all = append(all, c)
	}
	return all, rows.Err()
}

func (s *Store) steps(ctx context.Context, connection int64) ([]Step, error) {
	rows, err := s.reads.QueryContext(ctx, `SELECT t.kind, t.detail, coalesce(t.outcome, ''), t.error, t.started_at, t.ended_at, t.responses,
		coalesce(b.size, 0), coalesce(s.written, -1), coalesce(json_array_length(s.writes), 0), coalesce(s.stream, 0), t.result
		FROM step t LEFT JOIN send s ON s.connection_id = t.connection_id AND s.step = t.position LEFT JOIN blob b ON b.id = s.blob_id
		WHERE t.connection_id = ? ORDER BY t.position`, connection)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Step
	for rows.Next() {
		var t Step
		var detail, found string
		var start, end sql.NullInt64
		if err := rows.Scan(&t.Kind, &detail, &t.Outcome, &t.Error, &start, &end, &t.Responses, &t.Size, &t.Written, &t.Writes, &t.Stream, &found); err != nil {
			return nil, err
		}
		t.Start, t.End = toTime(start), toTime(end)
		if err := json.Unmarshal([]byte(detail), &t.Detail); err != nil {
			return nil, err
		}
		if found != "" {
			if err := json.Unmarshal([]byte(found), &t.Found); err != nil {
				return nil, err
			}
		}
		all = append(all, t)
	}
	return all, rows.Err()
}

// A Note is a comment on an exchange.
type Note struct {
	Actor string
	At    time.Time
	Text  string
}

// Notes returns the comments of an exchange, in their order.
func (s *Store) Notes(ctx context.Context, exchange int64) ([]Note, error) {
	rows, err := s.reads.QueryContext(ctx, "SELECT actor, at, text FROM note WHERE exchange_id = ? ORDER BY id", exchange)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []Note{}
	for rows.Next() {
		var n Note
		var at int64
		if err := rows.Scan(&n.Actor, &at, &n.Text); err != nil {
			return nil, err
		}
		n.At = time.Unix(0, at)
		all = append(all, n)
	}
	return all, rows.Err()
}

// An Annotation is what to add to an exchange, and to remove from it.
type Annotation struct {
	Text  string // a comment, unless empty
	Tag   []string
	Untag []string
}

// Annotate adds a comment and tags to an exchange. The exchange itself does not
// change.
func (s *Store) Annotate(exchange int64, actor string, a Annotation) error {
	return s.update(func(tx *sql.Tx) error {
		now := time.Now().UnixNano()
		if err := tx.QueryRow("SELECT id FROM exchange WHERE id = ?", exchange).Scan(new(int64)); err != nil {
			return notFound(err)
		}
		if a.Text != "" {
			if _, err := insert(tx, "INSERT INTO note (exchange_id, actor, at, text) VALUES (?, ?, ?, ?)", exchange, actor, now, a.Text); err != nil {
				return err
			}
		}
		for _, tag := range a.Untag {
			if _, err := tx.Exec("DELETE FROM tag WHERE exchange_id = ? AND name = ?", exchange, tag); err != nil {
				return err
			}
		}
		for _, tag := range a.Tag {
			if _, err := tx.Exec("INSERT INTO tag (exchange_id, name, actor, at) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING", exchange, tag, actor, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// A Change is one value that a setting took.
type Change struct {
	ID    int64
	Name  string
	Value json.RawMessage
	Actor string
	At    time.Time
}

// Set records the values of some settings, together.
func (s *Store) Set(actor string, values map[string]any) error {
	return s.update(func(tx *sql.Tx) error { return set(tx, actor, values, time.Now().UnixNano()) })
}

func set(tx *sql.Tx, actor string, values map[string]any, now int64) error {
	// In order: the history of the changes reads the same each time.
	for _, name := range slices.Sorted(maps.Keys(values)) {
		text, err := json.Marshal(values[name])
		if err != nil {
			return err
		}
		if _, err := insert(tx, "INSERT INTO setting (name, value, actor, at) VALUES (?, ?, ?, ?)", name, string(text), actor, now); err != nil {
			return err
		}
	}
	return nil
}

// Setting reads the value in force of a setting into value, which stays as it is
// when the setting was never given.
func (s *Store) Setting(ctx context.Context, name string, value any) error {
	var text string
	err := s.reads.QueryRowContext(ctx, "SELECT value FROM setting WHERE name = ? ORDER BY id DESC LIMIT 1", name).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(text), value)
}

// Settings returns the values in force of the settings whose name starts with a
// prefix. One that was removed is there, with the value null.
func (s *Store) Settings(ctx context.Context, prefix string) (map[string]json.RawMessage, error) {
	rows, err := s.reads.QueryContext(ctx, `SELECT name, value FROM setting WHERE id IN
		(SELECT max(id) FROM setting WHERE substr(name, 1, length(?1)) = ?1 GROUP BY name)`, prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := map[string]json.RawMessage{}
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return nil, err
		}
		all[name] = json.RawMessage(value)
	}
	return all, rows.Err()
}

// Changes returns the last changes of settings, the most recent first, at most
// limit of those older than before, or of all when it is 0. left is how many are
// older still.
func (s *Store) Changes(ctx context.Context, before int64, limit int) (all []Change, left int, err error) {
	if before == 0 {
		before = math.MaxInt64
	}
	rows, err := s.reads.QueryContext(ctx, "SELECT id, name, value, actor, at FROM setting WHERE id < ? ORDER BY id DESC LIMIT ?", before, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	all = []Change{}
	for rows.Next() {
		var c Change
		var value string
		var at int64
		if err := rows.Scan(&c.ID, &c.Name, &value, &c.Actor, &at); err != nil {
			return nil, 0, err
		}
		c.Value, c.At = json.RawMessage(value), time.Unix(0, at)
		all = append(all, c)
	}
	if err := rows.Err(); err != nil || len(all) == 0 {
		return all, 0, err
	}
	err = s.reads.QueryRowContext(ctx, "SELECT count(*) FROM setting WHERE id < ?", all[len(all)-1].ID).Scan(&left)
	return all, left, err
}

// rebuildGroup is how many exchanges are rebuilt in one change, so that the
// other changes do not wait for long.
const rebuildGroup = 200

// Rebuild computes again what is derived from the bytes, and returns the number
// of exchanges that changed.
func (s *Store) Rebuild(ctx context.Context) (changed int, err error) {
	for last := int64(0); ; {
		if err := ctx.Err(); err != nil {
			return changed, err
		}
		var ids []int64
		count := 0
		if err := s.update(func(tx *sql.Tx) (err error) {
			count = 0
			if ids, err = column[int64](tx, "SELECT id FROM exchange WHERE id > ? ORDER BY id LIMIT ?", last, rebuildGroup); err != nil {
				return err
			}
			for _, id := range ids {
				n, err := rebuild(ctx, tx, id)
				if err != nil {
					return err
				}
				count += n
			}
			return nil
		}); err != nil {
			return changed, err
		}
		changed += count
		if len(ids) < rebuildGroup {
			return changed, nil
		}
		last = ids[len(ids)-1]
	}
}

func rebuild(ctx context.Context, tx *sql.Tx, id int64) (int, error) {
	var req *engine.Request
	var resp *engine.Response
	var protocol string
	if err := tx.QueryRowContext(ctx, "SELECT protocol FROM exchange WHERE id = ?", id).Scan(&protocol); err != nil {
		return 0, err
	}
	stored, err := request(ctx, tx, id)
	if err == nil && len(stored.Bytes) == 0 && stored.Size > 0 {
		return 0, nil // its bytes were not kept: what is there is all we know
	}
	if err == nil {
		req = parseRequest(protocol, stored.Bytes, stored.Complete)
	} else if !errors.Is(err, ErrNotFound) {
		return 0, err
	}
	all, err := responses(ctx, tx, id)
	if err != nil {
		return 0, err
	}
	if n := len(all); n > 0 && !all[n-1].Interim {
		resp = parseResponse(protocol, all[n-1].Raw(), all[n-1].Method, all[n-1].Complete)
	}
	d := derive(req, resp)
	result, err := tx.Exec("UPDATE exchange SET method = ?1, path = ?2, status = ?3, type = ?4 WHERE id = ?5 AND (method, path, status, type) IS NOT (?1, ?2, ?3, ?4)",
		d.method, d.path, d.status, d.contentType, id)
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	return int(n), err
}
