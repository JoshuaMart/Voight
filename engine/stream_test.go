package engine_test

import (
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// A relay reads the head of a request, sends it, and gets the body only once the
// target has asked for it.
func TestRequestReaderStreams(t *testing.T) {
	const head = "POST /up HTTP/1.1\r\nHost: a\r\nExpect: 100-continue\r\nTransfer-Encoding: chunked\r\n\r\n"
	const body = "3\r\nabc\r\n0\r\nT: 1\r\n\r\n"
	p := newPeer(t, func(c *peerConn) {
		c.expect(len(head))
		c.say("HTTP/1.1 100 Continue\r\n\r\n")
		c.expect(len(body))
		c.say(ok)
		c.expect(len(get))
		c.say(ok)
		c.drain()
	})
	client, relay := net.Pipe()
	defer client.Close()
	defer relay.Close()
	go func() {
		io.WriteString(client, head)
		client.Read(make([]byte, 100)) // the 100
		io.WriteString(client, body[:4])
		io.WriteString(client, body[4:]+get)
	}()

	requests, target := engine.NewRequestReader(relay), open(t, p.target)
	req, err := requests.ReadRequest()
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "head", req.Head.Raw, head)
	equal(t, "framing", req.Head.Framing, engine.FramingChunked)
	equal(t, "complete", req.Complete(), false)
	if req.Head.Start.IsZero() || req.Head.End.Before(req.Head.Start) {
		t.Errorf("got times %v and %v", req.Head.Start, req.Head.End)
	}
	if _, err := requests.ReadRequest(); !errors.Is(err, engine.ErrUnreadBody) {
		t.Errorf("got %v, want ErrUnreadBody", err)
	}
	target.Write(req.Head.Raw)
	interim, err := target.ReadResponse()
	if err != nil {
		t.Fatal(err)
	}
	relay.Write(interim.Head.Raw)
	if n, err := io.Copy(target, req); err != nil || n != int64(len(body)) {
		t.Fatalf("%d bytes of body, %v", n, err)
	}
	equal(t, "complete", req.Complete(), true)
	if req.End().Before(req.Head.End) {
		t.Error("the body ended before the head")
	}
	response, err := target.ReadResponse()
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "method", response.Method(), "POST")
	io.Copy(io.Discard, response)

	next, err := requests.ReadRequest()
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "next request", next.Head.Raw, get)
	equal(t, "offset", next.Head.Offset, int64(len(head+body)))
	equal(t, "without a body", next.Complete(), true)
	target.Write(next.Head.Raw)
	target.ReadResponse()
	target.Close()
	equal(t, "relayed", p.received(1)[0], head+body+get)
}

// A relay learns that a client says something, without taking it.
func TestRequestReaderWait(t *testing.T) {
	client, relay := net.Pipe()
	defer relay.Close()
	requests := engine.NewRequestReader(relay)
	relay.SetReadDeadline(time.Now().Add(10 * time.Second))
	next := make(chan struct{})
	go func() {
		io.WriteString(client, "POST / HTTP/1.1\r\nHost: a\r\nTransfer-Encoding: chunked\r\n\r\n")
		<-next
		io.WriteString(client, "1\na\r\n0\r\n\r\n")
		client.Close()
	}()
	for range 2 {
		if err := requests.Wait(); err != nil || len(requests.Buffered()) == 0 {
			t.Fatalf("got %v, with %d bytes", err, len(requests.Buffered()))
		}
	}
	close(next)
	req, err := requests.ReadRequest()
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "notices of the head", len(req.Notices()), 0)
	if err := requests.Wait(); !errors.Is(err, engine.ErrUnreadBody) {
		t.Errorf("got %v, want ErrUnreadBody", err)
	}
	if _, err := requests.Read(make([]byte, 1)); !errors.Is(err, engine.ErrUnreadBody) {
		t.Errorf("got %v, want ErrUnreadBody", err)
	}
	io.Copy(io.Discard, req)
	equal(t, "notices with the body", strings.Join(kinds(req.Notices()), " "), "ambiguous-framing bare-lf")
	equal(t, "notices of the head", len(req.Head.Notices), 0)
	if err := requests.Wait(); err != io.EOF {
		t.Errorf("got %v, want io.EOF", err)
	}
}

func TestRequestReaderEnds(t *testing.T) {
	client, relay := net.Pipe()
	defer relay.Close()
	requests := engine.NewRequestReader(relay)
	const connect = "CONNECT a:1 HTTP/1.1\r\nHost: a:1\r\n\r\n"
	go func() {
		io.WriteString(client, connect[:9])
		time.Sleep(50 * time.Millisecond)
		io.WriteString(client, connect[9:]+"\x16\x03")
		io.WriteString(client, "\x01")
		io.WriteString(client, "POST / HTTP/1.1\r\nContent-Length: 5\r\n\r\nab")
		client.Close()
	}()
	// A timeout in the middle of a head loses nothing.
	for len(requests.Buffered()) == 0 {
		relay.SetReadDeadline(time.Now().Add(10 * time.Millisecond))
		if _, err := requests.ReadRequest(); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("got %v, want a timeout", err)
		}
	}
	relay.SetReadDeadline(time.Time{})
	req, err := requests.ReadRequest()
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "method", req.Head.Method, "CONNECT")
	// What follows is not HTTP: it can be seen before it is taken.
	equal(t, "buffered", requests.Buffered(), "\x16\x03")
	hello := make([]byte, 3)
	if _, err := io.ReadFull(requests, hello); err != nil || string(hello) != "\x16\x03\x01" {
		t.Errorf("got %q, %v", hello, err)
	}
	if req, err = requests.ReadRequest(); err != nil {
		t.Fatal(err)
	}
	if body, err := readAll(req, 10); string(body) != "ab" || err != io.ErrUnexpectedEOF || req.Complete() {
		t.Errorf("got %q, %v", body, err)
	}

	if _, err := engine.NewRequestReader(strings.NewReader("")).ReadRequest(); err != io.EOF {
		t.Errorf("got %v, want io.EOF", err)
	}
}

// A request is read the same way from bytes alone and from a client that sends
// them in pieces.
func FuzzStreamedRequests(f *testing.F) {
	for _, s := range seeds {
		f.Add([]byte(s), uint8(1))
		f.Add([]byte(s), uint8(9))
	}
	f.Fuzz(func(t *testing.T, stream []byte, size uint8) {
		requests := engine.NewRequestReader(&scriptedConn{data: stream, piece: int(size) + 1})
		rest := stream
		for {
			streamed, err := requests.ReadRequest()
			if err != nil {
				break
			}
			var want *engine.Request
			offset := int64(len(stream) - len(rest))
			want, rest = engine.ParseRequest(rest)
			body, _ := readAll(streamed, 5)
			sameBytes(t, append(append([]byte(nil), streamed.Head.Raw...), body...), want.Raw)
			if streamed.Complete() != want.Complete || streamed.Head.Framing != want.Framing || streamed.Head.Offset != offset {
				t.Fatalf("got %v, %s at %d, want %v, %s at %d", streamed.Complete(), streamed.Head.Framing, streamed.Head.Offset, want.Complete, want.Framing, offset)
			}
			if !streamed.Complete() {
				return
			}
		}
		sameBytes(t, requests.Buffered(), rest)
	})
}
