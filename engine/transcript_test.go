package engine_test

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// A journal keeps what an observer sees of a sequence of two connections.
type journal struct {
	mu     sync.Mutex
	t      *testing.T
	opened []int
	conns  [2]struct {
		steps      []int
		transcript engine.Transcript
		parts      []engine.StreamPart
	}
}

func (j *journal) Opened(connection int, info engine.ConnInfo) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if info.RemoteAddr == nil || len(j.conns[0].steps)+len(j.conns[1].steps) > 0 {
		j.t.Errorf("connection %d opened too late or without an address", connection)
	}
	j.opened = append(j.opened, connection)
}

func (j *journal) Wrote(connection, step int, w engine.Write) {
	j.mu.Lock()
	defer j.mu.Unlock()
	c := &j.conns[connection]
	c.steps = append(c.steps, step)
	c.transcript.Writes = append(c.transcript.Writes, w)
}

func (j *journal) Received(connection int, data []byte, at time.Time) {
	j.mu.Lock()
	defer j.mu.Unlock()
	kept := &j.conns[connection].transcript
	kept.Received = append(kept.Received, data...)
	kept.Arrivals = append(kept.Arrivals, engine.Arrival{End: len(kept.Received), At: at})
}

func (j *journal) ReceivedPart(connection int, part engine.StreamPart) {
	j.mu.Lock()
	defer j.mu.Unlock()
	part.Data = bytes.Clone(part.Data)
	j.conns[connection].parts = append(j.conns[connection].parts, part)
}

// What an observer kept of each connection reads like its result.
func TestObserver(t *testing.T) {
	const partial = "HTTP/1.1 200 OK\r\nContent-Le"
	p := newPeer(t, func(c *peerConn) {
		first := c.expect(len(get))
		c.say("HTTP/1.1 200 OK\r\nContent-Length: 1\r\n\r\n" + first[5:6])
		c.expect(len(get))
		c.say(partial)
		c.drain()
	})
	seen := &journal{t: t}
	sequence := engine.Sequence{Target: p.target, Observer: seen}
	for i := range seen.conns {
		request := strings.Replace(get, "/ ", fmt.Sprintf("/%d", i), 1)
		sequence.Connections = append(sequence.Connections, engine.Connection{ID: fmt.Sprint(i), Steps: []engine.Step{
			engine.Send{Data: []byte(request), Split: []int{5}}, read(1), send(request), engine.Read{Responses: 1, Timeout: 200 * time.Millisecond},
		}})
	}
	result := run(t, sequence)
	equal(t, "openings", fmt.Sprint(seen.opened), "[0 1]")
	for i, c := range result.Connections {
		kept := seen.conns[i]
		equal(t, "steps", fmt.Sprint(kept.steps), "[0 0 2]")
		kept.transcript.Sent, kept.transcript.Expected = c.Sent, -1
		reading := kept.transcript.Read()
		if len(reading.Exchanges) != 2 || len(c.Exchanges) != 2 {
			t.Fatalf("got %d and %d exchanges", len(reading.Exchanges), len(c.Exchanges))
		}
		for n, e := range reading.Exchanges {
			want := c.Exchanges[n]
			equal(t, "response", e.Response.Raw, string(want.Response.Raw))
			equal(t, "assumed", e.Assumed, want.Assumed)
			if !e.Request.Start.Equal(want.Request.Start) || !e.Response.Start.Equal(want.Response.Start) {
				t.Error("the times differ")
			}
		}
		equal(t, "partial response", reading.Exchanges[1].Response.Raw, partial)
	}
}

// The same in HTTP/2, where the parts of the streams are followed.
func TestStreamObserver(t *testing.T) {
	p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
		p.head(9, false, status("200")...) // of nobody
		p.serve()
	})
	seen := &journal{t: t}
	sequence := engine.Sequence{Target: p.target, Observer: seen}
	for i := range seen.conns {
		post := engine.Submit{Fields: fieldsOf("POST", fmt.Sprintf("/%d", i)), Body: []byte("body"), Hold: true}
		sequence.Connections = append(sequence.Connections, engine.Connection{
			ID: fmt.Sprint(i), Protocol: engine.ProtocolHTTP2, Steps: []engine.Step{post, post, engine.Release{Settle: -1}, read(2)},
		})
	}
	result := run(t, sequence)
	equal(t, "openings", fmt.Sprint(seen.opened), "[0 1]")
	for i, c := range result.Connections {
		kept := seen.conns[i]
		var steps []int
		var writes []engine.Write
		for n, s := range c.Steps {
			for _, w := range s.Writes {
				steps, writes = append(steps, n), append(writes, w)
			}
		}
		if !slices.Equal(kept.steps, steps) || !slices.Equal(kept.transcript.Writes, writes) {
			t.Errorf("got the writes %+v of the steps %v, want %+v of %v", kept.transcript.Writes, kept.steps, writes, steps)
		}
		sent, _ := engine.ReadStreams(c.Sent)
		reading := (&engine.StreamTranscript{Sent: sent, Received: kept.parts}).Read()
		if len(reading.Exchanges) != 3 || len(c.Exchanges) != 3 {
			t.Fatalf("got %d and %d exchanges", len(reading.Exchanges), len(c.Exchanges))
		}
		release := c.Steps[2].Writes[0]
		for n, e := range reading.Exchanges {
			want := c.Exchanges[n]
			equal(t, "stream", e.Stream, want.Stream)
			equal(t, "response", e.Response.Listing(), string(want.Response.Listing()))
			if !e.Response.Start.Equal(want.Response.Start) || !e.Response.End.Equal(want.Response.End) {
				t.Error("the times differ")
			}
			if want.Stream == 9 {
				equal(t, "assumed without a request", want.Assumed && want.Request == nil, true)
				continue
			}
			equal(t, "request", e.Request.Listing(), string(want.Request.Listing()))
			equal(t, "path", want.Request.Target, fmt.Sprintf("/%d", i))
			if !want.Request.End.Equal(release.End) || !want.Request.Start.Before(release.Start) || want.Assumed {
				t.Errorf("the request of stream %d goes from %v to %v, assumed %v", want.Stream, want.Request.Start, want.Request.End, want.Assumed)
			}
		}
	}
}

// Each message has the times of the pieces that it came in.
func TestTranscriptTimes(t *testing.T) {
	at := func(second int64) time.Time { return time.Unix(second, 0) }
	kept := engine.Transcript{
		Sent: []byte(get + get), Received: []byte(ok + ok), Expected: 2,
		Writes: []engine.Write{
			{Len: len(get), Start: at(1), End: at(2)},
			{Offset: len(get), Len: 5, Start: at(5), End: at(6)},
			{Offset: len(get) + 5, Len: len(get) - 5, Start: at(7), End: at(8)},
		},
		Arrivals: []engine.Arrival{{End: len(ok), At: at(3)}, {End: len(ok) + 5, At: at(9)}, {End: 2 * len(ok), At: at(10)}},
	}
	for i, want := range [][4]int64{{1, 2, 3, 3}, {5, 8, 9, 10}} {
		e := kept.Read().Exchanges[i]
		if got := [4]int64{e.Request.Start.Unix(), e.Request.End.Unix(), e.Response.Start.Unix(), e.Response.End.Unix()}; got != want {
			t.Errorf("exchange %d has the times %v, want %v", i, got, want)
		}
	}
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

	// After a 101, what looks like a response is not one, unless a read asks for it.
	const switched = "HTTP/1.1 101 Switching Protocols\r\n\r\n"
	upgraded := engine.Transcript{Sent: []byte(get), Received: []byte(switched + ok), Expected: -1}
	reading = upgraded.Read()
	equal(t, "exchanges after a 101", len(reading.Exchanges), 1)
	equal(t, "after a 101", reading.Leftover, ok)

	// An end in doubt on one response puts them all in doubt.
	doubt := engine.Transcript{Sent: []byte(get + get), Received: []byte(ok + "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nContent-Length: 1\r\n\r\nok"), Expected: 2}
	equal(t, "assumed by a response", doubt.Read().Exchanges[0].Assumed, true)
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
