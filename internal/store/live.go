package store

import (
	"crypto/tls"
	"database/sql"
	"errors"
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
