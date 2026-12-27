package engine_test

import (
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/JoshuaMart/voight/engine"
)

// against starts a session whose peer is played frame by frame, and has said nothing.
func against(t *testing.T, options engine.SessionOptions) (*engine.Session, *streamPeer) {
	t.Helper()
	checkLeaks(t)
	ours, theirs := wire(t)
	s := engine.NewSession(ours, options)
	t.Cleanup(func() { theirs.Close(); s.Close() })
	p := framed(&peerConn{Conn: theirs, t: t})
	if options.Client {
		p.expect(len(engine.Preface))
	}
	return s, p
}

// greeted is the same with a peer that has started as it must.
func greeted(t *testing.T, options engine.SessionOptions, settings ...http2.Setting) (*engine.Session, *streamPeer) {
	t.Helper()
	s, p := against(t, options)
	if !options.Client {
		p.say(engine.Preface)
	}
	p.framer.WriteSettings(settings...)
	return s, p
}

// What the protocol asks of an endpoint, whatever its streams do.
func TestLinkAnswers(t *testing.T) {
	s, p := greeted(t, engine.SessionOptions{Client: true})
	st, err := s.Open(nil, fieldsOf("GET", "/"), true)
	if err != nil {
		t.Fatal(err)
	}
	p.framer.WritePing(false, [8]byte{'1', '2', '3', '4', '5', '6', '7', '8'})
	p.framer.WritePriority(1, http2.PriorityParam{Weight: 1})
	p.framer.WriteRawFrame(0x42, 0xff, 1, []byte("unknown"))
	// A push is refused, and its block still feeds the tables of the next ones.
	shared := engine.Field{Name: "x-shared", Value: "value"}
	p.encoder.WriteField(hpack.HeaderField{Name: shared.Name, Value: shared.Value})
	p.framer.WritePushPromise(http2.PushPromiseParam{StreamID: 1, PromiseID: 2, BlockFragment: p.block.Bytes(), EndHeaders: true})
	p.head(1, true, engine.Field{Name: ":status", Value: "200"}, shared)
	if head, err := st.ReadHead(); err != nil || len(head.Fields) != 2 || head.Fields[1] != shared {
		t.Errorf("got the head %q: %v", head.Fields, err)
	}
	var got []string
	for last := ""; last != `RST_STREAM 2 "REFUSED_STREAM"`; {
		frame, ok := p.any()
		if !ok {
			t.Fatalf("the push is not refused: got %q", got)
		}
		last = frame.String()
		got = append(got, last)
	}
	for _, want := range []string{"SETTINGS 0 ack", `PING 0 "12345678" ack`} {
		if !slices.Contains(got, want) {
			t.Errorf("no %s in %q", want, got)
		}
	}
}

// A peer that keeps no table is sent no reference to one.
func TestLinkWithoutTables(t *testing.T) {
	s, p := against(t, engine.SessionOptions{Client: true})
	p.decoder = hpack.NewDecoder(0, nil)
	p.framer.WriteSettings(http2.Setting{ID: http2.SettingHeaderTableSize, Val: 0})
	if err := s.Settled(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	fields := fieldsOf("GET", "/", engine.Field{Name: "x-again", Value: "value"})
	for range 2 {
		if _, err := s.Open(nil, fields, true); err != nil {
			t.Fatal(err)
		}
		if got := p.next(); !slices.Equal(got.fields, fields) {
			t.Errorf("got %v", got)
		}
	}
}

// A peer that breaks the rules is told why with a GOAWAY, and the caller too.
func TestLinkFaults(t *testing.T) {
	const settings = "\x00\x00\x00\x04\x00\x00\x00\x00\x00"
	for name, test := range map[string]struct {
		client bool
		raw    string
		want   string
	}{
		"no preface":         {false, strings.Repeat("GET / HTTP/1.1\r\n", 2), "PROTOCOL_ERROR"},
		"no settings":        {true, "\x00\x00\x08\x06\x00\x00\x00\x00\x0012345678", "PROTOCOL_ERROR"},
		"settings answered":  {true, "\x00\x00\x00\x04\x01\x00\x00\x00\x00", "PROTOCOL_ERROR"},
		"size of its frames": {true, "\x00\x00\x06\x04\x00\x00\x00\x00\x00\x00\x05\x00\x00\x00\x01", "PROTOCOL_ERROR"},
		"not frames":         {true, settings + "HTTP/1.1 400 Bad Request\r\n\r\n", "FRAME_SIZE_ERROR"},
		"frame too large":    {true, settings + "\x00\x40\x01\x00\x00\x00\x00\x00\x01", "FRAME_SIZE_ERROR"},
		"bad block":          {true, settings + "\x00\x00\x01\x01\x04\x00\x00\x00\x01\xff", "COMPRESSION_ERROR"},
		"bad index":          {true, settings + "\x00\x00\x02\x01\x04\x00\x00\x00\x01\xff\x7f", "COMPRESSION_ERROR"},
		"cut headers":        {true, settings + "\x00\x00\x01\x01\x00\x00\x00\x00\x01\x88\x00\x00\x00\x00\x00\x00\x00\x00\x01", "PROTOCOL_ERROR"},
		"headers of another": {true, settings + "\x00\x00\x01\x01\x00\x00\x00\x00\x01\x88\x00\x00\x01\x09\x04\x00\x00\x00\x03\x88", "PROTOCOL_ERROR"},
		"continuation":       {true, settings + "\x00\x00\x01\x09\x04\x00\x00\x00\x01\x88", "PROTOCOL_ERROR"},
		"window too big":     {true, settings + "\x00\x00\x04\x08\x00\x00\x00\x00\x00\x7f\xff\xff\xff", "FLOW_CONTROL_ERROR"},
		"padding too long":   {true, settings + "\x00\x00\x02\x01\x0c\x00\x00\x00\x01\x09\x88", "PROTOCOL_ERROR"},
	} {
		t.Run(name, func(t *testing.T) {
			s, p := against(t, engine.SessionOptions{Client: test.client})
			p.say(test.raw)
			if got := p.wait(http2.FrameGoAway); got.data != test.want {
				t.Fatalf("the peer is told %s, want %s", got, test.want)
			}
			_, err := s.Accept()
			if settled := s.Settled(10 * time.Second); settled != nil { // nil when its settings came
				equal(t, "settled", settled, err)
			}
			var broken *engine.LinkError
			if !errors.As(err, &broken) || broken.Code != test.want {
				t.Errorf("the session ended with %v", err)
			}
		})
	}
}

// A peer that goes past what it was given loses the stream, and no other.
func TestPeerPastItsLimits(t *testing.T) {
	t.Run("streams", func(t *testing.T) {
		s, p := greeted(t, engine.SessionOptions{MaxStreams: 1})
		p.head(1, true, fieldsOf("GET", "/a")...)
		p.head(3, true, fieldsOf("GET", "/b")...)
		equal(t, "one too many", p.wait(http2.FrameRSTStream).String(), `RST_STREAM 3 "REFUSED_STREAM"`)
		first, _ := accept(t, s)
		first.WriteHead(status("204"), true)
		p.wait(http2.FrameHeaders)
		p.head(3, true, fieldsOf("GET", "/old")...) // the number of a stream that is over
		p.head(5, true, fieldsOf("GET", "/c")...)
		next, _ := accept(t, s)
		equal(t, "next", next.ID(), uint32(5))
	})
	t.Run("window", func(t *testing.T) {
		s, p := greeted(t, engine.SessionOptions{})
		p.head(1, false, fieldsOf("POST", "/a")...)
		p.head(3, false, fieldsOf("POST", "/b")...)
		for range 1<<20/(16<<10) + 1 {
			p.framer.WriteData(1, false, make([]byte, 16<<10))
		}
		equal(t, "one byte too many", p.wait(http2.FrameRSTStream).String(), `RST_STREAM 1 "FLOW_CONTROL_ERROR"`)
		p.framer.WriteData(3, true, []byte("fine"))
		flood, _ := accept(t, s)
		var reset *engine.StreamError
		if got, err := io.ReadAll(flood); len(got) != 1<<20 || !errors.As(err, &reset) || !reset.Local {
			t.Errorf("read %d bytes, then %v", len(got), err)
		}
		other, _ := accept(t, s)
		equal(t, "the other stream", readPiece(t, other), "fine")
	})
	t.Run("interim responses", func(t *testing.T) {
		s, p := greeted(t, engine.SessionOptions{Client: true})
		if _, err := s.Open(nil, fieldsOf("GET", "/"), true); err != nil {
			t.Fatal(err)
		}
		for range 101 {
			p.head(1, false, status("103")...)
		}
		equal(t, "one too many", p.wait(http2.FrameRSTStream).String(), `RST_STREAM 1 "ENHANCE_YOUR_CALM"`)
	})
	t.Run("empty update", func(t *testing.T) {
		s, p := greeted(t, engine.SessionOptions{})
		p.head(1, false, fieldsOf("POST", "/a")...)
		p.head(3, true, fieldsOf("GET", "/b")...)
		p.framer.WriteWindowUpdate(1, 0)
		equal(t, "reset", p.wait(http2.FrameRSTStream).String(), `RST_STREAM 1 "PROTOCOL_ERROR"`)
		broken, _ := accept(t, s)
		<-broken.Cut()
		other, _ := accept(t, s)
		if err := other.WriteHead(status("204"), true); err != nil {
			t.Error(err)
		}
	})
	t.Run("trailers", func(t *testing.T) {
		_, p := greeted(t, engine.SessionOptions{})
		for range engine.MaxHeaders + 10 {
			p.head(1, false, engine.Field{Name: "a", Value: "b"})
		}
		equal(t, "one too many", p.wait(http2.FrameRSTStream).String(), `RST_STREAM 1 "ENHANCE_YOUR_CALM"`)
	})
}

// What is not a usual answer is told as what it is.
func TestOddAnswers(t *testing.T) {
	s, p := greeted(t, engine.SessionOptions{Client: true})
	empty, _ := s.Open(nil, fieldsOf("GET", "/empty"), true)
	large, _ := s.Open(nil, fieldsOf("GET", "/large"), true)
	p.framer.WriteData(1, true, nil)
	var odd *engine.StreamError
	if head, err := empty.ReadHead(); !errors.As(err, &odd) || !odd.Local {
		t.Errorf("got the head %v of an answer that has none: %v", head, err)
	}
	fields := status("200")
	for range engine.MaxHead / 1000 {
		fields = append(fields, engine.Field{Name: "a", Value: strings.Repeat("v", 1000)})
	}
	p.head(3, true, fields...)
	if head, err := large.ReadHead(); err != nil || !head.Truncated || len(head.Fields) < 2 || len(head.Fields) >= len(fields) {
		t.Errorf("got %d fields of %d, truncated %v: %v", len(head.Fields), len(fields), head.Truncated, err)
	}
}

// The answers to a peer that asks and does not read are bounded. One that reads may
// ask as much as it wants.
func TestPingFlood(t *testing.T) {
	const pings = 70_000 // their answers have 1.2 MB
	for _, reads := range []bool{true, false} {
		checkLeaks(t)
		ours, theirs := net.Pipe() // it holds nothing between the two
		s := engine.NewSession(ours, engine.SessionOptions{Client: true})
		if reads {
			go io.Copy(io.Discard, theirs)
		}
		framer := http2.NewFramer(theirs, nil)
		err := framer.WriteSettings()
		for i := 0; i < pings && err == nil; i++ {
			err = framer.WritePing(false, [8]byte{})
		}
		if (err == nil) != reads {
			t.Errorf("a peer that reads (%v) got %v", reads, err)
		}
		s.Close()
		theirs.Close()
	}
}

// A stuckConn lets one write through. The next one waits, then fails.
type stuckConn struct {
	net.Conn
	writes atomic.Int32
	cut    chan struct{}
}

func (c *stuckConn) Write(p []byte) (int, error) {
	if c.writes.Add(1) == 1 {
		return c.Conn.Write(p)
	}
	<-c.cut
	return 0, errCut
}

var errCut = errors.New("cut")

// A write that fails is told to all those who wait for theirs.
func TestLinkFailedWrite(t *testing.T) {
	checkLeaks(t)
	ours, theirs := wire(t)
	conn := &stuckConn{Conn: ours, cut: make(chan struct{})}
	s := engine.NewSession(conn, engine.SessionOptions{Client: true})
	defer theirs.Close()
	framed(&peerConn{Conn: theirs, t: t}).expect(len(engine.Preface)) // the first write has left
	const requests = 5
	failed := make(chan error, requests)
	for i := range requests {
		go func() { _, err := s.Open(nil, fieldsOf("GET", "/"), true); failed <- err }()
		for i == 0 && conn.writes.Load() < 2 { // it leaves alone, and the others wait behind
			time.Sleep(time.Millisecond)
		}
	}
	for len(s.OpenStreams()) < requests { // all are queued
		time.Sleep(time.Millisecond)
	}
	close(conn.cut)
	for range requests {
		select {
		case err := <-failed:
			if !errors.Is(err, errCut) {
				t.Errorf("got the error %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("one still waits")
		}
	}
	s.Close()
	if n := conn.writes.Load(); n != 2 {
		t.Errorf("%d writes, want one that failed", n)
	}
}

// A GOAWAY ends the streams that the peer has not seen, and those only. The caller
// can send them again elsewhere.
func TestSessionGoAway(t *testing.T) {
	s, p := greeted(t, engine.SessionOptions{Client: true})
	seen, _ := s.Open(nil, fieldsOf("GET", "/seen"), true)
	unseen, _ := s.Open(nil, fieldsOf("GET", "/unseen"), true)
	p.framer.WriteGoAway(1, http2.ErrCodeNo, nil)
	var refused *engine.StreamError
	if _, err := unseen.ReadHead(); !errors.As(err, &refused) || refused.Code != uint32(http2.ErrCodeRefusedStream) || refused.Reason != "GOAWAY NO_ERROR" {
		t.Errorf("got the error %v", err)
	}
	p.respond(1, "200", "last")
	if _, err := seen.ReadHead(); err != nil {
		t.Error(err)
	}
	equal(t, "body", readPiece(t, seen), "last")
}

// That of a client says nothing of its own streams. After ours, new ones are refused.
func TestSessionGoAwayOfAClient(t *testing.T) {
	s, p := greeted(t, engine.SessionOptions{})
	p.head(1, true, fieldsOf("GET", "/a")...)
	p.framer.WriteGoAway(0, http2.ErrCodeNo, nil)
	for s.GoAway() == nil {
		if _, err := s.NextGoAway(nil); err != nil {
			t.Fatal(err)
		}
	}
	st, _ := accept(t, s)
	if err := st.WriteHead(status("204"), true); err != nil {
		t.Errorf("the GOAWAY of a client ended its request: %v", err)
	}
	s.Leave(1, 0, nil)
	p.head(3, true, fieldsOf("GET", "/late")...)
	equal(t, "after ours", p.wait(http2.FrameRSTStream).String(), `RST_STREAM 3 "REFUSED_STREAM"`)
}
