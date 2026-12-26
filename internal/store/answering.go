package store

import (
	"database/sql"
	"slices"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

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
