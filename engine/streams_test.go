package engine_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/JoshuaMart/voight/engine"
)

// A streamPeer is the server side of a connection of HTTP/2. It answers nothing on
// its own: its script reads the frames one by one, and says what it wants.
type streamPeer struct {
	*peerConn
	framer  *http2.Framer
	decoder *hpack.Decoder
	encoder *hpack.Encoder
	block   bytes.Buffer
}

// A seen is a frame that the peer received.
type seen struct {
	kind   http2.FrameType
	stream uint32
	fields []engine.Field
	data   string
	end    bool
	ack    bool
}

func (s seen) String() string {
	text := fmt.Sprintf("%s %d", s.kind, s.stream)
	for _, f := range s.fields {
		text += fmt.Sprintf(" %q=%q", f.Name, f.Value)
	}
	if s.kind == http2.FrameData || s.data != "" {
		text += fmt.Sprintf(" %q", s.data)
	}
	if s.end {
		text += " end"
	}
	if s.ack {
		text += " ack"
	}
	return text
}

// newStreamPeer starts a server whose script begins after the preface.
func newStreamPeer(t *testing.T, scheme string, script func(*streamPeer), settings ...http2.Setting) *peer {
	return startPeer(t, scheme, func(c *peerConn) {
		if got := c.expect(len(engine.Preface)); got != engine.Preface {
			t.Errorf("the connection starts with %q", got)
		}
		p := framed(c)
		p.framer.WriteSettings(settings...)
		script(p)
	})
}

// framed is a peer that has said nothing.
func framed(c *peerConn) *streamPeer {
	p := &streamPeer{peerConn: c, framer: http2.NewFramer(c.Conn, c), decoder: hpack.NewDecoder(4096, nil)}
	p.encoder = hpack.NewEncoder(&p.block)
	p.framer.AllowIllegalReads, p.framer.AllowIllegalWrites = true, true
	return p
}

// next returns the next frame that is not about the connection itself.
func (p *streamPeer) next() seen {
	for {
		s, ok := p.any()
		if !ok || s.kind != http2.FrameSettings && s.kind != http2.FrameWindowUpdate && s.kind != http2.FramePing {
			return s
		}
	}
}

// wait returns the next frame of a type, whatever comes before it.
func (p *streamPeer) wait(kind http2.FrameType) seen {
	for {
		s, ok := p.any()
		if !ok {
			p.t.Errorf("no %s came", kind)
		}
		if !ok || s.kind == kind {
			return s
		}
	}
}

// read checks that a frame is not larger than what the peer accepts.
func (p *streamPeer) read() (http2.Frame, error) {
	frame, err := p.framer.ReadFrame()
	if err == nil && frame.Header().Length > 16<<10 {
		p.t.Errorf("%v is too large", frame.Header())
	}
	return frame, err
}

// any returns the next frame, and answers to a ping. The data of a frame that ends
// something is its code.
func (p *streamPeer) any() (seen, bool) {
	p.SetReadDeadline(time.Now().Add(10 * time.Second))
	frame, err := p.read()
	if errors.Is(err, os.ErrDeadlineExceeded) {
		p.t.Error("the engine says nothing more, and does not close the connection")
	}
	if err != nil {
		return seen{}, false
	}
	s := seen{kind: frame.Header().Type, stream: frame.Header().StreamID}
	switch f := frame.(type) {
	case *http2.SettingsFrame:
		s.ack = f.IsAck()
	case *http2.RSTStreamFrame:
		s.data = f.ErrCode.String()
	case *http2.GoAwayFrame:
		s.data = f.ErrCode.String()
	case *http2.DataFrame:
		s.data, s.end = string(f.Data()), f.StreamEnded()
	case *http2.PingFrame:
		s.data = string(f.Data[:])
		if s.ack = f.IsAck(); !s.ack {
			p.framer.WritePing(true, f.Data)
		}
	case *http2.HeadersFrame:
		s.end = f.StreamEnded()
		block := bytes.Clone(f.HeaderBlockFragment())
		for ended := f.HeadersEnded(); !ended; {
			more, err := p.read()
			next, ok := more.(*http2.ContinuationFrame)
			if err != nil || !ok {
				p.t.Errorf("the headers of stream %d are cut by %v: %v", s.stream, more, err)
				return s, false
			}
			block, ended = append(block, next.HeaderBlockFragment()...), next.HeadersEnded()
		}
		fields, err := p.decoder.DecodeFull(block)
		if err != nil {
			p.t.Errorf("the headers of stream %d: %v", s.stream, err)
		}
		for _, f := range fields {
			s.fields = append(s.fields, engine.Field{Name: f.Name, Value: f.Value})
		}
	}
	return s, true
}

// respond writes the head of an answer, and its body unless it is empty.
func (p *streamPeer) respond(stream uint32, status, body string) {
	p.head(stream, body == "", engine.Field{Name: ":status", Value: status})
	if body != "" {
		p.framer.WriteData(stream, true, []byte(body))
	}
}

func (p *streamPeer) head(stream uint32, end bool, fields ...engine.Field) {
	p.block.Reset()
	for _, f := range fields {
		p.encoder.WriteField(hpack.HeaderField{Name: f.Name, Value: f.Value})
	}
	p.framer.WriteHeaders(http2.HeadersFrameParam{StreamID: stream, BlockFragment: p.block.Bytes(), EndStream: end, EndHeaders: true})
}

// serve answers every whole request with its number, until the end.
func (p *streamPeer) serve() {
	for {
		s, ok := p.any()
		if !ok {
			return
		}
		if s.end {
			p.respond(s.stream, "200", fmt.Sprintf("answer %d", s.stream))
		}
	}
}

func fieldsOf(method, path string, more ...engine.Field) []engine.Field {
	return engine.RequestFields(method, "https", "lab.test", path, more, nil)
}

// streams plays the steps of one connection of HTTP/2.
func streams(t *testing.T, target engine.Target, steps ...engine.Step) *engine.ConnectionResult {
	t.Helper()
	return &run(t, engine.Sequence{Target: target, Connections: []engine.Connection{{Protocol: engine.ProtocolHTTP2, Steps: steps}}}).Connections[0]
}

func TestStreamFidelity(t *testing.T) {
	for _, scheme := range []string{engine.SchemeHTTP, engine.SchemeHTTPS} {
		t.Run(scheme, func(t *testing.T) {
			fields := []engine.Field{
				{":path", "/a b"}, {":method", "GET / HTTP/1.1\r\nHost: evil\r\n\r\n"}, {":scheme", "gopher"}, {":authority", "x"}, {":path", "/twice"},
				{"Upper", "\x00\xff"}, {"a:b", ""}, {"", "no name"}, {"transfer-encoding", "chunked"}, {"content-length", "9999"},
				{"cookie", "a=1"}, {"cookie", "b=2"}, {"x", " spaces \r\nsmuggled: 1"}, {"long", strings.Repeat("v", 40000)},
			}
			var got []seen
			p := newStreamPeer(t, scheme, func(p *streamPeer) {
				got = append(got, p.next(), p.next(), p.next())
				p.respond(1, "200", "hello")
				p.drain()
			})
			c := streams(t, p.target, engine.Submit{Fields: fields, Body: []byte("0\r\n\r\nbody"), Trailers: []engine.Field{{"X", "\n"}}}, read(1))
			p.received(1)
			if !slices.Equal(got[0].fields, fields) || got[0].stream != 1 || got[0].end {
				t.Errorf("the peer got %.300v", got[0])
			}
			equal(t, "body", got[1].String(), `DATA 1 "0\r\n\r\nbody"`)
			equal(t, "trailers", got[2].String(), `HEADERS 1 "X"="\n" end`)
			e := c.Exchanges[0]
			if gotFields, trailers := e.Request.Fields(); !slices.Equal(gotFields, fields) || len(trailers) != 1 || e.Request.Raw != nil || !e.Request.Complete {
				t.Errorf("the request is read as %.300q", e.Request.Listing())
			}
			equal(t, "response", e.Response.Listing(), "HTTP/2\n:status: 200\n\nhello")
			equal(t, "outcome", c.Outcome, engine.OutcomeComplete)
			if e.Response.Status != 200 || !e.Response.Complete || e.Stream != 1 || e.Assumed {
				t.Errorf("got the exchange %+v", e)
			}
			if !strings.HasPrefix(string(c.Sent), engine.Preface) || p.received(1)[0] != string(c.Sent) {
				t.Error("what is told as sent is not what the peer got")
			}
		})
	}
}

func TestStreamResponses(t *testing.T) {
	p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
		for range 4 {
			p.next()
		}
		p.head(3, false, engine.Field{Name: ":status", Value: "103"}, engine.Field{Name: "link", Value: "a"})
		p.head(1, false, engine.Field{Name: ":status", Value: "200"}, engine.Field{Name: "x", Value: "1"})
		p.framer.WriteData(1, false, []byte("one "))
		p.head(3, true, engine.Field{Name: ":status", Value: "204"})
		p.framer.WriteDataPadded(1, false, []byte("two"), make([]byte, 50))
		p.head(1, true, engine.Field{Name: "grpc-status", Value: "0"})
		p.framer.WriteRSTStream(5, http2.ErrCodeRefusedStream)
		p.head(7, false, engine.Field{Name: ":status", Value: "200"})
		p.framer.WriteData(7, false, []byte("half"))
		p.framer.WriteRSTStream(7, http2.ErrCodeInternal)
		p.drain()
	})
	get := engine.Submit{Fields: fieldsOf("GET", "/")}
	c := streams(t, p.target, get, get, get, get, engine.Read{Responses: 4, Timeout: 10 * time.Second})
	if len(c.Exchanges) != 4 {
		t.Fatalf("got %d exchanges", len(c.Exchanges))
	}
	equal(t, "first", c.Exchanges[0].Response.Listing(), "HTTP/2\n:status: 200\nx: 1\nHTTP/2 trailers\ngrpc-status: 0\n\none two")
	equal(t, "second", c.Exchanges[1].Response.Listing(), "HTTP/2\n:status: 204\n\n")
	equal(t, "interim", c.Exchanges[1].Interim[0].Listing(), "HTTP/2\n:status: 103\nlink: a\n\n")
	equal(t, "third", c.Exchanges[2].Reset, "RST_STREAM REFUSED_STREAM")
	if c.Exchanges[2].Response != nil {
		t.Error("a refused stream has a response")
	}
	equal(t, "fourth", c.Exchanges[3].Reset, "RST_STREAM INTERNAL_ERROR")
	equal(t, "half", c.Exchanges[3].Response.Body, "half")
	if c.Exchanges[3].Response.Complete {
		t.Error("a response that was reset is told complete")
	}
	last := c.Steps[4]
	if last.Outcome != engine.OutcomeReset || last.Responses != 2 {
		t.Errorf("the read ended with %s and %d responses: %v", last.Outcome, last.Responses, last.Err)
	}
}

// A server may end a stream once it has answered: that is one response, and a read of
// two waits for the other.
func TestStreamResetOnceWhole(t *testing.T) {
	p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
		p.next()
		p.next()
		p.respond(1, "413", "too large")
		p.framer.WriteRSTStream(1, http2.ErrCodeNo)
		time.Sleep(100 * time.Millisecond) // a read that ends too early closes the connection
		p.respond(3, "200", "late")
		p.drain()
	})
	get := engine.Submit{Fields: fieldsOf("GET", "/")}
	c := streams(t, p.target, get, get, read(2))
	if s := c.Steps[2]; s.Outcome != engine.OutcomeComplete || s.Responses != 2 {
		t.Errorf("the read ended with %s and %d responses: %v", s.Outcome, s.Responses, s.Err)
	}
	e := c.Exchanges[0]
	equal(t, "reset", e.Reset, "RST_STREAM NO_ERROR")
	if e.Response == nil || !e.Response.Complete || e.Response.Status != 413 {
		t.Errorf("got the response %+v", e.Response)
	}
}

// A response without a head is one, and nobody waits for more.
func TestStreamWithoutAHead(t *testing.T) {
	p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
		p.next()
		p.framer.WriteData(1, true, nil)
		p.drain()
	})
	c := streams(t, p.target, engine.Submit{Fields: fieldsOf("GET", "/")}, engine.Read{Responses: 1, Timeout: 10 * time.Second})
	if c.Steps[1].Outcome != engine.OutcomeComplete || c.Exchanges[0].Response == nil || c.Exchanges[0].Response.Status != 0 || len(c.Exchanges[0].Response.Notices) != 1 {
		t.Errorf("got %+v, %+v", c.Steps[1], c.Exchanges[0].Response)
	}
}

func TestStreamGoAway(t *testing.T) {
	p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
		p.next()
		p.next()
		p.framer.WriteGoAway(1, http2.ErrCodeEnhanceYourCalm, []byte("too fast"))
		p.respond(1, "200", "last")
		p.drain()
	})
	get := engine.Submit{Fields: fieldsOf("GET", "/")}
	c := streams(t, p.target, get, get, read(2), get, read(1))
	equal(t, "first", c.Exchanges[0].Response.Body, "last")
	equal(t, "second", c.Exchanges[1].Reset, "GOAWAY ENHANCE_YOUR_CALM")
	equal(t, "after", c.Exchanges[2].Reset, "GOAWAY ENHANCE_YOUR_CALM")
	if c.GoAway == nil || c.GoAway.Last != 1 || string(c.GoAway.Debug) != "too fast" || c.Err == nil {
		t.Errorf("the GOAWAY is told as %+v, with the error %v", c.GoAway, c.Err)
	}
	if c.Steps[2].Responses != 1 || c.Steps[4].Outcome != engine.OutcomeReset {
		t.Errorf("got the steps %+v", c.Steps)
	}
}

// A stream opened by raw frames is refused as another is, whenever the GOAWAY comes.
func TestRawStreamGoAway(t *testing.T) {
	head := engine.Frame{Type: engine.FrameHeaders, Flags: engine.FlagEndHeaders | engine.FlagEndStream, Stream: 3, Fields: fieldsOf("GET", "/")}
	data := head.Append(nil)
	get := engine.Submit{Fields: fieldsOf("GET", "/")}
	for name, raw := range map[string][]engine.Step{
		"frames":       {engine.Frames{Frames: []engine.Frame{head}}},
		"bytes":        {engine.Send{Data: data}},
		"bytes in two": {engine.Send{Data: data[:12]}, engine.Send{Data: data[12:]}},
	} {
		// The GOAWAY comes before the frames, or after them.
		for _, before := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/%v", name, before), func(t *testing.T) {
				p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
					p.next()
					if !before {
						p.next()
					}
					p.framer.WriteGoAway(1, http2.ErrCodeNo, nil)
					p.respond(1, "200", "last")
					p.drain()
				})
				steps, wait := []engine.Step{get}, 2
				if before {
					steps, wait = append(steps, read(1)), 1
				}
				steps = append(append(steps, raw...), engine.Read{Responses: wait, Timeout: 2 * time.Second})
				c := streams(t, p.target, steps...)
				if last := c.Steps[len(steps)-1]; last.Outcome != engine.OutcomeReset || last.Responses != wait-1 || c.Exchanges[1].Reset != "GOAWAY NO_ERROR" || c.Err != nil {
					t.Errorf("the read ended with %s and %d responses, the stream with %q, and the connection with %v", last.Outcome, last.Responses, c.Exchanges[1].Reset, c.Err)
				}
			})
		}
	}
}

// Raw bytes leave cut where the step says, and wait at each cut. What was cut is one
// request, and the rest does not leave once the peer is gone.
func TestRawStreamInPieces(t *testing.T) {
	head := engine.Frame{Type: engine.FrameHeaders, Flags: engine.FlagEndHeaders | engine.FlagEndStream, Stream: 1, Fields: fieldsOf("GET", "/")}
	step := engine.Send{Data: head.Append(nil), Split: []int{4, 12}, Gap: 50 * time.Millisecond}
	var got seen
	p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
		got = p.next()
		p.respond(1, "200", "whole")
		p.drain()
	})
	c := streams(t, p.target, step, read(1))
	p.received(1)
	if !slices.Equal(got.fields, head.Fields) || !got.end {
		t.Errorf("the peer got %v", got)
	}
	equal(t, "answer", c.Exchanges[0].Response.Body, "whole")
	s := c.Steps[0]
	if s.Outcome != engine.OutcomeComplete || len(s.Writes) != 3 {
		t.Fatalf("the send ended with %s, %v and the writes %+v", s.Outcome, s.Err, s.Writes)
	}
	start := s.Writes[0].Offset
	for i, want := range [][2]int{{0, 4}, {4, 12}, {12, len(step.Data)}} {
		w := s.Writes[i]
		if w.Offset-start != want[0] || w.Len != want[1]-want[0] {
			t.Errorf("the write %d has %d bytes at %d", i, w.Len, w.Offset-start)
		}
		if i > 0 && w.Start.Sub(s.Writes[i-1].End) < step.Gap {
			t.Errorf("the write %d came %v after the last one", i, w.Start.Sub(s.Writes[i-1].End))
		}
	}
	sameBytes(t, c.Sent[start:start+len(step.Data)], step.Data)

	// A peer that leaves in the gap: the first piece left, and nothing after it.
	p = newStreamPeer(t, engine.SchemeHTTP, func(p *streamPeer) {
		for {
			frame, err := p.framer.ReadFrame()
			if settings, ok := frame.(*http2.SettingsFrame); err != nil || ok && settings.IsAck() {
				break // the first piece follows
			}
		}
		equal(p.t, "first piece", p.expect(4), string(step.Data[:4]))
	})
	step.Gap = 500 * time.Millisecond
	c = streams(t, p.target, step, step)
	if s := c.Steps[0]; s.Outcome != engine.OutcomeClosed || s.Err == nil || len(s.Writes) != 1 {
		t.Errorf("the send cut ended with %s, %v and %d writes", s.Outcome, s.Err, len(s.Writes))
	}
	if s := c.Steps[1]; s.Outcome != engine.OutcomeSkipped || s.Err == nil || len(s.Writes) != 0 {
		t.Errorf("the next one ended with %s, %v and %d writes", s.Outcome, s.Err, len(s.Writes))
	}
}

// What comes on a stream that no step opened does not end a read, as long as one that
// a step opened waits for its answer.
func TestStreamOfNobody(t *testing.T) {
	p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
		p.next()
		p.next()
		p.framer.WriteRSTStream(7, http2.ErrCodeStreamClosed)
		p.respond(9, "200", "nobody asked")
		time.Sleep(100 * time.Millisecond) // a read that ends too early closes the connection
		p.respond(1, "200", "asked")
		p.drain()
	})
	stray := engine.Frame{Type: engine.FrameData, Stream: 7, Payload: []byte("a")}
	c := streams(t, p.target, engine.Submit{Fields: fieldsOf("GET", "/")}, engine.Frames{Frames: []engine.Frame{stray}}, read(1), read(2))
	if s := c.Steps[2]; s.Outcome != engine.OutcomeComplete || s.Responses != 1 {
		t.Errorf("the read ended with %s and %d responses: %v", s.Outcome, s.Responses, s.Err)
	}
	if r := c.Exchanges[0].Response; r == nil || string(r.Body.Bytes) != "asked" {
		t.Errorf("got the answer %+v", r)
	}
	// With nothing left to wait for, they are what a read gets.
	if s := c.Steps[3]; s.Outcome != engine.OutcomeReset || s.Responses != 1 {
		t.Errorf("the last read ended with %s and %d responses: %v", s.Outcome, s.Responses, s.Err)
	}
}

// A body past the window waits, unless the sequence says to ignore it.
func TestStreamWindow(t *testing.T) {
	body := bytes.Repeat([]byte("b"), 100_000)
	small := http2.Setting{ID: http2.SettingInitialWindowSize, Val: 1000}
	submit := engine.Submit{Fields: fieldsOf("POST", "/"), Body: body}
	collect := func(p *streamPeer, until int) (frames, total int) {
		for total < until {
			s := p.next()
			if s.kind == 0 && s.stream == 0 {
				break
			}
			if s.kind == http2.FrameData {
				frames, total = frames+1, total+len(s.data)
			}
		}
		return frames, total
	}
	for name, test := range map[string]struct {
		window uint32 // of a stream
		first  int
		open   func(*streamPeer)
	}{
		"waits": {1000, 1000, func(p *streamPeer) { p.framer.WriteWindowUpdate(1, 1<<20) }},
		"waits for new settings": {1000, 1000, func(p *streamPeer) {
			p.framer.WriteSettings(http2.Setting{ID: http2.SettingInitialWindowSize, Val: 1 << 20})
		}},
		"waits for the connection": {1 << 20, 65535, func(p *streamPeer) { p.framer.WriteWindowUpdate(0, 1<<20) }},
	} {
		t.Run(name, func(t *testing.T) {
			p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
				if test.window < 65535 { // that of the stream alone is in the way
					p.framer.WriteWindowUpdate(0, 1<<20)
				}
				if _, total := collect(p, test.first); total != test.first {
					t.Errorf("got %d bytes for a window of %d", total, test.first)
				}
				test.open(p)
				rest := len(body) - test.first
				if _, total := collect(p, rest); total != rest {
					t.Errorf("got %d bytes after the window opened", total)
				}
				p.respond(1, "200", "")
				p.drain()
			}, http2.Setting{ID: http2.SettingInitialWindowSize, Val: test.window})
			c := streams(t, p.target, submit, read(1))
			if c.Steps[0].Unsent != 0 || !bytes.Equal(c.Exchanges[0].Request.Body.Bytes, body) {
				t.Errorf("%d bytes are told unsent", c.Steps[0].Unsent)
			}
		})
	}
	t.Run("ignored", func(t *testing.T) {
		p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
			if _, total := collect(p, len(body)); total != len(body) {
				t.Errorf("got %d bytes", total)
			}
			p.framer.WriteRSTStream(1, http2.ErrCodeFlowControl)
			p.drain()
		}, small)
		all := submit
		all.IgnoreWindow = true
		equal(t, "end", streams(t, p.target, all, read(1)).Exchanges[0].Reset, "RST_STREAM FLOW_CONTROL_ERROR")
	})
	// The peer lets no more come: the step says why, and how much is left.
	for name, test := range map[string]struct {
		then func(*streamPeer)
		want engine.Outcome
	}{
		"answered": {func(p *streamPeer) { p.respond(1, "413", ""); p.drain() }, engine.OutcomeClosed},
		"reset":    {func(p *streamPeer) { p.framer.WriteRSTStream(1, http2.ErrCodeCancel); p.drain() }, engine.OutcomeReset},
		"closed":   {func(*streamPeer) {}, engine.OutcomeClosed},
		"silent":   {func(p *streamPeer) { p.drain() }, engine.OutcomeTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
				collect(p, 1000)
				test.then(p)
			}, small)
			sequence := engine.Sequence{Target: p.target, Connections: []engine.Connection{{Protocol: engine.ProtocolHTTP2, Steps: []engine.Step{submit}}}}
			if test.want == engine.OutcomeTimeout {
				sequence.Timeout = 300 * time.Millisecond
			}
			c := run(t, sequence).Connections[0]
			if s := c.Steps[0]; s.Unsent != 99_000 || s.Outcome != test.want || s.Err == nil {
				t.Errorf("%d bytes are told unsent, %s: %v", s.Unsent, s.Outcome, s.Err)
			}
			if e := c.Exchanges[0]; e.Request.Complete || len(e.Request.Body.Bytes) != 1000 {
				t.Errorf("the request has %d bytes, complete %v", len(e.Request.Body.Bytes), e.Request.Complete)
			}
		})
	}
}

// A counter counts what leaves a connection, one write after the other.
type counter struct {
	net.Conn
	mu     sync.Mutex
	writes [][]byte
}

func (c *counter) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.writes = append(c.writes, bytes.Clone(p))
	c.mu.Unlock()
	return c.Conn.Write(p)
}

// The endings of thirty requests are the last write to the socket, and it has one
// TLS record.
func TestSinglePacket(t *testing.T) {
	for name, test := range map[string]struct {
		request engine.Submit
		scheme  string
	}{
		"without a body": {engine.Submit{Fields: fieldsOf("GET", "/"), Hold: true}, engine.SchemeHTTPS},
		"with a body":    {engine.Submit{Fields: fieldsOf("POST", "/"), Body: []byte("code=A"), Hold: true}, engine.SchemeHTTPS},
		"without TLS":    {engine.Submit{Fields: fieldsOf("POST", "/"), Body: []byte("x"), Hold: true}, engine.SchemeHTTP},
	} {
		t.Run(name, func(t *testing.T) {
			const requests = 30
			early := make(chan int, 1)
			p := newStreamPeer(t, test.scheme, func(p *streamPeer) {
				ended, answered := 0, 0
				for ended == 0 {
					s, ok := p.any()
					if !ok {
						return
					}
					if s.kind == http2.FramePing {
						answered++
					}
					if s.end {
						ended++
						early <- answered
						p.respond(s.stream, "200", "")
					}
				}
				p.serve()
			}, http2.Setting{ID: http2.SettingMaxConcurrentStreams, Val: requests})
			var out *counter
			counting := func(ctx context.Context, network, address string) (net.Conn, error) {
				conn, err := dial(ctx, network, address)
				out = &counter{Conn: conn}
				return out, err
			}
			var steps []engine.Step
			for range requests {
				steps = append(steps, test.request)
			}
			steps = append(steps, engine.Release{}, engine.Read{Responses: requests, Timeout: 10 * time.Second})
			result, err := engine.Run(context.Background(), counting, engine.Sequence{
				Target: p.target, Connections: []engine.Connection{{Protocol: engine.ProtocolHTTP2, Steps: steps}},
			})
			if err != nil {
				t.Fatal(err)
			}
			c := result.Connections[0]
			release := c.Steps[requests]
			if release.Released != requests || release.Packets != 1 || len(release.Writes) != 1 || release.Err != nil {
				t.Fatalf("the release is told as %+v", release)
			}
			if <-early == 0 {
				t.Error("an end came before the ping")
			}
			if waited := release.Writes[0].Start.Sub(release.Start); waited < engine.DefaultSettle {
				t.Errorf("the ends left after %v", waited)
			}
			size := release.Writes[0].Len
			if want := requests * (9 + min(len(test.request.Body), 1)); size != want {
				t.Errorf("the ends have %d bytes, want %d: the last byte of each body is held", size, want)
			}
			found := 0
			for _, w := range out.writes {
				if test.scheme == engine.SchemeHTTPS {
					// One record of application data, and nothing after it.
					if w[0] == 23 && len(w) == 5+(int(w[3])<<8|int(w[4])) && len(w) >= size && len(w) <= size+29 {
						found++
					}
				} else if len(w) == size && bytes.Equal(w, c.Sent[release.Writes[0].Offset:][:size]) {
					found++
				}
			}
			if found != 1 {
				t.Errorf("%d writes to the socket are the endings of %d bytes in one record", found, size)
			}
			if got := c.Steps[requests+1]; got.Responses != requests || len(c.Exchanges) != requests {
				t.Errorf("got %d responses in %d exchanges: %v", got.Responses, len(c.Exchanges), got.Err)
			}
			for _, e := range c.Exchanges {
				if !e.Request.Complete || e.Request.Body.String() != string(test.request.Body) || e.Assumed {
					t.Fatalf("a request is read as %q", e.Request.Listing())
				}
			}
		})
	}
}

// The number of segments counts what TLS adds, and each end leaves once.
func TestReleaseSize(t *testing.T) {
	p := newStreamPeer(t, engine.SchemeHTTPS, (*streamPeer).serve)
	held := engine.Submit{Fields: fieldsOf("GET", "/"), Hold: true}
	var steps []engine.Step
	for range 141 { // 9 bytes each, and 29 for TLS
		steps = append(steps, held)
	}
	steps = append(append(steps, engine.Release{Settle: -1}), append(steps, held, engine.Release{Settle: -1}, read(283))...)
	c := streams(t, p.target, steps...)
	for i, want := range map[int][3]int{141: {141, 141 * 9, 1}, 284: {142, 142 * 9, 2}} {
		r := c.Steps[i]
		if len(r.Writes) != 1 || [3]int{r.Released, r.Writes[0].Len, r.Packets} != want {
			t.Errorf("the release is told as %+v, want %v", r, want)
		}
	}
}

func TestStreamLimit(t *testing.T) {
	limit := http2.Setting{ID: http2.SettingMaxConcurrentStreams, Val: 2}
	p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
		if s := p.next(); s.kind != 0 || s.stream != 0 {
			t.Errorf("the peer got %v", s)
		}
	}, limit)
	defer p.received(1) // it closes
	held := engine.Submit{Fields: fieldsOf("GET", "/"), Hold: true}
	_, err := engine.Run(context.Background(), dial, engine.Sequence{
		Target: p.target, Connections: []engine.Connection{{ID: "race", Protocol: engine.ProtocolHTTP2, Steps: []engine.Step{held, held, held, engine.Release{}, held, engine.Release{}}}},
	})
	var limited *engine.StreamLimitError
	if !errors.As(err, &limited) || limited.Limit != 2 || limited.Held != 3 || limited.Connection != "race" {
		t.Errorf("got the error %v", err)
	}
}

func TestFrames(t *testing.T) {
	size := uint32(3)
	var got []seen
	p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
		got = append(got, p.next(), p.next(), p.next())
		p.respond(5, "400", "")
		p.drain()
	})
	c := streams(t, p.target,
		engine.Frames{Frames: []engine.Frame{
			{Type: engine.FrameHeaders, Stream: 5, Fields: fieldsOf("GET", "/a")},
			{Type: engine.FrameContinuation, Stream: 5, Fields: []engine.Field{{"split", "1"}}, Flags: engine.FlagEndHeaders},
			{Type: 0x42, Flags: 0xff, Stream: 9, Payload: []byte("unknown")},
			{Type: engine.FrameData, Flags: engine.FlagEndStream, Stream: 5, Payload: []byte("abc"), Length: &size},
		}},
		engine.Submit{Fields: fieldsOf("GET", "/b")},
		read(1),
	)
	equal(t, "headers", got[0].fields[len(got[0].fields)-1].Name, "split")
	equal(t, "data", got[2].String(), `DATA 5 "abc" end`)
	if len(c.Exchanges) != 2 || c.Exchanges[0].Stream != 5 || c.Exchanges[1].Stream != 7 || c.Exchanges[0].Response.Status != 400 {
		t.Fatalf("got %d exchanges", len(c.Exchanges))
	}
	equal(t, "path", c.Exchanges[0].Request.Target, "/a")
	equal(t, "body", c.Exchanges[0].Request.Body, "abc")
	if len(c.Steps[0].Writes) != 1 {
		t.Errorf("the frames left in %d writes", len(c.Steps[0].Writes))
	}
}

// Frames without a sense are sent all the same, and the peer has the last word.
func TestFrameLength(t *testing.T) {
	wrong := uint32(200)
	p := newStreamPeer(t, engine.SchemeHTTP, func(p *streamPeer) {
		p.next()
		p.drain()
	})
	frame := engine.Frame{Type: engine.FrameHeaders, Stream: 1, Payload: []byte("short"), Length: &wrong}
	c := streams(t, p.target, engine.Frames{Frames: []engine.Frame{frame}}, engine.Sleep{Duration: 20 * time.Millisecond})
	if want := frame.Append(nil); !strings.Contains(p.received(1)[0], string(want)) || !bytes.HasPrefix(c.Unparsed, want) {
		t.Errorf("the frame is not as given: %q is left", c.Unparsed)
	}
}

func TestStreamPeerFaults(t *testing.T) {
	get := engine.Submit{Fields: fieldsOf("GET", "/")}
	t.Run("broken", func(t *testing.T) {
		p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
			p.next()
			p.say("HTTP/1.1 400 Bad Request\r\n\r\n")
			p.drain()
		})
		c := streams(t, p.target, get, engine.Read{Responses: 1, Timeout: 10 * time.Second})
		var broken *engine.LinkError
		if !errors.As(c.Err, &broken) || broken.Code != "FRAME_SIZE_ERROR" || c.Outcome != engine.OutcomeFailed || c.Steps[1].Outcome != engine.OutcomeFailed {
			t.Errorf("ended with %s: %v", c.Outcome, c.Err)
		}
	})
	t.Run("closed", func(t *testing.T) {
		p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) { p.next() })
		equal(t, "end", streams(t, p.target, get, read(1)).Steps[1].Outcome, engine.OutcomeClosed)
	})
	t.Run("silent", func(t *testing.T) {
		p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) { p.drain() })
		equal(t, "end", streams(t, p.target, get, engine.Read{Responses: 1, Timeout: 50 * time.Millisecond}).Steps[1].Outcome, engine.OutcomeTimeout)
	})
}

func TestStreamProtocol(t *testing.T) {
	sequence := func(target engine.Target, steps ...engine.Step) engine.Sequence {
		return engine.Sequence{Target: target, Timeout: 5 * time.Second, Connections: []engine.Connection{{Protocol: engine.ProtocolHTTP2, Steps: steps}}}
	}
	get := engine.Submit{Fields: fieldsOf("GET", "/")}
	var failed *engine.DialError
	// A server of HTTP/1.1 only.
	old := startPeer(t, engine.SchemeHTTP, func(c *peerConn) {
		c.expect(len(engine.Preface))
		c.say("HTTP/1.1 400 Bad Request\r\n\r\n")
	})
	if _, err := engine.Run(context.Background(), dial, sequence(old.target, get)); !errors.As(err, &failed) || !strings.Contains(err.Error(), "HTTP/2 did not start") {
		t.Errorf("got the error %v", err)
	}
	// One that takes the connection without a word on the protocol.
	mute := startPeer(t, engine.SchemeHTTPS, func(c *peerConn) {
		c.Conn = tls.Server(c.tcp, &tls.Config{Certificates: []tls.Certificate{certificate(t)}})
		c.drain()
	})
	if _, err := engine.Run(context.Background(), dial, sequence(mute.target, get)); !errors.As(err, &failed) || !failed.Handshake {
		t.Errorf("got the error %v", err)
	}
	equal(t, "sent to it", mute.received(1)[0], "")
	for name, s := range map[string]engine.Sequence{
		"HTTP/1.1":     {Target: old.target, Connections: []engine.Connection{{Steps: []engine.Step{get}}}},
		"nothing held": sequence(old.target, get, engine.Release{}),
		"held no more": sequence(old.target, engine.Submit{Fields: get.Fields, Hold: true}, engine.Release{}, engine.Release{}),
		"no frame":     sequence(old.target, engine.Frames{}),
		"unknown":      {Target: old.target, Connections: []engine.Connection{{Protocol: "h3", Steps: []engine.Step{get}}}},
	} {
		var refused *engine.SequenceError
		if _, err := engine.Run(context.Background(), dial, s); !errors.As(err, &refused) {
			t.Errorf("%s: got the error %v", name, err)
		}
	}
}

// The result tells a race that did not take place: a stream answered or reset before
// its end, or a peer that does not say whether it has the requests.
func TestReleaseTellsNoRace(t *testing.T) {
	for _, body := range []string{"", "code=A"} {
		held := engine.Submit{Fields: fieldsOf("POST", "/"), Body: []byte(body), Hold: true}
		start := func(p *streamPeer) {
			for heads := 0; heads < 2; {
				if p.next().kind == http2.FrameHeaders {
					heads++
				}
			}
		}
		for name, test := range map[string]struct {
			script                           func(*streamPeer)
			want                             engine.Outcome
			released, early, writes, answers int
			reason                           string
		}{
			"answered": {func(p *streamPeer) { start(p); p.respond(1, "200", ""); p.serve() }, engine.OutcomeComplete, 2, 1, 1, 2, ""},
			"interim only": {func(p *streamPeer) {
				start(p)
				p.head(1, false, status("103")...)
				p.serve()
			}, engine.OutcomeComplete, 2, 0, 1, 2, ""},
			"one reset": {func(p *streamPeer) {
				start(p)
				p.framer.WriteRSTStream(1, http2.ErrCodeRefusedStream)
				p.serve()
			}, engine.OutcomeComplete, 1, 0, 1, 1, "had reset 1"},
			"all reset": {func(p *streamPeer) {
				start(p)
				p.framer.WriteRSTStream(1, http2.ErrCodeRefusedStream)
				p.framer.WriteRSTStream(3, http2.ErrCodeRefusedStream)
				p.serve()
			}, engine.OutcomeReset, 0, 0, 0, 0, "had reset 2"},
		} {
			t.Run(fmt.Sprintf("%s/%q", name, body), func(t *testing.T) {
				p := newStreamPeer(t, engine.SchemeHTTPS, test.script)
				c := streams(t, p.target, held, held, engine.Release{Settle: -1}, read(2))
				r := c.Steps[2]
				if r.Outcome != test.want || r.Released != test.released || r.Early != test.early || len(r.Writes) != test.writes {
					t.Errorf("the release is told as %+v", r)
				}
				if (r.Err == nil) != (test.reason == "") || r.Err != nil && !strings.Contains(r.Err.Error(), test.reason) {
					t.Errorf("got the error %v", r.Err)
				}
				if got := c.Steps[3].Responses; got != test.answers {
					t.Errorf("got %d answers", got)
				}
			})
		}
	}
	t.Run("no answer to the ping", func(t *testing.T) {
		p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) { p.drain() })
		held := engine.Submit{Fields: fieldsOf("GET", "/"), Hold: true}
		if r := streams(t, p.target, held, engine.Release{Settle: -1}).Steps[1]; r.Released != 1 || r.Err == nil {
			t.Errorf("the release is told as %+v", r)
		}
	})
}

// Trailers are the end of a request too, and its whole body goes before.
func TestHoldTrailers(t *testing.T) {
	var got []seen
	p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
		got = append(got, p.next(), p.next(), p.wait(http2.FramePing), p.next())
		p.respond(1, "200", "")
		p.drain()
	})
	streams(t, p.target, engine.Submit{Fields: fieldsOf("POST", "/"), Body: []byte("abc"), Trailers: []engine.Field{{"sum", "1"}}, Hold: true}, engine.Release{Settle: -1}, read(1))
	p.received(1)
	equal(t, "body", got[1].String(), `DATA 1 "abc"`)
	equal(t, "end", got[3].String(), `HEADERS 1 "sum"="1" end`)
}

// A step on a connection that a step closed sends nothing, and says so.
func TestStreamCloseStep(t *testing.T) {
	p := newStreamPeer(t, engine.SchemeHTTPS, (*streamPeer).serve)
	get := engine.Submit{Fields: fieldsOf("GET", "/")}
	ping := engine.Frames{Frames: []engine.Frame{{Type: engine.FramePing, Payload: make([]byte, 8)}}}
	c := streams(t, p.target, get, read(1), engine.Close{}, get, ping, read(1))
	for i, want := range []engine.Outcome{engine.OutcomeComplete, engine.OutcomeComplete, engine.OutcomeComplete, engine.OutcomeSkipped, engine.OutcomeSkipped, engine.OutcomeClosed} {
		if s := c.Steps[i]; s.Outcome != want || i > 2 && (s.Err == nil || len(s.Writes) > 0) {
			t.Errorf("step %d ended with %s, %v and %d writes, want %s", i, s.Outcome, s.Err, len(s.Writes), want)
		}
	}
	if c.Outcome != engine.OutcomeComplete || c.Err != nil || len(c.Exchanges) != 1 {
		t.Errorf("the connection ended with %s, %v and %d exchanges", c.Outcome, c.Err, len(c.Exchanges))
	}
}

// A response larger than the window of its stream comes whole, and what is kept of a
// flood is bounded.
func TestStreamReceive(t *testing.T) {
	large := bytes.Repeat([]byte("0123456789abcdef"), 3<<16) // 3 MB
	p := startPeer(t, engine.SchemeHTTPS, func(c *peerConn) {
		s := engine.NewSession(c, engine.SessionOptions{})
		defer s.Close()
		st, _ := accept(t, s)
		st.WriteHead(status("200"), false)
		st.Write(large)
		st.End(nil)
		s.Accept() // until the connection closes
	})
	get := engine.Submit{Fields: fieldsOf("GET", "/")}
	c := streams(t, p.target, get, engine.Read{Responses: 1, Timeout: 10 * time.Second})
	equal(t, "read", c.Steps[1].Outcome, engine.OutcomeComplete)
	sameBytes(t, c.Exchanges[0].Response.Body.Bytes, large)

	const limit = 100_000
	p = newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
		p.next()
		p.head(1, false, status("200")...)
		for p.framer.WriteData(1, false, make([]byte, 10_000)) == nil {
		}
	})
	c = &run(t, engine.Sequence{Target: p.target, MaxReceived: limit, Connections: []engine.Connection{{Protocol: engine.ProtocolHTTP2, Steps: []engine.Step{get, read(1)}}}}).Connections[0]
	equal(t, "flood", c.Steps[1].Outcome, engine.OutcomeLimit)
	equal(t, "connection", c.Outcome, engine.OutcomeLimit)
	if n := len(c.Exchanges[0].Response.Body.Bytes); n == 0 || n > limit || c.Exchanges[0].Response.Complete {
		t.Errorf("%d bytes are kept", n)
	}
}

// A block that is dropped still feeds the tables of the next ones.
func TestStreamTables(t *testing.T) {
	p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
		p.next()
		p.next()
		p.head(9, true, engine.Field{Name: ":status", Value: "200"}, engine.Field{Name: "x-shared", Value: "value"}) // of nobody
		p.head(1, true, engine.Field{Name: ":status", Value: "200"}, engine.Field{Name: "x-shared", Value: "value"})
		p.head(3, true, engine.Field{Name: ":status", Value: "200"}, engine.Field{Name: "x-shared", Value: "value"})
		p.drain()
	})
	get := engine.Submit{Fields: fieldsOf("GET", "/")}
	c := streams(t, p.target, get, get, read(2)) // that of nobody does not count
	for _, e := range c.Exchanges {
		if e.Response == nil || len(e.Response.Lookup("X-Shared")) != 1 {
			t.Errorf("stream %d has the answer %+v", e.Stream, e.Response)
		}
	}
}

func TestStreamHeadLimit(t *testing.T) {
	p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
		p.next()
		// One long field, then a byte for each time it comes again.
		p.block.Reset()
		p.encoder.WriteField(hpack.HeaderField{Name: ":status", Value: "200"})
		p.encoder.WriteField(hpack.HeaderField{Name: "a", Value: strings.Repeat("v", 3000)})
		for range 10_000 {
			p.encoder.WriteField(hpack.HeaderField{Name: "a", Value: strings.Repeat("v", 3000)})
		}
		p.framer.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, BlockFragment: p.block.Bytes(), EndHeaders: true, EndStream: true})
		p.drain()
	})
	c := streams(t, p.target, engine.Submit{Fields: fieldsOf("GET", "/")}, read(1))
	if c.Outcome != engine.OutcomeLimit || !errors.Is(c.Err, engine.ErrHeadTooLarge) {
		t.Errorf("ended with %s: %v", c.Outcome, c.Err)
	}
}

// Frames that break the rules hide none of those around them.
func TestReadBrokenStreams(t *testing.T) {
	head := engine.Frame{Type: engine.FrameHeaders, Flags: engine.FlagEndHeaders | engine.FlagEndStream, Stream: 3, Fields: []engine.Field{{"a", "b"}}}
	open := engine.Frame{Type: engine.FrameHeaders, Flags: engine.FlagEndStream, Stream: 1, Fields: []engine.Field{{"open", "1"}}}
	bad := engine.Frame{Type: engine.FrameHeaders, Flags: engine.FlagEndHeaders, Stream: 1, Payload: []byte{0xff}}
	alone := engine.Frame{Type: engine.FrameContinuation, Flags: engine.FlagEndHeaders, Stream: 1}
	for name, test := range map[string]struct {
		frames []engine.Frame
		want   string
	}{
		"no end of the headers": {[]engine.Frame{head, open}, "3 [{a b}] true, 1 [{open 1}] false"},
		"bad block":             {[]engine.Frame{bad, head}, "1 [] false, 3 [{a b}] true"},
		"continuation alone":    {[]engine.Frame{alone, head}, "3 [{a b}] true"},
	} {
		var sent []byte
		for _, f := range test.frames {
			sent = f.Append(sent)
		}
		parts, rest := engine.ReadStreams(sent)
		var got []string
		for _, p := range parts {
			got = append(got, fmt.Sprintf("%d %v %v", p.Stream, p.Fields, p.End))
		}
		equal(t, name, strings.Join(got, ", "), test.want)
		equal(t, name+", rest", len(rest), 0)
	}
}

// FuzzReadStreams checks that any bytes can be read, whole or cut, and that what is
// not read is told.
func FuzzReadStreams(f *testing.F) {
	frames := func(all ...engine.Frame) []byte {
		b := []byte(engine.Preface)
		for _, frame := range all {
			b = frame.Append(b)
		}
		return b
	}
	head := engine.Frame{Type: engine.FrameHeaders, Flags: engine.FlagEndHeaders, Stream: 1, Fields: []engine.Field{{":method", "GET"}, {"", "\r\n"}}}
	f.Add(frames(head, engine.Frame{Type: engine.FrameData, Flags: engine.FlagEndStream, Stream: 1, Payload: []byte("body")}))
	f.Add(frames(engine.Frame{Type: engine.FrameHeaders, Stream: 1}, engine.Frame{Type: engine.FrameContinuation, Stream: 1, Flags: engine.FlagEndHeaders}))
	f.Add([]byte("\x00\x00\x00\x00\x08\x00\x00\x00\x00\x00\x00\x04\x03\x00\x00\x00\x00\x01\x00\x00\x00\x08"))
	f.Fuzz(func(t *testing.T, sent []byte) {
		parts, rest := engine.ReadStreams(sent)
		if !bytes.HasSuffix(sent, rest) {
			t.Fatalf("%q is not the end of %q", rest, sent)
		}
		size := 0
		for _, p := range parts {
			size += len(p.Data)
		}
		if size > len(sent) {
			t.Fatalf("%d bytes of body in %d", size, len(sent))
		}
		reading := (&engine.StreamTranscript{Sent: parts, Received: parts}).Read()
		for _, e := range reading.Exchanges {
			if e.Request != nil {
				if _, _, _, err := engine.ReadListing(e.Request.Listing()); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
}

// A frame too short for its flags is a fault of the peer, and not its end. A frame that
// the end of the connection cuts is one.
func TestShortFrame(t *testing.T) {
	for name, frame := range map[string]string{
		"headers with a priority": "\x00\x00\x01\x01\x24\x00\x00\x00\x01\x88",
		"padded data":             "\x00\x00\x00\x00\x08\x00\x00\x00\x01",
		"cut":                     "\x00\x00\x09\x01\x24\x00\x00\x00\x01\x88",
	} {
		t.Run(name, func(t *testing.T) {
			p := newStreamPeer(t, engine.SchemeHTTPS, func(p *streamPeer) {
				p.next()
				p.say(frame)
				if name != "cut" {
					p.drain() // the peer closes nothing
				}
			})
			c := streams(t, p.target, engine.Submit{Fields: fieldsOf("GET", "/")}, engine.Read{Responses: 1, Timeout: 5 * time.Second})
			var broken *engine.LinkError
			if name == "cut" {
				if c.Outcome != engine.OutcomeClosed {
					t.Errorf("the connection ended with %s: %v", c.Outcome, c.Err)
				}
			} else if c.Outcome != engine.OutcomeFailed || !errors.As(c.Err, &broken) || broken.Code != "FRAME_SIZE_ERROR" {
				t.Errorf("the connection ended with %s: %v", c.Outcome, c.Err)
			}
		})
	}
}
