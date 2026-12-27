package store

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// serveStreams answers each request in HTTP/2, without TLS.
func serveStreams(t *testing.T, answer func(*engine.Stream, engine.StreamHead)) engine.Target {
	t.Helper()
	listener := must[net.Listener](t)(net.Listen("tcp", "127.0.0.1:0"))
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				s := engine.NewSession(conn, engine.SessionOptions{})
				defer s.Close()
				for {
					st, err := s.Accept()
					if err != nil {
						return
					}
					go func() {
						if head, err := st.ReadHead(); err == nil {
							answer(st, head)
						}
					}()
				}
			}()
		}
	}()
	return engine.Target{Scheme: "http", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port}
}

func playStreams(t *testing.T, s *Store, target engine.Target, steps ...engine.Step) *Sequence {
	t.Helper()
	p := plan(target, steps...)
	p.Connections[0].Protocol = engine.ProtocolHTTP2
	r := begin(t, s, p)
	result, err := engine.Run(context.Background(), new(net.Dialer).DialContext, engine.Sequence{Target: target, Connections: p.Connections, Observer: r})
	if err := r.Finish(result, err); err != nil {
		t.Fatal(err)
	}
	return must[*Sequence](t)(s.Sequence(context.Background(), r.ID()))
}

func fields(pairs ...string) (all []engine.Field) {
	for i := 0; i < len(pairs); i += 2 {
		all = append(all, engine.Field{Name: pairs[i], Value: pairs[i+1]})
	}
	return all
}

var (
	asked    = fields(":method", "POST", ":scheme", "https", ":authority", "lab.test", ":path", "/a?b=1", "x", "a\r\nb: c")
	received = fields(":status", "200", "content-type", "Text/HTML; charset=utf-8")
)

func TestRecordStreams(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	target := serveStreams(t, func(st *engine.Stream, head engine.StreamHead) {
		body, _ := io.ReadAll(st)
		if st.ID() == 5 {
			st.Reset(7)
			return
		}
		st.WriteHead(fields(":status", "103", "link", "a"), false)
		st.WriteHead(received, false)
		fmt.Fprintf(st, "%d bytes", len(body))
		st.End(fields("grpc-status", "0"))
	})
	submit := engine.Submit{Fields: asked, Body: []byte("body"), Trailers: fields("sum", "1")}
	held := engine.Submit{Fields: asked, Body: []byte("held"), Hold: true}
	frames := engine.Frames{Frames: []engine.Frame{{Type: engine.FrameHeaders, Stream: 7, Flags: engine.FlagEndHeaders | engine.FlagEndStream, Fields: asked}}}
	q := playStreams(t, s, target, submit, held, held, frames, engine.Release{Settle: -1}, engine.Read{Responses: 4, Timeout: 5 * time.Second})
	if q.Outcome != "complete" || len(q.Exchanges) != 4 || q.Connections[0].Protocol != "h2" {
		t.Fatalf("got %+v", q)
	}
	listing := string(engine.List(asked, submit.Trailers, submit.Body))
	for i, want := range []string{listing, string(engine.List(asked, nil, held.Body)), string(engine.List(asked, nil, held.Body)), string(engine.List(asked, nil, nil))} {
		e := q.Exchanges[i]
		if !e.Streams() || e.Stream != uint32(2*i+1) || e.Method != "POST" || e.Path != "/a?b=1" || e.Assumed {
			t.Errorf("got the exchange %+v", e)
		}
		if req := must[*Request](t)(s.Request(ctx, e.ID)); string(req.Bytes) != want || !req.Complete || req.Size != int64(len(want)) {
			t.Errorf("stream %d is kept as %q", e.Stream, req.Bytes)
		}
		if i == 2 {
			if e.Reset != "RST_STREAM REFUSED_STREAM" || e.Outcome != "reset" {
				t.Errorf("the reset is told as %q, %s", e.Reset, e.Outcome)
			}
			continue
		}
		all := must[[]Response](t)(s.Responses(ctx, e.ID))
		if len(all) != 2 || !all[0].Interim || !strings.HasPrefix(string(all[1].Raw()), "HTTP/2\n:status: 200\ncontent-type: Text/HTML; charset=utf-8\nHTTP/2 trailers\ngrpc-status: 0\n\n") {
			t.Fatalf("stream %d was answered with %+v", e.Stream, all)
		}
		if e.Status != 200 || e.Type != "text/html" || e.ResponseSize != 7 || e.Outcome != "complete" {
			t.Errorf("got the exchange %+v", e)
		}
	}
	steps := q.Connections[0].Steps
	if steps[0].Kind != "request" || steps[0].Stream != 1 || steps[0].Written != int64(len(listing)) || !steps[1].Detail.Hold {
		t.Errorf("got the steps %+v", steps)
	}
	if steps[4].Found.Released != 2 || steps[4].Found.Packets != 1 || steps[4].Found.Bytes != 20 || fmt.Sprint(steps[3].Detail.Frames) != "[HEADERS on stream 7]" {
		t.Errorf("got the release %+v and the frames %v", steps[4].Found, steps[3].Detail.Frames)
	}
	if n := must[int](t)(s.Rebuild(ctx)); n != 0 {
		t.Errorf("%d exchanges changed for nothing", n)
	}
	if n := len(must[[]Exchange](t)(s.Search(ctx, Filter{Protocol: "h2"}, 10))); n != 4 {
		t.Errorf("%d exchanges are found", n)
	}
	var sent []string
	s.Sent(ctx, 0, func(data []byte, listing bool) { sent = append(sent, fmt.Sprint(listing, string(data[:6]))) })
	if fmt.Sprint(sent) != "[trueHTTP/2 trueHTTP/2 trueHTTP/2 trueHTTP/2]" {
		t.Errorf("the sends are given as %v", sent)
	}
	if n := count(t, s, "SELECT count(*) FROM journal"); n != 0 {
		t.Errorf("%d events are left", n)
	}
}

func TestUnsentStreams(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	p := plan(engine.Target{Scheme: "https", Host: "lab.test", Port: 443}, engine.Submit{Fields: asked, Body: []byte("body"), Trailers: fields("sum", "1")})
	p.Connections[0].Protocol = engine.ProtocolHTTP2
	id := must[int64](t)(s.Refuse(p, "no"))
	e := must[*Sequence](t)(s.Sequence(ctx, id)).Exchanges[0]
	if e.Unsent != "no" || !e.Streams() || e.Path != "/a?b=1" {
		t.Errorf("got %+v", e)
	}
	if req := must[*Request](t)(s.Request(ctx, e.ID)); string(req.Bytes) != string(engine.List(asked, fields("sum", "1"), []byte("body"))) {
		t.Errorf("got the request %q", req.Bytes)
	}
	if sent, _, err := s.BrowserSide(ctx, e.ID); sent != nil || err != nil {
		t.Errorf("the browser is said to have sent %v: %v", sent, err)
	}
	s.Unsent(Opened{Actor: "proxy", Scheme: "https", Host: "lab.test", Port: 443, Protocol: "h2"}, engine.List(asked, nil, nil), "cannot connect")
	written(t, s)
	all := must[[]Exchange](t)(s.Search(ctx, Filter{}, 1))
	if all[0].Unsent != "cannot connect" || !all[0].Streams() || all[0].Method != "POST" {
		t.Errorf("got %+v", all[0])
	}
}

func TestRecoverStreams(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	now := time.Now()
	hold := engine.Submit{Fields: asked, Body: []byte("held"), Hold: true}
	p := plan(engine.Target{Scheme: "http", Host: "lab.test", Port: 80}, hold, hold, engine.Release{}, engine.Read{Responses: 3}, engine.Submit{Fields: asked})
	p.Connections[0].Protocol = engine.ProtocolHTTP2
	r := begin(t, s, p)
	r.Wrote(0, 0, engine.Write{Offset: 50, Len: 90, Start: now, End: now})
	r.Wrote(0, 1, engine.Write{Offset: 140, Len: 90, Start: now, End: now})
	r.Wrote(0, 2, engine.Write{Offset: 230, Len: 20, Start: now.Add(time.Millisecond), End: now.Add(time.Millisecond)})
	at := now.Add(3 * time.Millisecond)
	r.ReceivedPart(0, engine.StreamPart{Stream: 3, Kind: engine.PartHead, Fields: received, Start: at, At: at})
	r.ReceivedPart(0, engine.StreamPart{Stream: 1, Kind: engine.PartHead, Fields: received, Start: at, At: at})
	r.ReceivedPart(0, engine.StreamPart{Stream: 3, Kind: engine.PartData, Data: []byte("par"), Start: at, At: at})
	r.ReceivedPart(0, engine.StreamPart{Stream: 1, Kind: engine.PartData, Data: []byte("whole"), End: true, Start: at, At: at})
	r.ReceivedPart(0, engine.StreamPart{Stream: 3, Kind: engine.PartReset, Reason: "RST_STREAM CANCEL", End: true, Start: at, At: at})
	if err := r.write(); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s = reopen(t, s.Path())
	q := must[*Sequence](t)(s.Sequence(ctx, r.ID()))
	if q.Outcome != OutcomeInterrupted || len(q.Exchanges) != 3 {
		t.Fatalf("got %+v", q)
	}
	for i, want := range []struct{ body, outcome, reset string }{{"whole", "complete", ""}, {"par", "reset", "RST_STREAM CANCEL"}, {"", OutcomeInterrupted, ""}} {
		e := q.Exchanges[i]
		var body string
		for _, r := range must[[]Response](t)(s.Responses(ctx, e.ID)) {
			body += string(r.Body)
		}
		if body != want.body || e.Outcome != want.outcome || e.Reset != want.reset {
			t.Errorf("stream %d: got %q and %+v", e.Stream, body, e)
		}
	}
	if q.Exchanges[0].Wait != 2*time.Millisecond {
		t.Errorf("got a wait of %v", q.Exchanges[0].Wait)
	}
	if n := count(t, s, "SELECT count(*) FROM journal"); n != 0 {
		t.Errorf("%d events are left", n)
	}
}

// After a crash, frames written byte for byte are certain once the journal has them all.
// The size of the others is not known. A request that was held ends with the release
// that follows it, not with another one.
func TestRecoverStreamSteps(t *testing.T) {
	s := openTest(t)
	now := time.Now()
	at := func(ms int) time.Time { return now.Add(time.Duration(ms) * time.Millisecond) }
	hold := engine.Submit{Fields: asked, Body: []byte("held"), Hold: true}
	open := func(stream uint32) engine.Frames {
		return engine.Frames{Frames: []engine.Frame{{Type: engine.FrameHeaders, Stream: stream, Flags: engine.FlagEndHeaders | engine.FlagEndStream, Fields: asked}}}
	}
	whole, half := open(7), open(9)
	data, _ := sentBy(whole)
	p := plan(engine.Target{Scheme: "http", Host: "lab.test", Port: 80},
		hold, engine.Release{}, hold, engine.Release{}, hold, whole, half, engine.Release{})
	p.Connections[0].Protocol = engine.ProtocolHTTP2
	r := begin(t, s, p)
	sent := 0
	wrote := func(step, size, ms int) {
		r.Wrote(0, step, engine.Write{Offset: sent, Len: size, Start: at(ms), End: at(ms + 1)})
		sent += size
	}
	wrote(0, 90, 0)
	wrote(1, 20, 10)
	wrote(2, 90, 20)
	wrote(3, 20, 30)
	wrote(4, 90, 40) // the last release is not in the journal
	wrote(5, 4, 50)
	wrote(5, len(data)-4, 60)
	wrote(6, len(data)-1, 70)
	for _, stream := range []uint32{1, 3, 5} {
		r.ReceivedPart(0, engine.StreamPart{Stream: stream, Kind: engine.PartHead, Fields: received, End: true, Start: at(100), At: at(100)})
	}
	if err := r.write(); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s = reopen(t, s.Path())
	q := must[*Sequence](t)(s.Sequence(context.Background(), r.ID()))
	if len(q.Exchanges) != 5 {
		t.Fatalf("got %+v", q)
	}
	for i, want := range []time.Duration{89, 69, 59} {
		if e := q.Exchanges[i]; e.Wait != want*time.Millisecond {
			t.Errorf("stream %d was answered after %v, not %d ms", e.Stream, e.Wait, want)
		}
	}
	for i, step := range q.Connections[0].Steps {
		if i == 5 {
			if step.Outcome != "complete" || step.Written != int64(len(data)) || step.Writes != 2 || step.End.Sub(step.Start) != 11*time.Millisecond {
				t.Errorf("the frames that left are not certain: %+v", step)
			}
		} else if step.Outcome != OutcomeInterrupted || !step.Start.IsZero() || step.Size > 0 && step.Written != -1 {
			t.Errorf("the step %d is taken for certain: %+v", i, step)
		}
	}
}

var openedStreams = Opened{Actor: "proxy", Scheme: "https", Host: "lab.test", Port: 443, Protocol: "h2"}

// Whatever was reported is in the file at once, for several streams together.
func TestLiveStreams(t *testing.T) {
	head := engine.StreamHead{Fields: received, Start: time.Now()}
	play := func(l *Live) (a, b, c *LiveStream) {
		a = l.Stream(1, asked, []byte("HTTP/2\n:method: GET\n\n"), []string{"a rule"})
		b = l.Stream(3, asked, nil, nil)
		a.Sending([]byte("one "), nil)
		b.Response(engine.StreamHead{Fields: fields(":status", "103")}, nil, nil)
		b.Response(head, nil, nil)
		a.Sending([]byte("two"), nil)
		b.Receiving([]byte("event 1\n"), nil, false)
		c = l.Stream(5, asked, nil, nil)
		b.Receiving([]byte("event 2\n"), nil, false)
		c.Sent(true)
		c.Response(head, nil, nil)
		c.Receiving([]byte("all"), fields("grpc-status", "0"), true)
		c.Close("closed", "")
		return a, b, c
	}
	listing := `"HTTP/2\n:method: POST\n:scheme: https\n:authority: lab.test\n:path: /a?b=1\nx: a\\r\\nb: c\n`
	open := []string{
		"e1 POST /a?b=1 0  request 85 response 0 assumed false outcome \n  sent " + listing + `\none two" of 92, complete false`,
		"e2 POST /a?b=1 200 text/html", `event 1\nevent 2\n" of 16, interim false complete false`, "HTTP/2\\n:status: 103",
		"e3 POST /a?b=1 200 text/html request 85 response 3 assumed false outcome complete", `HTTP/2 trailers\ngrpc-status: 0\n\n" "all" of 3, interim false complete true`,
	}
	check := func(t *testing.T, got string, want []string) {
		t.Helper()
		for _, part := range want {
			if !strings.Contains(got, part) {
				t.Errorf("%q is not in\n%s", part, got)
			}
		}
	}
	t.Run("killed", func(t *testing.T) {
		s := openTest(t)
		play(s.Live(openedStreams))
		check(t, history(t, s), open)
		sent, _, err := s.BrowserSide(context.Background(), 1)
		if err != nil || sent == nil || !strings.Contains(string(sent.Bytes), "GET") {
			t.Errorf("what the browser sent is %v: %v", sent, err)
		}
		s.Close()
		s = reopen(t, s.Path())
		check(t, history(t, s), []string{
			"e1 POST /a?b=1 0  request 92 response 0 assumed false outcome interrupted\n  sent " + listing + `\none two" of 92, complete false`,
			"outcome interrupted", `event 1\nevent 2\n" of 16, interim false complete false`, open[4],
		})
		if s.Recovered() != (Recovered{Browser: 1}) || count(t, s, "SELECT count(*) FROM journal") != 0 {
			t.Errorf("recovered %+v", s.Recovered())
		}
	})
	t.Run("ended", func(t *testing.T) {
		s := openTest(t)
		l := s.Live(openedStreams)
		a, b, _ := play(l)
		a.Sending(nil, fields("sum", "1"))
		a.Sent(true)
		a.Close("reset", "RST_STREAM CANCEL")
		b.Close(OutcomeClientClosed, "")
		late := l.Stream(7, asked, nil, nil)
		late.Response(head, nil, nil)
		late.Receiving(nil, nil, true)
		late.Close("closed", "RST_STREAM NO_ERROR") // the target needs no more of the request
		l.Close("closed", "")
		written(t, s)
		check(t, history(t, s), []string{
			"outcome reset\n  sent " + listing + `HTTP/2 trailers\nsum: 1\n\none two" of 115, complete true`, "response 16 assumed false outcome client-closed", open[4],
		})
		if e := must[Exchange](t)(s.Exchange(context.Background(), 1)); e.Reset != "RST_STREAM CANCEL" || e.Stream != 1 {
			t.Errorf("got %+v", e)
		}
		if e := must[Exchange](t)(s.Exchange(context.Background(), 4)); e.Reset != "RST_STREAM NO_ERROR" || e.Outcome != "complete" {
			t.Errorf("got %+v", e)
		}
		if req := must[*Request](t)(s.Request(context.Background(), 4)); req.Complete || len(req.Bytes) != 85 {
			t.Errorf("got the request %+v", req)
		}
		if n := count(t, s, "SELECT count(*) FROM journal") + count(t, s, "SELECT count(*) FROM connection WHERE ended_at IS NULL OR protocol <> 'h2'"); n != 0 {
			t.Errorf("%d rows are left", n)
		}
	})
}

// As TestLiveFullDisk: with a full disk, the streams go on. What fits in memory is
// written later, the rest is counted, and the same connection is recorded again.
func TestLiveStreamsFullDisk(t *testing.T) {
	s := openTest(t)
	l := s.Live(openedStreams)
	written(t, s)
	size := count(t, s, "SELECT page_count FROM pragma_page_count") * 4096
	if err := s.LimitSize(int64(size)); err != nil {
		t.Fatal(err)
	}
	s.browser.mu.Lock()
	s.browser.limit = 1 << 20
	s.browser.mu.Unlock()
	const exchanges = 30
	answer := func(id uint32, size int) {
		st := l.Stream(id, asked, nil, nil)
		st.Sent(true)
		st.Response(engine.StreamHead{Fields: received}, nil, nil)
		st.Receiving(bytes.Repeat([]byte("p"), size), nil, true)
		st.Close("closed", "")
	}
	for i := range exchanges {
		answer(uint32(2*i+1), 100_000+i)
	}
	missed := s.Browser().Missed.Exchanges
	if missed == 0 || missed >= exchanges {
		t.Fatalf("%d exchanges are not recorded", missed)
	}
	if err := s.LimitSize(0); err != nil {
		t.Fatal(err)
	}
	written(t, s)
	if gaps := must[[]Gap](t)(s.Gaps(t.Context(), time.Time{}, time.Now(), 10)); len(gaps) != 1 || gaps[0].Exchanges != missed {
		t.Errorf("got %+v, want %d exchanges", gaps, missed)
	}
	answer(101, 7)
	l.Close("closed", "")
	written(t, s)
	all := must[[]Exchange](t)(s.Search(t.Context(), Filter{}, 100))
	if len(all) != exchanges-missed+1 || all[0].Stream != 101 || all[0].Outcome != "complete" || all[0].ResponseSize != 7 {
		t.Errorf("%d exchanges for %d missed, the last one is %+v", len(all), missed, all[0])
	}
	if n := count(t, s, "SELECT count(*) FROM connection WHERE ended_at IS NULL") + count(t, s, "SELECT count(*) FROM journal") + count(t, s, "SELECT count(*) FROM exchange WHERE outcome IS NULL"); n != 0 {
		t.Errorf("%d things are still open", n)
	}
}

// Bodies past what is kept are counted to the last byte.
func TestLiveStreamsLarge(t *testing.T) {
	s := openTest(t)
	l := s.Live(openedStreams)
	st := l.Stream(1, asked, nil, nil)
	st.Response(engine.StreamHead{Fields: received}, nil, nil)
	piece := bytes.Repeat([]byte("p"), 1<<20)
	for range 17 {
		st.Sending(piece, nil)
		st.Receiving(piece, nil, false)
	}
	st.Sent(true)
	st.Receiving(nil, nil, true)
	st.Close("", "")
	l.Close("closed", "")
	written(t, s)
	e := must[Exchange](t)(s.Exchange(context.Background(), 1))
	if e.RequestSize != 17<<20+85 || e.ResponseSize != 17<<20 || e.Outcome != "complete" {
		t.Errorf("got %+v", e)
	}
	r := must[[]Response](t)(s.Responses(context.Background(), 1))[0]
	if len(r.Body) != MaxBody || r.BodySize != 17<<20 {
		t.Errorf("%d bytes of %d are kept", len(r.Body), r.BodySize)
	}
}

// An export hides what frames and blocks of headers hide, sent or on its way.
func TestExportBlankStreams(t *testing.T) {
	ctx := context.Background()
	const secret = "tok3n-of-the-owner"
	s := openTest(t)
	with := append(fields("cookie", "s="+secret), asked...)
	target := serveStreams(t, func(st *engine.Stream, _ engine.StreamHead) {
		st.WriteHead(append(fields("x-echo", secret), received...), false)
		io.WriteString(st, "page "+secret)
		st.End(fields("last", secret))
	})
	head := engine.Frame{Type: engine.FrameHeaders, Stream: 3, Flags: engine.FlagEndHeaders, Fields: with}
	playStreams(t, s, target, engine.Submit{Fields: with, Body: []byte(secret)}, engine.Frames{Frames: []engine.Frame{
		head,
		{Type: engine.FrameData, Stream: 3, Payload: []byte(secret[:7])},
		{Type: engine.FrameData, Stream: 3, Payload: []byte(secret[7:]), Flags: engine.FlagEndStream},
	}}, engine.Read{Responses: 2, Timeout: 5 * time.Second})
	st := s.Live(openedStreams).Stream(1, with, engine.List(with, nil, nil), nil)
	st.Sending([]byte(secret[:9]), nil)
	st.Response(engine.StreamHead{Fields: with}, engine.List(with, nil, nil), nil)
	st.Sending([]byte(secret[9:]), nil)
	st.Receiving([]byte(secret[:5]), nil, false)
	st.Receiving([]byte(secret[5:]), nil, false)

	blank := Blanker{
		Blank: func(data []byte, _ bool) []byte {
			return bytes.ReplaceAll(data, []byte(secret), bytes.Repeat([]byte("*"), len(secret)))
		},
		Clean: func(p Piece) bool { return !bytes.Contains(p.Body, []byte(secret)) },
	}
	path := filepath.Join(t.TempDir(), "copy.db")
	if err := s.ExportBlank(ctx, path, path+".work", func(*Store) error { return nil }, blank); err != nil {
		t.Fatal(err)
	}
	copied := reopen(t, path)
	for _, column := range []string{"blob.data", "response.head"} {
		table, name, _ := strings.Cut(column, ".")
		for _, part := range []string{secret, secret[:7], secret[7:], secret[9:]} {
			if n := count(t, copied, fmt.Sprintf("SELECT count(*) FROM %s WHERE instr(%s, x'%x') > 0", table, name, part)); n != 0 {
				t.Errorf("%q is in %d rows of %s", part, n, column)
			}
		}
	}
	got := history(t, copied)
	if strings.Contains(got, secret[:7]) || !strings.Contains(got, "cookie: s=******") || strings.Count(got, "x-echo: ***") != 2 {
		t.Errorf("the copy has\n%s", got)
	}
}
