package proxy

import (
	"bytes"
	"context"
	"errors"
	"math"
	"net"
	"sync"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

const (
	// settledTimeout is how long the browser waits for the settings of the target,
	// which it gets as its own. A server sends them first.
	settledTimeout = 5 * time.Second
	// prefaceTimeout is how long a connection without a protocol waits for a client
	// that starts HTTP/2 without a word.
	prefaceTimeout = 2 * time.Second
	// maxStreams bounds the streams of a browser on one connection, when the target
	// takes more.
	maxStreams = 250
)

// The codes that Voight sends on its own.
const (
	codeNone     = 0
	codeInternal = 2
	codeRefused  = 7
	codeCancel   = 8
)

// spoken returns the protocols that Voight speaks among those of a browser, in its
// order.
func spoken(offered []string) (both []string) {
	for _, name := range offered {
		if name == engine.ProtocolHTTP2 || name == engine.ProtocolHTTP1 {
			both = append(both, name)
		}
	}
	return both
}

// startsHTTP2 tells whether what comes is the preface of HTTP/2. It reads no more
// than that, and all of it stays to be read.
func startsHTTP2(conn *peeked) bool {
	for {
		n := min(len(conn.first), len(engine.Preface))
		if string(conn.first[:n]) != engine.Preface[:n] {
			return false
		}
		if n == len(engine.Preface) {
			return true
		}
		buf := make([]byte, 4<<10)
		got, err := conn.Conn.Read(buf)
		conn.first = append(conn.first, buf[:got]...)
		if err != nil {
			return false
		}
	}
}

// startsWithSettings tells whether a server that speaks first does so in HTTP/2: its
// settings do not have to wait for those of the client.
func startsWithSettings(first []byte) bool {
	const head = 9 // of a frame: its length, its type, its flags, its stream
	return len(first) >= head && first[0] == 0 && (int(first[1])<<8+int(first[2]))%6 == 0 && first[3] == 4 && bytes.Equal(first[4:head], make([]byte, 5))
}

// A relayed is a connection in HTTP/2 on both sides. Each has its own numbers,
// windows and tables: a stream of the browser is one of the target, and a message
// passes field by field.
type relayed struct {
	proxy   *Proxy
	to      target
	route   *Route
	record  Record
	browser *engine.Session
	target  *engine.Session

	// opening gives the numbers of the target in the order in which the streams then
	// start.
	opening sync.Mutex
	started chan struct{} // closed once the last one numbered has started

	mu      sync.Mutex
	over    bool // the target is gone
	streams sync.WaitGroup
	numbers map[uint32]uint32 // of the browser, by those of the target
	passed  uint32            // the last one of the browser that is over, and was not refused
}

// relayStreams serves a browser that speaks HTTP/2 with a target that does too,
// until one of them ends.
func (c *client) relayStreams(to target, route *Route, conn *engine.Conn, opened Connection) {
	defer route.Release()
	first := make(chan struct{})
	close(first)
	r := &relayed{proxy: c.proxy, to: to, route: route, started: first, numbers: map[uint32]uint32{}}
	r.target = conn.Session()
	r.record = route.Open(opened)
	wire := c.wire
	stop := context.AfterFunc(route.Context, func() {
		conn.Close()
		wire.Close()
	})
	defer stop()

	most := uint32(maxStreams)
	if r.target.Settled(settledTimeout) == nil {
		if n, limited := r.target.MaxStreams(); limited {
			most = min(most, max(n, 1))
		}
	}
	r.browser = engine.NewSession(c.conn, engine.SessionOptions{MaxStreams: most})
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		r.follow(c)
	}()
	placed := first
	broken := "" // by the browser
	for {
		st, err := r.browser.Accept()
		if err != nil {
			var wrong *engine.LinkError
			if errors.As(err, &wrong) {
				broken = "the browser broke HTTP/2 (" + wrong.Code + "): " + wrong.Reason
				c.proxy.backend.Report(ReportUnreadable, to.host, broken)
			}
			break
		}
		r.mu.Lock()
		if r.over {
			r.mu.Unlock()
			break
		}
		after := placed
		placed = make(chan struct{})
		x := &stream{relayed: r, near: st, before: after, placed: placed}
		r.streams.Go(x.serve)
		r.mu.Unlock()
	}
	r.browser.Close() // the streams of a browser that left are cut
	r.streams.Wait()
	ended := r.target.Err()
	r.target.Close()
	<-gone
	outcome, reason := string(engine.OutcomeClosed), broken
	if ended != nil {
		outcome, reason = endOf(ended)
		if away := r.target.GoAway(); reason == "" && away != nil && away.Number() != codeNone {
			reason = away.Error()
		}
	}
	if cause := r.proxy.cancelled(r.route); cause != nil {
		outcome, reason = string(engine.OutcomeCancelled), cause.Error()
	}
	r.record.Close(outcome, reason)
}

// follow tells the browser how the target ends the connection, as it does.
func (r *relayed) follow(c *client) {
	var seen *engine.GoAway
	for {
		away, err := r.target.NextGoAway(seen)
		if err != nil {
			r.targetGone(c, err)
			return
		}
		seen = away
		r.browser.Leave(r.lastFor(away.Last), away.Number(), away.Debug)
	}
}

// lastFor is the number for the browser of the last stream that a target takes.
func (r *relayed) lastFor(last uint32) uint32 {
	if last >= math.MaxInt32 {
		return math.MaxInt32 // it only says that the end is near
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	most := r.passed
	for far, near := range r.numbers {
		if far <= last {
			most = max(most, near)
		}
	}
	return most
}

// targetGone closes the connection of the browser as the target closed its own,
// once what it said has gone through.
func (r *relayed) targetGone(c *client, err error) {
	r.mu.Lock()
	r.over = true
	r.mu.Unlock()
	r.streams.Wait()
	if r.proxy.cancelled(r.route) != nil || errors.Is(err, net.ErrClosed) {
		return // this side closes it
	}
	outcome, reason := endOf(err)
	switch outcome {
	case string(engine.OutcomeFailed):
		r.proxy.backend.Report(ReportUnreachable, r.to.host, reason)
	case string(engine.OutcomeReset):
		c.reset()
		return
	}
	c.wire.SetDeadline(time.Now().Add(lingerTimeout))
	closeWrite(c.conn)
	closeWrite(c.wire)
}

// endOf names the way a connection to a target in HTTP/2 ended.
func endOf(err error) (outcome, reason string) {
	if outcome = outcomeOf(err); outcome == string(engine.OutcomeFailed) {
		reason = why(err)
	}
	return outcome, reason
}

func (r *relayed) connection() Connection {
	return Connection{Scheme: r.to.scheme, Host: r.to.host, Port: r.to.port, Protocol: engine.ProtocolHTTP2}
}
