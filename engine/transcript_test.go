package engine_test

import (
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
