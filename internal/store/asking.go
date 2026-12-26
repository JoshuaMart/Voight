package store

import (
	"database/sql"
	"encoding/json"
	"slices"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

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
