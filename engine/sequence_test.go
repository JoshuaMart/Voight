package engine_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// The bytes received equal the bytes asked, whatever they are.
func TestFidelity(t *testing.T) {
	random := make([]byte, 300_000)
	for i := range random {
		random[i] = byte(rand.IntN(256))
	}
	cases := map[string]string{
		"plain":           get,
		"bare LF":         "GET / HTTP/1.1\nHost: a\n\n",
		"duplicates":      "GET / HTTP/1.1\r\nHost: a\r\nhost: b\r\nX: 1\r\nX: 1\r\nx: 2\r\n\r\n",
		"obfuscated TE":   "POST / HTTP/1.1\r\nHost: a\r\nTransfer-Encoding : \x0bchunked\r\ntRANSFER-eNCODING: chunkedx\r\nContent-Length: 4\r\n\r\n28\r\n",
		"NUL":             "GET /\x00 HTTP/1.1\r\nHost: a\x00b\r\n\r\n",
		"invalid UTF-8":   "GET /\xff\xfe HTTP/1.1\r\nHost: \xc3\x28\r\n\r\n",
		"length too long": "POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 10\r\n\r\n1234567",
		"length short":    "POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 2\r\n\r\n1234567",
		"path kept":       "GET /a/../b//%2e%2E/%zz?a=b c#d HTTP/1.1\r\nHost: a\r\n\r\n",
		"spacing":         "GET  /  HTTP/1.1\r\nHost:a\r\nA:\t b \t\r\nB: c\r\n d\r\n: e\r\nf\r\n\r\n",
		"not HTTP":        "\x16\x03\x01 hello",
		"random":          string(random),
	}
	for _, scheme := range []string{engine.SchemeHTTP, engine.SchemeHTTPS} {
		for name, data := range cases {
			t.Run(scheme+"/"+name, func(t *testing.T) {
				p := startPeer(t, scheme, (*peerConn).drain)
				middle := len(data) / 2
				c := one(t, p.target, engine.Send{Data: []byte(data), Split: []int{1, middle}, Gap: time.Millisecond})
				sameBytes(t, []byte(p.received(1)[0]), []byte(data))
				sameBytes(t, c.Sent, []byte(data))
				if writes := c.Steps[0].Writes; len(writes) != 3 || writes[2].Offset != middle || writes[1].Len != middle-1 {
					t.Errorf("got writes %+v", writes)
				}
				var read []byte
				for _, e := range c.Exchanges {
					read = append(read, e.Request.Raw...)
				}
				sameBytes(t, append(read, c.Unparsed...), []byte(data))
			})
		}
	}
}

// A countingConn counts the writes that reach the transport.
type countingConn struct {
	net.Conn
	writes atomic.Int32
}

func (c *countingConn) Write(p []byte) (int, error) {
	c.writes.Add(1)
	return c.Conn.Write(p)
}

// One piece is one write to the connection that the caller's dialer opened, and
// one TLS record.
func TestOneWritePerPiece(t *testing.T) {
	for _, scheme := range []string{engine.SchemeHTTP, engine.SchemeHTTPS} {
		p := startPeer(t, scheme, (*peerConn).drain)
		var counted *countingConn
		counting := func(ctx context.Context, network, address string) (net.Conn, error) {
			equal(t, "address", network+" "+address, "tcp "+p.target.Address())
			conn, err := dial(ctx, network, address)
			counted = &countingConn{Conn: conn}
			return counted, err
		}
		conn, err := engine.Dial(context.Background(), counting, p.target)
		if err != nil {
			t.Fatal(err)
		}
		before := counted.writes.Load()
		if _, err := conn.Write(make([]byte, 16_000)); err != nil {
			t.Fatal(err)
		}
		if n := counted.writes.Load() - before; n != 1 {
			t.Errorf("%s: got %d writes for one", scheme, n)
		}
		conn.Close()
	}
}

func TestRequestAndResponse(t *testing.T) {
	for _, scheme := range []string{engine.SchemeHTTP, engine.SchemeHTTPS} {
		p := startPeer(t, scheme, answers(len(get), ok))
		c := one(t, p.target, send(get), read(1))
		if len(c.Exchanges) != 1 {
			t.Fatalf("got %d exchanges", len(c.Exchanges))
		}
		e := c.Exchanges[0]
		equal(t, "request", e.Request.Raw, get)
		equal(t, "response", e.Response.Raw, ok)
		equal(t, "content", e.Response.Content(), "ok")
		equal(t, "assumed", e.Assumed, false)
		equal(t, "outcome", c.Outcome, engine.OutcomeComplete)
		equal(t, "read", c.Steps[1].Outcome, engine.OutcomeComplete)
		// The end of the request is when the write returned: an answer may come before.
		if e.Request.Start.IsZero() || e.Response.Start.Before(e.Request.Start) || e.Response.End.Before(e.Response.Start) {
			t.Errorf("times out of order: %v %v %v", e.Request.Start, e.Response.Start, e.Response.End)
		}
		if secured := c.Info.TLS != nil; secured != (scheme == engine.SchemeHTTPS) {
			t.Errorf("TLS state for %s: %v", scheme, c.Info.TLS)
		}
		if secured := c.Info.TLS; secured != nil && len(secured.PeerCertificates) != 1 {
			t.Error("the certificate of the target is not reported")
		}
	}
}

// slowClose leaves the peer the time to answer the end of TLS before the
// connection closes.
type slowClose struct{ net.Conn }

func (c slowClose) Close() error {
	time.Sleep(50 * time.Millisecond)
	return c.Conn.Close()
}

// With TLS, the peer closes in answer to our own close. That end is ours: it
// does not complete a body that lasts until the peer closes.
func TestPeerAnswersOurClose(t *testing.T) {
	p := startPeer(t, engine.SchemeHTTPS, answers(len(get), "HTTP/1.1 200 OK\r\n\r\nabc"))
	slow := func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		return slowClose{conn}, err
	}
	step := read(1)
	step.Timeout = 100 * time.Millisecond
	result, err := engine.Run(context.Background(), slow, engine.Sequence{
		Target: p.target, Connections: []engine.Connection{{Steps: []engine.Step{send(get), step}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	c := result.Connections[0]
	equal(t, "read", c.Steps[1].Outcome, engine.OutcomeTimeout)
	equal(t, "connection", c.Outcome, engine.OutcomeComplete)
	equal(t, "body", c.Exchanges[0].Response.Content(), "abc")
	equal(t, "complete", c.Exchanges[0].Response.Complete, false)
}

// Each way a read ends.
func TestReadOutcomes(t *testing.T) {
	const partial = "HTTP/1.1 200 OK\r\nContent-Length: 9\r\n\r\nabc"
	hold := func(c *peerConn) { c.drain() }
	closes := func(*peerConn) {}
	tests := []struct {
		name, response string
		then           func(*peerConn)
		want, end      engine.Outcome
		status         int // 0 when there is no response
		complete       bool
		leftover       string
	}{
		{"complete", ok, hold, engine.OutcomeComplete, engine.OutcomeComplete, 200, true, ""},
		{"complete then closed", ok, closes, engine.OutcomeComplete, "", 200, true, ""},
		{"silence", "", hold, engine.OutcomeTimeout, engine.OutcomeComplete, 0, false, ""},
		{"half a body", partial, hold, engine.OutcomeTimeout, engine.OutcomeComplete, 200, false, ""},
		{"closed", "", closes, engine.OutcomeClosed, engine.OutcomeClosed, 0, false, ""},
		{"closed in the body", partial, closes, engine.OutcomeClosed, engine.OutcomeClosed, 200, false, ""},
		{"closed in the head", "HTTP/1.1 200 OK\r\nA", closes, engine.OutcomeClosed, engine.OutcomeClosed, 200, false, ""},
		{"until close", "HTTP/1.1 200 OK\r\n\r\nabc", closes, engine.OutcomeComplete, engine.OutcomeClosed, 200, true, ""},
		{"reset", "", (*peerConn).reset, engine.OutcomeReset, engine.OutcomeReset, 0, false, ""},
		{"leftover", ok + ok, hold, engine.OutcomeComplete, engine.OutcomeComplete, 200, true, ok},
		{"leftover garbage", ok + "x", hold, engine.OutcomeComplete, engine.OutcomeComplete, 200, true, "x"},
		{"not HTTP", "\x00\xffhello\n", closes, engine.OutcomeClosed, engine.OutcomeClosed, 0, false, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := newPeer(t, func(c *peerConn) {
				c.expect(len(get))
				c.say(test.response)
				test.then(c)
			})
			step := read(1)
			if test.want == engine.OutcomeTimeout {
				step.Timeout = 300 * time.Millisecond
			}
			c := one(t, p.target, send(get), step, engine.Sleep{Duration: 20 * time.Millisecond})
			equal(t, "read", c.Steps[1].Outcome, test.want)
			if test.want == engine.OutcomeReset && (!errors.Is(c.Steps[1].Err, syscall.ECONNRESET) || !errors.Is(c.Err, syscall.ECONNRESET)) {
				t.Errorf("the read says %v, the connection %v", c.Steps[1].Err, c.Err)
			}
			if test.end != "" {
				equal(t, "connection", c.Outcome, test.end)
			}
			equal(t, "leftover", c.Leftover, test.leftover)
			if (len(c.Leftover) > 0) == c.LeftoverAt.IsZero() {
				t.Errorf("leftover at %v", c.LeftoverAt)
			}
			if len(c.Exchanges) != 1 {
				t.Fatalf("got %d exchanges", len(c.Exchanges))
			}
			e := c.Exchanges[0]
			if e.Response == nil {
				if test.response != "" {
					t.Fatal("the response is lost")
				}
				return
			}
			equal(t, "bytes", string(e.Response.Raw)+string(c.Leftover), test.response)
			equal(t, "complete", e.Response.Complete, test.complete)
			if e.Response.Status != test.status {
				t.Errorf("got status %d, want %d", e.Response.Status, test.status)
			}
			equal(t, "assumed", e.Assumed, test.leftover != "")
		})
	}
}

// After a silence, the next steps run, and a late response is still paired.
func TestSendAfterTimeout(t *testing.T) {
	first, second := get[:20], get[20:]
	p := newPeer(t, func(c *peerConn) { c.expect(len(first)); c.expect(len(second)); c.say(ok); c.drain() })
	c := one(t, p.target, send(first), engine.Read{Responses: 1, Timeout: 30 * time.Millisecond}, send(second), read(1))
	equal(t, "first read", c.Steps[1].Outcome, engine.OutcomeTimeout)
	equal(t, "second read", c.Steps[3].Outcome, engine.OutcomeComplete)
	if len(c.Exchanges) != 1 || c.Exchanges[0].Assumed || c.Exchanges[0].Response == nil {
		t.Errorf("got %+v, want one certain pair", c.Exchanges)
	}
}

func TestPairing(t *testing.T) {
	numbered := func(n int) string {
		return fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: 1\r\n\r\n%d", n)
	}
	t.Run("one request in two sends", func(t *testing.T) {
		p := newPeer(t, answers(len(get), ok))
		c := one(t, p.target, send(get[:len(get)-1]), engine.Sleep{Duration: 10 * time.Millisecond}, send(get[len(get)-1:]), read(1))
		checkPairs(t, c, []string{get}, []string{ok})
	})
	t.Run("three requests in one send", func(t *testing.T) {
		all := get + strings.Replace(get, "GET", "HEAD", 1) + get
		p := newPeer(t, answers(len(all), numbered(1)+"HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\n"+numbered(3)))
		c := one(t, p.target, send(all), read(3))
		checkPairs(t, c, []string{get, strings.Replace(get, "GET", "HEAD", 1), get},
			[]string{numbered(1), "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\n", numbered(3)})
	})
	t.Run("one read for each response", func(t *testing.T) {
		p := newPeer(t, answers(2*len(get), numbered(1)+numbered(2)))
		c := one(t, p.target, send(get+get), engine.Sleep{Duration: 50 * time.Millisecond}, read(1), read(1))
		checkPairs(t, c, []string{get, get}, []string{numbered(1), numbered(2)})
		if c.Steps[2].Responses != 1 || c.Steps[3].Responses != 1 {
			t.Errorf("the reads got %d and %d responses", c.Steps[2].Responses, c.Steps[3].Responses)
		}
	})
	t.Run("interim", func(t *testing.T) {
		const interim = "HTTP/1.1 100 Continue\r\n\r\n"
		head := "POST / HTTP/1.1\r\nHost: a\r\nExpect: 100-continue\r\nContent-Length: 2\r\n\r\n"
		p := newPeer(t, func(c *peerConn) {
			c.expect(len(get + head))
			c.say(ok + interim)
			c.expect(2)
			c.say(ok)
			c.drain()
		})
		c := one(t, p.target, send(get+head), engine.Sleep{Duration: 20 * time.Millisecond}, send("ab"), read(2))
		checkPairs(t, c, []string{get, head + "ab"}, []string{ok, ok})
		if len(c.Exchanges[0].Interim) != 0 || len(c.Exchanges[1].Interim) != 1 {
			t.Fatal("the interim response is not with its request")
		}
		equal(t, "interim", c.Exchanges[1].Interim[0].Raw, interim)
	})
	t.Run("early response", func(t *testing.T) {
		const refusal = "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
		request := "POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 100\r\n\r\n"
		p := newPeer(t, func(c *peerConn) { c.expect(len(request)); c.say(refusal) })
		c := one(t, p.target, send(request), read(2), send(strings.Repeat("a", 100)))
		equal(t, "read", c.Steps[1].Outcome, engine.OutcomeClosed)
		equal(t, "send after the close", c.Steps[2].Outcome, engine.OutcomeSkipped)
		equal(t, "sent", c.Sent, request)
		equal(t, "response", c.Exchanges[0].Response.Raw, refusal)
	})
	t.Run("unasked response", func(t *testing.T) {
		p := newPeer(t, func(c *peerConn) { c.say(ok); c.drain() })
		c := one(t, p.target, read(1), send(get))
		if len(c.Exchanges) != 1 || !c.Exchanges[0].Assumed {
			t.Error("a response that came before its request is taken as certain")
		}
	})
	t.Run("ambiguous request", func(t *testing.T) {
		request := "POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 5\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n"
		p := newPeer(t, answers(len(request), ok))
		c := one(t, p.target, send(request), read(1))
		equal(t, "assumed", c.Exchanges[0].Assumed, true)
	})
	t.Run("fewer responses", func(t *testing.T) {
		p := newPeer(t, func(c *peerConn) { c.expect(2 * len(get)); c.say(ok) })
		c := one(t, p.target, send(get+get), read(2))
		if len(c.Exchanges) != 2 || !c.Exchanges[0].Assumed || c.Exchanges[1].Response != nil {
			t.Errorf("got %+v", c.Exchanges)
		}
		equal(t, "read", c.Steps[1].Outcome, engine.OutcomeClosed)
		if c.Steps[1].Responses != 1 {
			t.Errorf("got %d responses", c.Steps[1].Responses)
		}
	})
	t.Run("tunnel", func(t *testing.T) {
		const upgrade = "GET /ws HTTP/1.1\r\nHost: a\r\nUpgrade: websocket\r\n\r\n"
		const switched = "HTTP/1.1 101 Switching Protocols\r\n\r\n"
		p := newPeer(t, func(c *peerConn) {
			c.expect(len(upgrade))
			c.say(switched)
			c.expect(3)
			c.say("\x81\x01a")
			c.drain()
		})
		c := one(t, p.target, send(upgrade), read(1), send("\x81\x01b"), engine.Sleep{Duration: 200 * time.Millisecond})
		checkPairs(t, c, []string{upgrade}, []string{switched})
		equal(t, "sent in the tunnel", c.Unparsed, "\x81\x01b")
		equal(t, "received in the tunnel", c.Leftover, "\x81\x01a")
	})
	t.Run("request through a tunnel", func(t *testing.T) {
		const connect = "CONNECT b:80 HTTP/1.1\r\nHost: b:80\r\n\r\n"
		p := newPeer(t, func(c *peerConn) {
			c.expect(len(connect))
			c.say("HTTP/1.1 200 OK\r\n\r\n")
			c.expect(len(get))
			c.say(ok)
			c.drain()
		})
		c := one(t, p.target, send(connect), read(1), send(get), read(1))
		checkPairs(t, c, []string{connect, get}, []string{"HTTP/1.1 200 OK\r\n\r\n", ok})
	})
}

func checkPairs(t *testing.T, c *engine.ConnectionResult, requests, responses []string) {
	t.Helper()
	if len(c.Exchanges) != len(requests) {
		t.Fatalf("got %d exchanges, want %d", len(c.Exchanges), len(requests))
	}
	for i, e := range c.Exchanges {
		if e.Request == nil || e.Response == nil {
			t.Fatalf("exchange %d is not a pair", i)
		}
		equal(t, "request", e.Request.Raw, requests[i])
		equal(t, "response", e.Response.Raw, responses[i])
		equal(t, "assumed", e.Assumed, false)
	}
}

// Last-byte sync on ten connections: no last byte leaves before every first part
// did, and each response goes to its request.
func TestRace(t *testing.T) {
	const connections = 10
	request := func(i int) string { return fmt.Sprintf("GET /%d HTTP/1.1\r\nHost: a\r\n\r\n", i) }
	p := startPeer(t, engine.SchemeHTTPS, func(c *peerConn) {
		first := c.expect(len(request(0)) - 1)
		c.expect(1)
		c.say(fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: 1\r\n\r\n%c", first[5]))
		c.drain()
	})
	sequence := engine.Sequence{Target: p.target}
	for i := range connections {
		data := []byte(request(i))
		last := len(data) - 1
		sequence.Connections = append(sequence.Connections, engine.Connection{ID: fmt.Sprint(i), Steps: []engine.Step{
			engine.Send{Data: data[:last]}, engine.Barrier{Name: "go"}, engine.Send{Data: data[last:]}, read(1),
		}})
	}
	result := run(t, sequence)
	for i := range connections {
		c := result.Connection(fmt.Sprint(i))
		for _, other := range result.Connections {
			if c.Steps[2].Writes[0].Start.Before(other.Steps[0].Writes[0].End) {
				t.Errorf("the last byte of %s left before the first part of %s", c.ID, other.ID)
			}
		}
		checkPairs(t, c, []string{request(i)}, []string{fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: 1\r\n\r\n%d", i)})
	}
}

// The victim sends only after the attack is answered.
func TestSignal(t *testing.T) {
	var mu sync.Mutex
	var order []string
	p := newPeer(t, func(c *peerConn) {
		request := c.expect(len("GET /a HTTP/1.1\r\n\r\n"))
		mu.Lock()
		order = append(order, request[5:6])
		mu.Unlock()
		c.say(ok)
		c.drain()
	})
	run(t, engine.Sequence{Target: p.target, Connections: []engine.Connection{
		{ID: "victim", Steps: []engine.Step{engine.Wait{Name: "poisoned"}, send("GET /v HTTP/1.1\r\n\r\n"), read(1)}},
		{ID: "attack", Steps: []engine.Step{send("GET /a HTTP/1.1\r\n\r\n"), read(1), engine.Signal{Name: "poisoned"}, engine.Signal{Name: "poisoned"}}},
	}})
	equal(t, "order", strings.Join(order, ""), "av")
}

// A dead connection still sets its signals and reaches its barriers.
func TestDeadConnectionReleasesOthers(t *testing.T) {
	p := newPeer(t, func(c *peerConn) {
		if c.expect(1) == "d" {
			return
		}
		c.drain()
	})
	result := run(t, engine.Sequence{Target: p.target, Connections: []engine.Connection{
		{ID: "dead", Steps: []engine.Step{send("d"), read(1), send("more"), engine.Signal{Name: "s"}, engine.Barrier{Name: "b"}}},
		{ID: "alive", Steps: []engine.Step{send("a"), engine.Wait{Name: "s"}, engine.Barrier{Name: "b"}, send("b")}},
	}})
	dead, alive := result.Connection("dead"), result.Connection("alive")
	equal(t, "send on the dead connection", dead.Steps[2].Outcome, engine.OutcomeSkipped)
	equal(t, "wait", alive.Steps[1].Outcome, engine.OutcomeComplete)
	equal(t, "barrier", alive.Steps[2].Outcome, engine.OutcomeComplete)
	equal(t, "sent", alive.Sent, "ab")
	// Their order is that of the openings.
	if got := p.received(2); !slices.Contains(got, "d") || !slices.Contains(got, "ab") {
		t.Errorf("the peer received %q", got)
	}
}

func TestStepDeadlines(t *testing.T) {
	p := newPeer(t, (*peerConn).drain)
	short := 20 * time.Millisecond
	result := run(t, engine.Sequence{Target: p.target, Connections: []engine.Connection{
		{ID: "a", Steps: []engine.Step{engine.Wait{Name: "late", Timeout: short}, engine.Barrier{Name: "b", Timeout: short}, send("a"), engine.Signal{Name: "done"}}},
		{ID: "b", Steps: []engine.Step{engine.Wait{Name: "done"}, engine.Signal{Name: "late"}, engine.Barrier{Name: "b"}}},
	}})
	a, b := result.Connection("a"), result.Connection("b")
	equal(t, "wait", a.Steps[0].Outcome, engine.OutcomeTimeout)
	equal(t, "barrier", a.Steps[1].Outcome, engine.OutcomeTimeout)
	equal(t, "sent", a.Sent, "a")
	equal(t, "late barrier", b.Steps[2].Outcome, engine.OutcomeComplete)
}

// The server closes, or cuts, at every point of the request: it never sees
// another connection, nor a byte that was not asked.
func TestNothingIsSentTwice(t *testing.T) {
	request := "POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 3\r\n\r\nabc"
	for first, end := range []func(*peerConn){func(*peerConn) {}, (*peerConn).reset} {
		// A connection cut before its first byte may fail to open.
		for i := first; i <= len(request); i++ {
			p := newPeer(t, func(c *peerConn) {
				c.expect(i)
				end(c)
			})
			steps := []engine.Step{send(request), read(1)}
			if i > 0 && i < len(request) {
				steps[0] = engine.Send{Data: []byte(request), Split: []int{i}, Gap: time.Millisecond}
			}
			c := one(t, p.target, steps...)
			if outcome := c.Steps[1].Outcome; outcome != engine.OutcomeClosed && outcome != engine.OutcomeReset {
				t.Errorf("closed after %d bytes: the read ended with %q", i, outcome)
			}
			if got := p.received(1)[0]; !strings.HasPrefix(request, got) {
				t.Errorf("closed after %d bytes: the peer got %q", i, got)
			}
		}
	}
}

func TestCloseStep(t *testing.T) {
	p := newPeer(t, func(c *peerConn) { c.expect(1); c.say("HTTP/1.1 200 OK\r\n\r\nabc"); c.drain() })
	c := one(t, p.target, send("a"), engine.Sleep{Duration: 200 * time.Millisecond}, engine.Close{}, send("b"), read(1), engine.Close{})
	equal(t, "send", c.Steps[3].Outcome, engine.OutcomeSkipped)
	equal(t, "read", c.Steps[4].Outcome, engine.OutcomeClosed)
	equal(t, "connection", c.Outcome, engine.OutcomeComplete)
	equal(t, "sent", c.Sent, "a")
	equal(t, "received", p.received(1)[0], "a")
	equal(t, "response", c.Exchanges[0].Response.Raw, "HTTP/1.1 200 OK\r\n\r\nabc")
}

// The deadline of the sequence ends every step, a blocked write included.
func TestSequenceDeadline(t *testing.T) {
	for _, scheme := range []string{engine.SchemeHTTP, engine.SchemeHTTPS} {
		release := make(chan struct{})
		p := startPeer(t, scheme, func(c *peerConn) {
			if handshake, ok := c.Conn.(interface{ Handshake() error }); ok {
				handshake.Handshake()
			}
			<-release
		})
		huge := engine.Send{Data: make([]byte, 64<<20)}
		start := time.Now()
		result := run(t, engine.Sequence{Target: p.target, Timeout: 500 * time.Millisecond, Connections: []engine.Connection{
			{ID: "write", Steps: []engine.Step{huge, send("more"), engine.Signal{Name: "never"}}},
			{ID: "read", Steps: []engine.Step{read(1), engine.Barrier{Name: "b"}}},
			{ID: "wait", Steps: []engine.Step{engine.Wait{Name: "never"}}},
			{ID: "sleep", Steps: []engine.Step{engine.Sleep{Duration: time.Hour}}},
		}})
		close(release)
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Errorf("the sequence took %v", elapsed)
		}
		for _, c := range result.Connections {
			equal(t, c.ID, c.Steps[0].Outcome, engine.OutcomeTimeout)
			equal(t, c.ID+" connection", c.Outcome, engine.OutcomeTimeout)
			for _, s := range c.Steps[1:] {
				equal(t, c.ID+" later", s.Outcome, engine.OutcomeSkipped)
			}
		}
		if sent := len(result.Connection("write").Sent); sent >= len(huge.Data) {
			t.Error("the write did not block")
		}
	}
}

// A context that ends gives what was done until then.
func TestCancel(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	reason := errors.New("stopped by the caller")
	came := make(chan struct{})
	p := newPeer(t, func(c *peerConn) {
		c.expect(len(get))
		c.say("HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nab")
		<-came
		cancel(reason)
		c.drain()
	})
	result, err := engine.Run(ctx, dial, engine.Sequence{Target: p.target, Observer: &closer{first: came}, Connections: []engine.Connection{{Steps: []engine.Step{send(get), read(1), send("x")}}}})
	if !errors.Is(err, reason) || result == nil {
		t.Fatalf("got %v, %v", result, err)
	}
	c := result.Connections[0]
	equal(t, "read", c.Steps[1].Outcome, engine.OutcomeCancelled)
	equal(t, "send", c.Steps[2].Outcome, engine.OutcomeSkipped)
	equal(t, "connection", c.Outcome, engine.OutcomeCancelled)
	equal(t, "content", c.Exchanges[0].Response.Content(), "ab")
}

// When a connection cannot open, none sends anything.
func TestOneFailedDial(t *testing.T) {
	p := newPeer(t, (*peerConn).drain)
	var calls atomic.Int32
	flaky := func(ctx context.Context, network, address string) (net.Conn, error) {
		if calls.Add(1) == 2 {
			time.Sleep(30 * time.Millisecond)
			return nil, errors.New("no route")
		}
		return dial(ctx, network, address)
	}
	result, err := engine.Run(context.Background(), flaky, engine.Sequence{Target: p.target, Connections: []engine.Connection{
		{ID: "a", Steps: []engine.Step{send(get)}}, {ID: "b", Steps: []engine.Step{send(get)}},
	}})
	var failed *engine.DialError
	if result != nil || !errors.As(err, &failed) || failed.Connection == "" {
		t.Errorf("got %v, %v", result, err)
	}
	equal(t, "received", strings.Join(p.received(1), ""), "")
}

// A connection of HTTP/2 that waits for its peer ends with the one that cannot open,
// or with the sequence.
func TestOpeningEnds(t *testing.T) {
	refusal := errors.New("no route")
	for _, want := range []error{refusal, context.DeadlineExceeded} {
		began := make(chan struct{})
		p := newPeer(t, func(c *peerConn) { c.expect(len(engine.Preface)); close(began); c.drain() })
		var calls atomic.Int32
		flaky := func(ctx context.Context, network, address string) (net.Conn, error) {
			if calls.Add(1) == 1 {
				return dial(ctx, network, address)
			}
			<-began
			return nil, refusal
		}
		sequence := engine.Sequence{Target: p.target, Timeout: 20 * time.Second, Connections: []engine.Connection{{ID: "a", Protocol: engine.ProtocolHTTP2}}}
		if want == refusal {
			sequence.Connections = append(sequence.Connections, engine.Connection{ID: "b", Protocol: engine.ProtocolHTTP2})
		} else {
			sequence.Timeout = 200 * time.Millisecond
		}
		start := time.Now()
		if _, err := engine.Run(context.Background(), flaky, sequence); !errors.Is(err, want) {
			t.Errorf("got %v, want %v", err, want)
		}
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("the opening took %v", took)
		}
		p.received(1)
	}
}

// A brokenConn lets one write through.
type brokenConn struct {
	net.Conn
	writes atomic.Int32
}

func (c *brokenConn) Write(p []byte) (int, error) {
	if c.writes.Add(1) > 1 {
		return 0, &net.OpError{Op: "write", Err: os.NewSyscallError("write", syscall.EPIPE)}
	}
	return len(p), nil
}

// A write that fails is not tried again, and the peer is still read.
func TestFailedWrite(t *testing.T) {
	near, far := net.Pipe()
	defer far.Close()
	conn := &brokenConn{Conn: near}
	dial := func(context.Context, string, string) (net.Conn, error) { return conn, nil }
	go func() {
		time.Sleep(20 * time.Millisecond) // the answer comes after the failure
		io.WriteString(far, ok)
	}()
	result, err := engine.Run(t.Context(), dial, engine.Sequence{
		Target:      engine.Target{Scheme: engine.SchemeHTTP, Host: "a"},
		Connections: []engine.Connection{{Steps: []engine.Step{send(get), send("lost"), send("never"), read(1)}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	c := result.Connections[0]
	for i, want := range []engine.Outcome{engine.OutcomeComplete, engine.OutcomeReset, engine.OutcomeSkipped, engine.OutcomeComplete} {
		equal(t, fmt.Sprintf("step %d", i), c.Steps[i].Outcome, want)
	}
	equal(t, "sent", c.Sent, get)
	equal(t, "writes", conn.writes.Load(), int32(2))
	if !errors.Is(c.Steps[1].Err, syscall.EPIPE) || !errors.Is(c.Steps[2].Err, syscall.EPIPE) {
		t.Errorf("got the errors %v and %v", c.Steps[1].Err, c.Steps[2].Err)
	}
}

func TestReceiveLimit(t *testing.T) {
	flood := func(c *peerConn) {
		c.expect(len(get))
		c.say("HTTP/1.1 200 OK\r\n\r\n")
		for {
			if _, err := c.Write(make([]byte, 32<<10)); err != nil {
				return
			}
		}
	}
	p := newPeer(t, flood)
	c := &run(t, engine.Sequence{Target: p.target, MaxReceived: 100_000, Connections: []engine.Connection{{Steps: []engine.Step{send(get), read(1), send("x")}}}}).Connections[0]
	equal(t, "read", c.Steps[1].Outcome, engine.OutcomeLimit)
	equal(t, "send past the limit", c.Steps[2].Outcome, engine.OutcomeComplete)
	resp := c.Exchanges[0].Response
	if len(resp.Raw) != 100_000 || resp.Complete {
		t.Errorf("got %d bytes, complete %v", len(resp.Raw), resp.Complete)
	}

	// One that sends as much as the limit has not passed it.
	exact := newPeer(t, answers(len(get), ok))
	c = &run(t, engine.Sequence{Target: exact.target, MaxReceived: int64(len(ok)), Connections: []engine.Connection{{Steps: []engine.Step{send(get), read(1)}}}}).Connections[0]
	equal(t, "at the limit", c.Steps[1].Outcome, engine.OutcomeComplete)
	equal(t, "connection at the limit", c.Outcome, engine.OutcomeComplete)

	endless := newPeer(t, func(c *peerConn) {
		c.expect(len(get))
		for {
			if _, err := c.Write([]byte(strings.Repeat("HTTP/1.1 100\n\n", 1000))); err != nil {
				return
			}
		}
	})
	c = one(t, endless.target, send(get), read(1))
	equal(t, "interim flood", c.Steps[1].Outcome, engine.OutcomeLimit)
	if n := len(c.Exchanges[0].Interim); n > engine.MaxResponses || len(c.Leftover) > 1<<20 {
		t.Errorf("%d interim responses kept, and %d bytes after them", n, len(c.Leftover))
	}

	head := newPeer(t, func(c *peerConn) {
		c.expect(len(get))
		io.WriteString(c.Conn, "HTTP/1.1 200 OK\r\nA: "+strings.Repeat("a", 2*engine.MaxHead))
		c.drain()
	})
	equal(t, "head too large", one(t, head.target, send(get), read(1)).Steps[1].Outcome, engine.OutcomeLimit)
}

func TestInvalidSequences(t *testing.T) {
	target := engine.Target{Scheme: "http", Host: "127.0.0.1", Port: 1}
	steps := func(steps ...engine.Step) []engine.Connection { return []engine.Connection{{ID: "a", Steps: steps}} }
	abc := []byte("abc")
	for name, s := range map[string]engine.Sequence{
		"no target":       {Connections: steps()},
		"no connection":   {Target: target},
		"same ID":         {Target: target, Connections: []engine.Connection{{}, {}}},
		"timeout":         {Target: target, Connections: steps(), Timeout: -1},
		"limit":           {Target: target, Connections: steps(), MaxReceived: -1},
		"split at 0":      {Target: target, Connections: steps(engine.Send{Data: abc, Split: []int{0}})},
		"split at end":    {Target: target, Connections: steps(engine.Send{Data: abc, Split: []int{3}})},
		"split order":     {Target: target, Connections: steps(engine.Send{Data: abc, Split: []int{2, 1}})},
		"no response":     {Target: target, Connections: steps(engine.Read{})},
		"negative sleep":  {Target: target, Connections: steps(engine.Sleep{Duration: -1})},
		"unknown signal":  {Target: target, Connections: steps(engine.Wait{Name: "x"})},
		"barrier twice":   {Target: target, Connections: steps(engine.Barrier{Name: "x"}, engine.Barrier{Name: "x"})},
		"nil step":        {Target: target, Connections: steps(nil)},
		"pointer to step": {Target: target, Connections: steps(&engine.Close{})},
	} {
		dialed := false
		_, err := engine.Run(context.Background(), func(context.Context, string, string) (net.Conn, error) {
			dialed = true
			return nil, errors.New("dialed")
		}, s)
		var invalid *engine.SequenceError
		if !errors.As(err, &invalid) || dialed {
			t.Errorf("%s: got %v, dialed %v", name, err, dialed)
		}
	}
	if _, err := engine.Run(context.Background(), nil, engine.Sequence{Target: target, Connections: steps()}); err == nil {
		t.Error("a nil dialer was accepted")
	}
}

// A generous connection gives all that it has at once, as the system does with
// what came in one go.
type generous struct {
	net.Conn
	answer []byte
	asked  chan struct{}
	once   sync.Once
}

func (g *generous) Write(p []byte) (int, error) {
	g.once.Do(func() { close(g.asked) })
	return len(p), nil
}

func (g *generous) Read(p []byte) (int, error) {
	<-g.asked
	if len(g.answer) == 0 {
		return g.Conn.Read(p)
	}
	n := copy(p, g.answer)
	g.answer = nil // the rest comes too late: the sequence has closed
	return n, nil
}

// What comes along with the last response is not cut by the size of a read.
func TestLeftoverAtOnce(t *testing.T) {
	near, far := net.Pipe()
	defer far.Close()
	const first = "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"
	rest := strings.Repeat("x", 20_000)
	conn := &generous{Conn: near, answer: []byte(first + rest), asked: make(chan struct{})}
	dial := func(context.Context, string, string) (net.Conn, error) { return conn, nil }
	result, err := engine.Run(t.Context(), dial, engine.Sequence{
		Target:      engine.Target{Scheme: engine.SchemeHTTP, Host: "a", Port: 80},
		Connections: []engine.Connection{{Steps: []engine.Step{engine.Send{Data: []byte("GET / HTTP/1.1\r\nHost: a\r\n\r\n")}, engine.Read{Responses: 1, Timeout: 5 * time.Second}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := len(result.Connections[0].Leftover); got != len(rest) {
		t.Errorf("%d bytes are left over, of %d", got, len(rest))
	}
}
