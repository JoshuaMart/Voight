package store

import (
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"hash"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// The outcomes of the exchanges of a browser that the engine does not have.
const (
	// OutcomeClientClosed is an exchange that the browser gave up. Its response may
	// be whole all the same: a target may answer once the browser has left.
	OutcomeClientClosed = "client-closed"
	// OutcomeUnrecorded is an exchange whose end was not recorded: the disk took
	// nothing more.
	OutcomeUnrecorded = "unrecorded"
)

// sizeStep is how many bytes go by before the journal counts them, once a message
// is past what is kept.
const sizeStep = 4 << 20

// An Opened is a connection that the live proxy opened for a browser.
type Opened struct {
	Actor  string
	Scheme string
	Host   string
	Port   int
	Info   engine.ConnInfo
	// Protocol is the one spoken on both sides. An empty one is HTTP/1.1.
	Protocol string
	// Client is the TLS state on the browser's side, nil without TLS, and Offered
	// the protocols that the browser proposed.
	Client  *tls.ConnectionState
	Offered []string
	// Certificate is what is wrong with the certificate of the target. It is empty
	// for a valid one, and nil when nobody checked.
	Certificate *string
}

// A Live is a connection of the browser, recorded as it happens. It pairs the
// nth request with the nth response, except in HTTP/2: see [Live.Stream].
//
// The methods that take bytes return once these are in the file, so that nothing
// reaches the target or the browser without a trace, whenever Voight dies. When
// the disk takes nothing, they return at once.
//
// One goroutine reports the requests while another reports the responses.
type Live struct {
	saver
	store  *Store
	opened Opened

	mu        sync.Mutex
	conn      *liveConn       // replaced when a new record starts after a gap
	waiting   []*liveExchange // without their final response, in their order
	sending   *liveExchange   // whose request is leaving
	receiving *liveExchange   // whose final response is coming
	tunnel    *liveExchange   // that turned the connection into something else
	last      *liveExchange   // the last one answered
	doubt     bool            // the pairing is not certain any more
	left      bool            // the browser has closed its side
}

// A liveConn is a connection in the file.
type liveConn struct {
	id       int64 // set by the writer, for the changes that follow
	lost     bool  // nothing more is recorded of it
	why      error // it is lost
	out, in  flow
	unparsed int64
}

type liveExchange struct {
	// stored is id, for whoever is not the writer. It is 0 until the row is there.
	stored atomic.Int64
	id     int64     // set by the writer
	conn   *liveConn // nil when it is not recorded
	known  bool      // its insertion is in the queue
	req    *engine.Request
	start  time.Time // of the request
	sent   time.Time // its end, zero before
	head   int       // size of that of the response, or of the request in HTTP/2
	rules  []string
}

func (x *liveExchange) recorded() bool { return x != nil && x.conn != nil && !x.conn.lost }

// A flow is what goes one way on a connection. It counts the message in progress.
type flow struct {
	total int64 // bytes so far
	start int64 // where the message starts
	limit int64 // how many of its bytes are kept
	skip  int   // bytes to come that are not hashed
	hash  hash.Hash
	// Bytes that the journal does not count yet.
	dropped   int64
	droppedAt time.Time
}

func (f *flow) begin(limit int64, skip int) {
	*f = flow{total: f.total, start: f.total, limit: limit, skip: skip, hash: sha256.New()}
}

// A pieceOf is a row of the journal.
type pieceOf struct {
	start, size int64
	data        []byte
	from, to    time.Time
}

// take counts bytes, and returns the piece to write in the journal if any.
func (f *flow) take(data []byte, now time.Time) *pieceOf {
	if f.hash != nil {
		skipped := min(f.skip, len(data))
		f.skip -= skipped
		f.hash.Write(data[skipped:])
	}
	at := f.total
	f.total += int64(len(data))
	kept := min(max(f.start+f.limit-at, 0), int64(len(data)))
	if kept > 0 {
		return &pieceOf{start: at, size: int64(len(data)), data: slices.Clone(data[:kept]), from: now, to: now}
	}
	if f.dropped == 0 {
		f.droppedAt = now
	}
	if f.dropped += int64(len(data)); f.dropped < sizeStep {
		return nil
	}
	p := &pieceOf{start: f.total - f.dropped, size: f.dropped, data: []byte{}, from: f.droppedAt, to: now}
	f.dropped = 0
	return p
}

// size is that of the message so far.
func (f *flow) size() int64 { return f.total - f.start }

func (f *flow) sum() []byte {
	if f.hash == nil {
		return nil
	}
	return f.hash.Sum(nil)
}

// Live starts the record of a connection that just opened.
func (s *Store) Live(o Opened) *Live {
	l := &Live{saver: saver{clock: clock{time.Now()}, actor: o.Actor, scheme: o.Scheme, host: o.Host, port: o.Port}, store: s, opened: o}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.open()
	return l
}

func (l *Live) open() {
	c := &liveConn{}
	l.conn = c
	secured, client := newTLS(l.opened.Info.TLS), newTLS(l.opened.Client)
	if secured != nil && l.opened.Certificate != nil {
		valid := *l.opened.Certificate == ""
		secured.Valid, secured.Problem = &valid, *l.opened.Certificate
	}
	protocol, side := l.opened.Protocol, l.opened.Protocol
	if protocol == "" {
		protocol = engine.ProtocolHTTP1
	}
	if client != nil {
		client.Offered = l.opened.Offered
		if side == "" {
			side = client.Protocol
		}
	}
	l.add(c, 0, func(tx *sql.Tx) (err error) {
		o, info := l.opened, l.opened.Info
		c.id, err = insert(tx, `INSERT INTO connection (actor, scheme, host, port, protocol, client_protocol, local, remote, dialed_at, connected_at, ready_at, tls, client_tls)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, o.Actor, o.Scheme, o.Host, o.Port, protocol, side, address(info.LocalAddr), address(info.RemoteAddr),
			l.clock.at(info.DialStart), l.clock.at(info.Connected), l.clock.at(info.Ready), secured.column(), client.column())
		return err
	})
}

// add gives a change to the queue. The caller holds the lock.
func (l *Live) add(c *liveConn, size int, apply func(*sql.Tx) error) (number uint64) {
	if c.lost {
		return 0
	}
	number, taken := l.store.browser.add(event{size: size, apply: apply, lost: func(err error) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.lose(c, err)
	}}, false)
	if !taken {
		l.lose(c, errSlowDisk)
	}
	return number
}

// lose stops the record of a connection. What the file has of it is completed as
// after a crash, once the disk takes it.
func (l *Live) lose(c *liveConn, why error) {
	if c.lost {
		return
	}
	c.lost, c.why = true, why
	l.store.browser.add(event{lost: func(error) {}, apply: func(tx *sql.Tx) error {
		if c.id == 0 {
			return nil
		}
		return l.recoverBrowser(tx, c.id, OutcomeUnrecorded, "the end was not recorded: the disk took nothing more")
	}}, true)
}

// insertPiece adds a row to the journal.
func (l *Live) insertPiece(tx *sql.Tx, c *liveConn, outgoing bool, p *pieceOf) error {
	if p == nil {
		return nil
	}
	_, err := tx.Exec("INSERT INTO journal (connection_id, outgoing, start, size, data, started_at, ended_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		c.id, outgoing, p.start, p.size, p.data, l.clock.at(p.from), l.clock.at(p.to))
	return err
}

// collect takes the bytes of a message out of the journal.
func collect(tx *sql.Tx, connection int64, outgoing bool) ([]byte, error) {
	parts, err := column[[]byte](tx, "SELECT data FROM journal WHERE connection_id = ? AND outgoing = ? ORDER BY id", connection, outgoing)
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec("DELETE FROM journal WHERE connection_id = ? AND outgoing = ?", connection, outgoing)
	return slices.Concat(parts...), err
}

// putMessage stores the bytes kept of a message of this size and hash.
func putMessage(tx *sql.Tx, kept []byte, size int64, sum []byte) (int64, error) {
	if size == int64(len(kept)) || sum == nil {
		return putCut(tx, kept, size)
	}
	var id int64
	err := tx.QueryRow("SELECT id FROM blob WHERE hash = ?", sum).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	return insert(tx, "INSERT INTO blob (hash, size, data) VALUES (?, ?, ?)", sum, size, append([]byte{}, kept...))
}

// Request starts an exchange. data is the first bytes of the request, its head
// included, about to leave. original is what the browser sent when a rule changed
// it: its head, and its body when that changed too. rules says what the rules did.
func (l *Live) Request(req *engine.Request, data, original []byte, rules []string) {
	l.mu.Lock()
	now := time.Now()
	if l.conn.lost && len(l.waiting) == 0 && l.receiving == nil && l.store.browser.healthy() {
		l.open()
		l.last = nil
	}
	c := l.conn
	x := &liveExchange{conn: c, known: true, req: req, start: now, rules: rules}
	l.waiting, l.sending = append(l.waiting, x), x
	l.doubt = l.doubt || req.AmbiguousFraming()
	if c.lost {
		x.conn = nil
		l.store.browser.miss(c.why)
		l.mu.Unlock()
		return
	}
	c.out.begin(MaxBody, 0)
	start, p := c.out.start, c.out.take(data, now)
	original, first := slices.Clone(original), len(data)
	n := l.add(c, len(data)+len(original), func(tx *sql.Tx) error {
		if err := l.insertAsked(tx, x, asking{start: start, size: first, original: original, rules: rules}); err != nil {
			return err
		}
		return l.insertPiece(tx, c, true, p)
	})
	if n == 0 {
		l.store.browser.miss(c.why)
	}
	l.mu.Unlock()
	l.store.browser.wait(n)
}

// An asking is what the file gets of a request of the browser when it starts, past what
// its exchange has.
type asking struct {
	stream   uint32 // 0 in HTTP/1.1
	start    any    // in the bytes of the connection, nil in HTTP/2
	size     int    // so far
	original []byte // what the browser sent, when a rule changed it
	rules    []string
}

// insertAsked adds an exchange of the browser, with its request about to leave.
func (l *Live) insertAsked(tx *sql.Tx, x *liveExchange, a asking) (err error) {
	d, at, protocol := derive(x.req, nil), l.clock.at(x.start), engine.ProtocolHTTP1
	if a.stream != 0 {
		protocol = engine.ProtocolHTTP2
	}
	x.id, err = insert(tx, `INSERT INTO exchange (connection_id, actor, at, scheme, host, port, request_size, method, path, rules, protocol, stream)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, x.conn.id, l.actor, at, l.scheme, l.host, l.port, a.size, d.method, d.path, list(a.rules), protocol, a.stream)
	if err != nil {
		return err
	}
	var original any
	if len(a.original) > 0 {
		if original, err = putBlob(tx, a.original); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("INSERT INTO request (exchange_id, connection_id, start, size, blob_id, started_at, complete) VALUES (?, ?, ?, ?, ?, ?, 0)",
		x.id, x.conn.id, a.start, a.size, original, at); err != nil {
		return err
	}
	x.stored.Store(x.id)
	return nil
}

// insertUnasked adds an exchange for what came without being asked for.
func (l *Live) insertUnasked(tx *sql.Tx, c *liveConn, at, outcome any) (int64, error) {
	return insert(tx, "INSERT INTO exchange (connection_id, actor, at, scheme, host, port, outcome) VALUES (?, ?, ?, ?, ?, ?, ?)",
		c.id, l.actor, at, l.scheme, l.host, l.port, outcome)
}

// Exchange returns the number of the request in progress, 0 when it is not in the file.
func (l *Live) Exchange() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sending == nil {
		return 0
	}
	return l.sending.stored.Load()
}

func list(values []string) string {
	if len(values) == 0 {
		return ""
	}
	text, err := json.Marshal(values)
	if err != nil {
		return "" // strings always have a form
	}
	return string(text)
}

// Sending reports the next bytes about to leave, of the request in progress or of
// none, such as those of a tunnel.
func (l *Live) Sending(data []byte) {
	l.mu.Lock()
	x := l.sending
	if x == nil {
		l.conn.unparsed += int64(len(data))
	}
	var n uint64
	if x.recorded() {
		if p := x.conn.out.take(data, time.Now()); p != nil {
			n = l.add(x.conn, len(p.data), func(tx *sql.Tx) error { return l.insertPiece(tx, x.conn, true, p) })
		}
	}
	l.mu.Unlock()
	l.store.browser.wait(n)
}

// Sent reports that the request in progress has left, whole or not.
func (l *Live) Sent(complete bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sentNow(complete)
}

func (l *Live) sentNow(complete bool) {
	x, now := l.sending, time.Now()
	l.sending = nil
	if x == nil {
		return
	}
	x.sent = now
	if !x.recorded() {
		return
	}
	c := x.conn
	start, size, sum := c.out.start, c.out.size(), c.out.sum()
	l.add(c, 0, func(tx *sql.Tx) error {
		data, err := collect(tx, c.id, true)
		if err != nil {
			return err
		}
		blob, err := putMessage(tx, data, size, sum)
		if err != nil {
			return err
		}
		writes, err := json.Marshal([]write{{Offset: int(start), Len: int(size), Start: l.clock.at(x.start).(int64), End: l.clock.at(now).(int64)}})
		if err != nil {
			return err
		}
		if _, err := insert(tx, "INSERT INTO send (connection_id, at, start, blob_id, written, writes) VALUES (?, ?, ?, ?, ?, ?)",
			c.id, l.clock.at(x.start), start, blob, size, string(writes)); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE request SET size = ?, ended_at = ?, complete = ? WHERE exchange_id = ?", size, l.clock.at(now), complete, x.id); err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE exchange SET request_size = ? WHERE id = ?", size, x.id)
		return err
	})
}

// Response reports a response, interim or final, before its first bytes go to the
// browser. data is these bytes as received, the head included, and complete says
// that there are no others. changed is what the browser gets instead when a rule
// changed them: the head, and the body when that changed too.
//
// A response that starts a tunnel leaves its exchange open until the end.
func (l *Live) Response(resp *engine.Response, data []byte, complete bool, changed []byte, rules []string) {
	l.mu.Lock()
	x := l.answered(resp)
	if !x.recorded() {
		l.mu.Unlock()
		return
	}
	c, now := x.conn, time.Now()
	head := resp.Raw
	c.in.begin(int64(len(head))+MaxBody, len(head))
	start, p := c.in.start, c.in.take(data, now)
	tunnel := resp.Framing == engine.FramingTunnel
	x.rules = append(x.rules, rules...)
	a := answering{resp: resp, interim: resp.Interim(), start: start, head: head, changed: slices.Clone(changed), from: resp.Start, to: now, rules: list(x.rules)}
	if x.req != nil && !x.start.IsZero() {
		a.wait = x.waited(resp.Start)
	}
	var body []byte
	if complete {
		body = slices.Clone(data[len(head):])
	}
	create, outcome := !x.known, l.ended()
	x.known = true
	a.assumed = l.doubt || x.req == nil || resp.Start.Before(x.start)
	n := l.add(c, len(data)+len(changed), func(tx *sql.Tx) (err error) {
		if create { // nobody asked for it
			if x.id, err = l.insertUnasked(tx, c, l.clock.at(resp.Start), nil); err != nil {
				return err
			}
		}
		if a.interim {
			return l.insertAnswer(tx, x, a, nil, true)
		}
		if !complete || tunnel {
			if err := l.insertAnswer(tx, x, a, nil, tunnel); err != nil {
				return err
			}
			return l.insertPiece(tx, c, false, p)
		}
		var blob any
		if len(body) > 0 {
			if blob, err = putBlob(tx, body); err != nil {
				return err
			}
		}
		if err := l.insertAnswer(tx, x, a, blob, true); err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE exchange SET outcome = ?, response_size = ? WHERE id = ?", outcome, len(body), x.id)
		return err
	})
	x.head = len(head)
	switch {
	case tunnel:
		l.tunnel = x
	case complete || resp.Interim():
		c.in.begin(MaxBody, 0)
	default:
		l.receiving = x
	}
	l.mu.Unlock()
	l.store.browser.wait(n)
}

// An answering is what the file gets of a response to the browser when it starts.
type answering struct {
	resp     *engine.Response
	interim  bool
	start    int64 // in the bytes received, 0 in HTTP/2
	head     []byte
	changed  []byte // what the browser gets, when a rule changed it
	from, to time.Time
	// Those of the exchange, which an interim response leaves as they are.
	assumed bool
	wait    any
	rules   string
}

// insertAnswer adds a response to an exchange of the browser. body is what is stored of
// it already, or nil, and whole says that nothing else comes.
func (l *Live) insertAnswer(tx *sql.Tx, x *liveExchange, a answering, body any, whole bool) (err error) {
	var changed any
	if len(a.changed) > 0 {
		if changed, err = putBlob(tx, a.changed); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO response (exchange_id, connection_id, interim, start, head, blob_id, changed_id, method, started_at, ended_at, complete)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, x.id, x.conn.id, a.interim, a.start, a.head, body, changed, methodOf(x.req), l.clock.at(a.from), l.clock.at(a.to), whole); err != nil || a.interim {
		return err
	}
	d := derive(nil, a.resp)
	_, err = tx.Exec("UPDATE exchange SET status = ?, type = ?, assumed = ?, wait = ?, rules = ? WHERE id = ?", d.status, d.contentType, a.assumed, a.wait, a.rules, x.id)
	return err
}

// waited is the time from the end of the request to an answer, 0 when it came before.
func (x *liveExchange) waited(answer time.Time) int64 {
	if x.sent.IsZero() {
		return 0
	}
	return max(0, int64(answer.Sub(x.sent)))
}

// answered returns the exchange that a response belongs to.
func (l *Live) answered(resp *engine.Response) *liveExchange {
	l.doubt = l.doubt || resp.AmbiguousFraming()
	var x *liveExchange
	if len(l.waiting) > 0 {
		x = l.waiting[0]
	} else {
		x = &liveExchange{conn: l.conn}
		l.waiting = append(l.waiting, x)
		l.doubt = true
	}
	if !resp.Interim() {
		l.waiting = l.waiting[1:]
		l.last = x
	}
	return x
}

// Receiving reports the next bytes that came, before they go to the browser.
// complete says that the response in progress ends with them.
func (l *Live) Receiving(data []byte, complete bool) {
	l.mu.Lock()
	x, c := l.receiving, l.conn
	if x != nil {
		c = x.conn
	}
	if c == nil || c.lost {
		if complete {
			l.receiving = nil
		}
		l.mu.Unlock()
		return
	}
	if x == nil && c.in.hash == nil {
		c.in.begin(MaxBody, 0) // what comes belongs to no response
	}
	p := c.in.take(data, time.Now())
	var finish func(*sql.Tx) error
	if complete && x != nil {
		finish = l.finish(x, true, l.ended())
		c.in.begin(MaxBody, 0)
		l.receiving = nil
	}
	var n uint64
	if p != nil || finish != nil {
		size := 0
		if p != nil {
			size = len(p.data)
		}
		n = l.add(c, size, func(tx *sql.Tx) error {
			if err := l.insertPiece(tx, c, false, p); err != nil || finish == nil {
				return err
			}
			return finish(tx)
		})
	}
	l.mu.Unlock()
	l.store.browser.wait(n)
}

// finish returns the change that ends the response in progress.
func (l *Live) finish(x *liveExchange, complete bool, outcome string) func(*sql.Tx) error {
	c, now := x.conn, time.Now()
	size, sum := c.in.size()-int64(x.head), c.in.sum()
	return func(tx *sql.Tx) error {
		data, err := collect(tx, c.id, false)
		if err != nil {
			return err
		}
		var blob any
		if size > 0 {
			if blob, err = putMessage(tx, data[min(x.head, len(data)):], size, sum); err != nil {
				return err
			}
		}
		if _, err := tx.Exec("UPDATE response SET blob_id = ?, ended_at = ?, complete = ? WHERE exchange_id = ? AND interim = 0", blob, l.clock.at(now), complete, x.id); err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE exchange SET outcome = ?, response_size = ? WHERE id = ?", outcome, size, x.id)
		return err
	}
}

// Message reports a WebSocket message, before its last byte goes on. data is what
// is kept of its size bytes, and problem why it is not as the peers read it.
func (l *Live) Message(outgoing bool, opcode int, data []byte, size int64, problem string) {
	l.mu.Lock()
	c, now := l.conn, time.Now()
	data = slices.Clone(data)
	n := l.add(c, len(data), func(tx *sql.Tx) error {
		blob, err := putCut(tx, data, size)
		if err != nil {
			return err
		}
		_, err = insert(tx, "INSERT INTO message (connection_id, at, outgoing, opcode, blob_id, problem) VALUES (?, ?, ?, ?, ?, ?)",
			c.id, l.clock.at(now), outgoing, opcode, blob, problem)
		return err
	})
	l.mu.Unlock()
	l.store.browser.wait(n)
}

// Left reports that the browser has closed its side. It gave up the exchanges
// whose response is not whole yet, even if the target still answers.
func (l *Live) Left() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.left = true
}

// ended is the outcome of an exchange whose response is whole.
func (l *Live) ended() string {
	if l.left {
		return OutcomeClientClosed
	}
	return string(engine.OutcomeComplete)
}

// Close ends the record. outcome is how the exchanges in progress ended, and
// reason says more.
func (l *Live) Close(outcome, reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sentNow(false)
	c, now := l.conn, time.Now()
	if c.lost {
		return
	}
	var finish func(*sql.Tx) error
	if l.receiving.recorded() {
		finish = l.finish(l.receiving, false, outcome)
	}
	tunnel, head := l.tunnel, 0
	if tunnel.recorded() {
		head = tunnel.head
	}
	waiting := slices.Clone(l.waiting)
	leftover, sum, last := c.in.size()-int64(head), c.in.sum(), l.last
	if finish == nil && tunnel == nil && leftover > 0 && slices.ContainsFunc(waiting, func(w *liveExchange) bool { return w.conn == c }) {
		// A head without its end was never reported as a response. The transcript finds
		// it, as it does for a sequence.
		l.add(c, 0, func(tx *sql.Tx) error { return l.recoverBrowser(tx, c.id, outcome, reason) })
		return
	}
	l.add(c, 0, func(tx *sql.Tx) error {
		if finish != nil {
			if err := finish(tx); err != nil {
				return err
			}
		}
		if tunnel != nil {
			if _, err := tx.Exec("UPDATE exchange SET outcome = ? WHERE id = ?", engine.OutcomeComplete, tunnel.id); err != nil {
				return err
			}
		}
		for _, w := range waiting {
			if w.conn == c {
				if _, err := tx.Exec("UPDATE exchange SET outcome = ? WHERE id = ?", outcome, w.id); err != nil {
					return err
				}
			}
		}
		var blob, with, at any
		if finish == nil && leftover > 0 {
			var exchange int64
			if last.recorded() {
				exchange = last.id
			}
			var err error
			if at, blob, with, err = l.leftover(tx, c, exchange, head, leftover, sum); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE connection SET outcome = ?, error = ?, ended_at = ?, unparsed = ?, leftover_id = ?, leftover_at = ?, leftover_exchange_id = ? WHERE id = ?`,
			outcome, reason, l.clock.at(now), c.unparsed, blob, at, with, c.id); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM journal WHERE connection_id = ?", c.id)
		return err
	})
}

// leftover stores what came and belongs to no response, with the exchange it is
// read with. It follows, in the journal, the head of the response that started a
// tunnel.
func (l *Live) leftover(tx *sql.Tx, c *liveConn, exchange int64, head int, size int64, sum []byte) (at, blob, with any, err error) {
	var first sql.NullInt64
	if err := tx.QueryRow("SELECT min(started_at) FROM journal WHERE connection_id = ? AND outgoing = 0", c.id).Scan(&first); err != nil {
		return nil, nil, nil, err
	}
	data, err := collect(tx, c.id, false)
	if err != nil {
		return nil, nil, nil, err
	}
	id, err := putMessage(tx, data[min(head, len(data)):], size, sum)
	if err != nil {
		return nil, nil, nil, err
	}
	if exchange == 0 {
		if exchange, err = l.insertUnasked(tx, c, first.Int64, OutcomeUnread); err != nil {
			return nil, nil, nil, err
		}
	}
	return first.Int64, id, exchange, nil
}

// parseRequest reads a request as recorded: its bytes, or its listing in HTTP/2.
func parseRequest(protocol string, data []byte, complete bool) *engine.Request {
	if protocol == engine.ProtocolHTTP2 {
		return engine.ParseListedRequest(data, complete)
	}
	req, _ := engine.ParseRequest(data)
	return req
}

func parseResponse(protocol string, data []byte, method string, complete bool) *engine.Response {
	if protocol == engine.ProtocolHTTP2 {
		return engine.ParseListedResponse(data, method, complete)
	}
	resp, _ := engine.ParseResponse(data, method)
	return resp
}

// Unsent records a request of the browser that Voight could not pass on: its bytes,
// or its listing in HTTP/2.
func (s *Store) Unsent(o Opened, request []byte, reason string) {
	now := clock{time.Now()}
	request = slices.Clone(request)
	number, taken := s.browser.add(event{size: len(request), lost: func(error) {}, apply: func(tx *sql.Tx) error {
		req, protocol := parseRequest(o.Protocol, request, true), o.Protocol
		if protocol == "" {
			protocol = engine.ProtocolHTTP1
		}
		d := derive(req, nil)
		id, err := insert(tx, "INSERT INTO exchange (actor, at, scheme, host, port, request_size, method, path, unsent, protocol) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			o.Actor, now.base.UnixNano(), o.Scheme, o.Host, o.Port, len(request), d.method, d.path, reason, protocol)
		if err != nil {
			return err
		}
		blob, err := putBlob(tx, request)
		if err != nil {
			return err
		}
		_, err = tx.Exec("INSERT INTO request (exchange_id, size, blob_id, complete) VALUES (?, ?, ?, ?)", id, len(request), blob, req.Complete)
		return err
	}}, false)
	if !taken {
		s.browser.miss(errSlowDisk)
		return
	}
	s.browser.wait(number)
}
