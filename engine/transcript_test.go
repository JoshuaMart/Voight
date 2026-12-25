package engine_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// A journal keeps what an observer sees of one connection.
type journal struct {
	mu         sync.Mutex
	t          *testing.T
	opened     int
	steps      []int
	transcript engine.Transcript
}

func (j *journal) Opened(connection int, info engine.ConnInfo) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if info.RemoteAddr == nil || len(j.steps) > 0 {
		j.t.Errorf("connection %d opened too late or without an address", connection)
	}
	j.opened++
}

func (j *journal) Wrote(_, step int, w engine.Write) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.steps = append(j.steps, step)
	j.transcript.Writes = append(j.transcript.Writes, w)
}

func (j *journal) Received(_ int, data []byte, at time.Time) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.transcript.Received = append(j.transcript.Received, data...)
	j.transcript.Arrivals = append(j.transcript.Arrivals, engine.Arrival{End: len(j.transcript.Received), At: at})
}

// What an observer kept reads like the result.
func TestObserver(t *testing.T) {
	const partial = "HTTP/1.1 200 OK\r\nContent-Le"
	p := newPeer(t, func(c *peerConn) {
		c.expect(len(get))
		c.say(ok)
		c.expect(len(get))
		c.say(partial)
		c.drain()
	})
	seen := &journal{t: t}
	result := run(t, engine.Sequence{Target: p.target, Observer: seen, Connections: []engine.Connection{{Steps: []engine.Step{
		engine.Send{Data: []byte(get), Split: []int{5}}, read(1), send(get), engine.Read{Responses: 1, Timeout: 200 * time.Millisecond},
	}}}})
	c := result.Connections[0]
	if seen.opened != 1 || len(seen.steps) != 3 || seen.steps[1] != 0 || seen.steps[2] != 2 {
		t.Errorf("got %d openings and writes of steps %v", seen.opened, seen.steps)
	}
	seen.transcript.Sent = c.Sent
	seen.transcript.Expected = -1
	reading := seen.transcript.Read()
	if len(reading.Exchanges) != 2 || len(c.Exchanges) != 2 {
		t.Fatalf("got %d and %d exchanges", len(reading.Exchanges), len(c.Exchanges))
	}
	for i, e := range reading.Exchanges {
		equal(t, "response", e.Response.Raw, string(c.Exchanges[i].Response.Raw))
		equal(t, "assumed", e.Assumed, c.Exchanges[i].Assumed)
		if !e.Request.Start.Equal(c.Exchanges[i].Request.Start) || !e.Response.Start.Equal(c.Exchanges[i].Response.Start) {
			t.Error("the times differ")
		}
	}
	equal(t, "partial response", reading.Exchanges[1].Response.Raw, partial)
}

func TestTranscriptWithoutTimes(t *testing.T) {
	open := engine.Transcript{Sent: []byte(get), Received: []byte("HTTP/1.1 200 OK\r\n\r\nab\r\n"), Expected: 1}
	e := open.Read().Exchanges[0]
	equal(t, "assumed", e.Assumed, false)
	equal(t, "complete before the close", e.Response.Complete, false)
	open.Closed = true
	equal(t, "complete after the close", open.Read().Exchanges[0].Response.Complete, true)

	blank := engine.Transcript{Sent: []byte(get), Received: []byte(ok + "\r\n"), Expected: -1}
	reading := blank.Read()
	if len(reading.Exchanges) != 1 {
		t.Fatalf("got %d exchanges", len(reading.Exchanges))
	}
	equal(t, "leftover", reading.Leftover, "\r\n")
}

// A request ends when its last byte is written, however long that takes.
func TestSlowWrite(t *testing.T) {
	body := strings.Repeat("x", 30<<20)
	upload := fmt.Sprintf("POST / HTTP/1.1\r\nHost: a\r\nContent-Length: %d\r\n\r\n", len(body)) + body
	p := newPeer(t, func(c *peerConn) {
		time.Sleep(200 * time.Millisecond)
		c.expect(len(upload))
		c.say(ok)
		c.drain()
	})
	c := one(t, p.target, send(upload), read(1))
	req, w := c.Exchanges[0].Request, c.Steps[0].Writes[0]
	if !req.Start.Equal(w.Start) || !req.End.Equal(w.End) || !w.End.After(w.Start) {
		t.Errorf("a write from %v to %v gives a request from %v to %v", w.Start, w.End, req.Start, req.End)
	}

	// An answer that comes during the write comes before the end of the request.
	answered := make(chan struct{})
	p = newPeer(t, func(c *peerConn) {
		c.say("HTTP/1.1 413 No\r\nContent-Length: 0\r\n\r\n")
		<-answered
		c.drain()
	})
	seen := &closer{first: answered}
	result := run(t, engine.Sequence{Target: p.target, Observer: seen, Connections: []engine.Connection{{Steps: []engine.Step{send(upload), read(1)}}}})
	e := result.Connections[0].Exchanges[0]
	if !e.Response.Start.Before(e.Request.End) {
		t.Errorf("the response came at %v, the request ended at %v", e.Response.Start, e.Request.End)
	}
}

// A closer closes a channel when the first bytes come.
type closer struct {
	once  sync.Once
	first chan struct{}
}

func (c *closer) Opened(int, engine.ConnInfo)           {}
func (c *closer) Wrote(int, int, engine.Write)          {}
func (c *closer) Received(_ int, _ []byte, _ time.Time) { c.once.Do(func() { close(c.first) }) }

// An interim response to a request sent through a CONNECT is not dropped when
// nothing follows it.
func TestInterimInATunnel(t *testing.T) {
	const connect = "CONNECT b:80 HTTP/1.1\r\nHost: b:80\r\n\r\n"
	const post = "POST / HTTP/1.1\r\nHost: b\r\nContent-Length: 1\r\nExpect: 100-continue\r\n\r\n"
	const interim = "HTTP/1.1 100 Continue\r\n\r\n"
	p := newPeer(t, func(c *peerConn) {
		c.expect(len(connect))
		c.say("HTTP/1.1 200 OK\r\n\r\n")
		c.expect(len(post))
		c.say(interim)
		c.drain()
	})
	c := one(t, p.target, send(connect), read(1), send(post), engine.Read{Responses: 1, Timeout: 300 * time.Millisecond})
	if len(c.Exchanges) != 2 || len(c.Exchanges[1].Interim) != 1 {
		t.Fatalf("got %d exchanges, leftover %q, unparsed %q", len(c.Exchanges), c.Leftover, c.Unparsed)
	}
	equal(t, "interim", c.Exchanges[1].Interim[0].Raw, interim)
	equal(t, "request", c.Exchanges[1].Request.Raw, post)

	// Without a request that is read as such, the bytes are there all the same.
	alone := engine.Transcript{Sent: []byte(connect), Received: []byte("HTTP/1.1 200 OK\r\n\r\n" + interim), Expected: 2}
	reading := alone.Read()
	if len(reading.Exchanges) != 2 || reading.Exchanges[1].Request != nil || len(reading.Exchanges[1].Interim) != 1 {
		t.Errorf("got %+v", reading)
	}
	// What went in a tunnel that says nothing in HTTP is no request.
	silent := engine.Transcript{Sent: []byte(connect + post), Received: []byte("HTTP/1.1 200 OK\r\n\r\n"), Expected: 2}
	equal(t, "unparsed", silent.Read().Unparsed, post)
}
