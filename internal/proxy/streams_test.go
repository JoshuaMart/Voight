package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

func (r *record) Stream(id uint32, fields []engine.Field, original []byte, notes []string) StreamRecord {
	r.write()
	r.mu.Lock()
	defer r.mu.Unlock()
	s := &recordedStream{id: id, write: r.write, request: engine.List(fields, nil, nil)}
	if len(notes) > 0 {
		s.add("rules %q from %q", notes, original)
	}
	r.streams = append(r.streams, s)
	return s
}

// stream waits for the end of the record of one.
func (l *lab) stream(connection, n int) *recordedStream {
	l.t.Helper()
	var s *recordedStream
	l.record(connection, func(r *record) bool {
		if len(r.streams) < n {
			return false
		}
		s = r.streams[n-1]
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.outcome != ""
	})
	return s
}

func fields(all ...string) (list []engine.Field) {
	for i := 0; i < len(all); i += 2 {
		list = append(list, engine.Field{Name: all[i], Value: all[i+1]})
	}
	return list
}

func asking(method, path string, others ...string) []engine.Field {
	return append(fields(":method", method, ":scheme", "https", ":authority", "target.test", ":path", path), fields(others...)...)
}

// serveStreams is a target in HTTP/2.
func (l *lab) serveStreams(most uint32, answer func(*engine.Session, *engine.Stream, engine.StreamHead)) {
	l.secure("target.test:443", &tls.Config{NextProtos: []string{"h2", "http/1.1"}}, func(conn net.Conn) {
		if conn.(*tls.Conn).Handshake() != nil {
			return
		}
		serveSession(conn, most, answer)
	})
}

func serveSession(conn net.Conn, most uint32, answer func(*engine.Session, *engine.Stream, engine.StreamHead)) {
	s := engine.NewSession(conn, engine.SessionOptions{MaxStreams: most})
	defer s.Close()
	var all sync.WaitGroup
	defer all.Wait()
	for {
		st, err := s.Accept()
		if err != nil {
			return
		}
		all.Go(func() {
			if head, err := st.ReadHead(); err == nil {
				answer(s, st, head)
			}
		})
	}
}

// session is a browser that speaks HTTP/2 with the target.
func (l *lab) session() *engine.Session {
	l.t.Helper()
	b := l.secured("target.test:443", "target.test", "h2", "http/1.1")
	if got := b.Conn.(*tls.Conn).ConnectionState().NegotiatedProtocol; got != "h2" {
		l.t.Fatalf("the browser got %q", got)
	}
	s := engine.NewSession(b.Conn, engine.SessionOptions{Client: true})
	l.t.Cleanup(func() { s.Close() })
	return s
}

func openStream(t *testing.T, s *engine.Session, end bool, request []engine.Field) *engine.Stream {
	t.Helper()
	st, err := s.Open(nil, request, end)
	if err != nil {
		t.Fatal(err)
	}
	st.SetReadDeadline(time.Now().Add(20 * time.Second))
	return st
}

// answerOf reads a whole response as a text.
func answerOf(st *engine.Stream) string {
	head, err := st.ReadHead()
	if err != nil {
		return err.Error()
	}
	body, err := io.ReadAll(st)
	text := string(engine.List(head.Fields, st.Trailers(), body))
	if err != nil {
		text += "\n" + err.Error()
	}
	return text
}

// Each field, body and trailer passes as it is, in both ways.
func TestStreamsPass(t *testing.T) {
	l := newLab(t)
	odd := asking("POST", "/a//b?c=%zz", "cookie", "a=1", "cookie", "b=2", "x-odd", " two  spaces ", "te", "trailers", "x-empty", "")
	l.serveStreams(0, func(_ *engine.Session, st *engine.Stream, head engine.StreamHead) {
		body, _ := io.ReadAll(st)
		st.WriteHead(fields(":status", "103", "link", "</a>"), false)
		st.WriteHead(fields(":status", "200", "set-cookie", "a=1", "set-cookie", "b=2"), false)
		st.Write(engine.List(head.Fields, st.Trailers(), body))
		st.End(fields("grpc-status", "0"))
	})
	s := l.session()
	st := openStream(t, s, false, odd)
	st.Write([]byte("the body"))
	st.End(fields("x-sum", "1"))
	if head, err := st.ReadHead(); err != nil || fmt.Sprint(head.Fields) != "[{:status 103} {link </a>}]" {
		t.Errorf("got %v, %v", head, err)
	}
	received := string(engine.List(odd, fields("x-sum", "1"), []byte("the body")))
	want := string(engine.List(fields(":status", "200", "set-cookie", "a=1", "set-cookie", "b=2"), fields("grpc-status", "0"), []byte(received)))
	if got := answerOf(st); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	r := l.stream(1, 1)
	if r.id != 1 || r.outcome != "complete" || string(r.request) != string(engine.List(odd, nil, []byte("the body"))) || string(r.received) != received {
		t.Errorf("got %+v", r)
	}
	if got := strings.Join(r.log, "\n"); got != "sent trailers [{x-sum 1}]\nresponse [{:status 103} {link </a>}]\nresponse [{:status 200} {set-cookie a=1} {set-cookie b=2}]\ntrailers [{grpc-status 0}]\nreceived" {
		t.Errorf("got\n%s", got)
	}
	s.Close()
	c := l.ended(1)
	if c.outcome != "closed" || c.opened.Protocol != "h2" || c.opened.Client.NegotiatedProtocol != "h2" || c.opened.Info.TLS.NegotiatedProtocol != "h2" {
		t.Errorf("got %+v", c.opened)
	}
}

// The target gets the requests in the order of the browser, all at once, and one
// that waits holds no other.
func TestStreamsAtOnce(t *testing.T) {
	const all = 60
	l := newLab(t)
	var together sync.WaitGroup
	together.Add(all)
	l.serveStreams(0, func(_ *engine.Session, st *engine.Stream, head engine.StreamHead) {
		together.Done()
		together.Wait()
		st.WriteHead(fields(":status", "200", "path", head.Fields[3].Value), true)
	})
	s := l.session()
	var streams []*engine.Stream
	for i := range all {
		streams = append(streams, openStream(t, s, true, asking("GET", fmt.Sprintf("/%d", i))))
	}
	for i, st := range streams {
		if got := answerOf(st); !strings.Contains(got, fmt.Sprintf("path: /%d\n", i)) {
			t.Fatalf("%d: got %s", i, got)
		}
	}
	for i := range all { // the numbers have the order of the browser
		l.mu.Lock()
		r := l.records[0]
		l.mu.Unlock()
		r.mu.Lock()
		var path string
		for _, one := range r.streams {
			if one.id == uint32(2*i+1) {
				path = string(one.request)
			}
		}
		r.mu.Unlock()
		if !strings.Contains(path, fmt.Sprintf(":path: /%d\n", i)) {
			t.Errorf("stream %d is %s", 2*i+1, path)
		}
	}
}

func isReset(err error, code uint32) bool {
	var reset *engine.StreamError
	return errors.As(err, &reset) && reset.Code == code
}

func TestStreamsCut(t *testing.T) {
	l := newLab(t)
	seen := make(chan error, 10)
	l.serveStreams(0, func(_ *engine.Session, st *engine.Stream, head engine.StreamHead) {
		switch head.Fields[3].Value {
		case "/slow": // the browser gives it up
			st.WriteHead(fields(":status", "200"), false)
			st.Write([]byte("start"))
			<-st.Cut()
			seen <- st.Err()
		case "/refused":
			st.Reset(7)
		case "/half":
			st.WriteHead(fields(":status", "200"), false)
			st.Write([]byte("half"))
			st.Reset(11)
		case "/early": // the answer is whole, and the rest of the request is not wanted
			st.WriteHead(fields(":status", "413"), false)
			st.Write([]byte("too large"))
			st.End(nil)
			st.Reset(0)
		default:
			st.WriteHead(fields(":status", "204"), true)
		}
	})
	s := l.session()

	st := openStream(t, s, true, asking("GET", "/slow"))
	st.ReadHead()
	io.ReadFull(st, make([]byte, 5))
	st.Reset(8)
	if err := <-seen; !isReset(err, 8) {
		t.Errorf("the target saw %v", err)
	}
	st = openStream(t, s, false, asking("POST", "/slow"))
	st.ReadHead()
	st.Reset(5)
	if err := <-seen; !isReset(err, 5) {
		t.Errorf("the target saw %v", err)
	}
	st = openStream(t, s, true, asking("GET", "/refused"))
	if _, err := st.ReadHead(); !isReset(err, 7) {
		t.Errorf("got %v", err)
	}
	st = openStream(t, s, true, asking("GET", "/half"))
	st.ReadHead()
	if body, err := io.ReadAll(st); string(body) != "half" || !isReset(err, 11) {
		t.Errorf("got %q, %v", body, err)
	}
	st = openStream(t, s, false, asking("POST", "/early"))
	if got := answerOf(st); got != "HTTP/2\n:status: 413\n\ntoo large" {
		t.Errorf("got %s", got)
	}
	select {
	case <-st.Cut():
		if !isReset(st.Err(), 0) {
			t.Errorf("got %v", st.Err())
		}
	case <-time.After(20 * time.Second):
		t.Error("the browser goes on with its request")
	}
	// The connection is as good as before.
	if got := answerOf(openStream(t, s, true, asking("GET", "/"))); got != "HTTP/2\n:status: 204\n\n" {
		t.Errorf("got %s", got)
	}
	for i, want := range []string{
		"client-closed RST_STREAM CANCEL", "client-closed RST_STREAM STREAM_CLOSED", "reset RST_STREAM REFUSED_STREAM",
		"reset RST_STREAM ENHANCE_YOUR_CALM", "complete RST_STREAM NO_ERROR", "complete",
	} {
		if got := l.stream(1, i+1); got.outcome != want {
			t.Errorf("stream %d: got %q, want %q", i+1, got.outcome, want)
		}
	}
}

// A target that ends a stream without a head leaves no browser waiting.
func TestStreamWithoutAHead(t *testing.T) {
	l := newLab(t)
	l.serveStreams(0, func(_ *engine.Session, st *engine.Stream, _ engine.StreamHead) { st.End(nil) })
	st := openStream(t, l.session(), true, asking("GET", "/"))
	if _, err := st.ReadHead(); !isReset(err, 1) {
		t.Errorf("got %v", err)
	}
	if got := l.stream(1, 1).outcome; got != "failed an end without a head" {
		t.Errorf("got %q", got)
	}
}

// The end of the target is that of the browser, once all that was said has come.
func TestTargetEndsStreams(t *testing.T) { synctest.Test(t, testTargetEndsStreams) }

func testTargetEndsStreams(t *testing.T) {
	l := newStillLab(t)
	l.serveStreams(0, func(s *engine.Session, st *engine.Stream, head engine.StreamHead) {
		switch head.Fields[3].Value {
		case "/last":
			s.Leave(st.ID(), 0, []byte("bye"))
			st.WriteHead(fields(":status", "200"), false)
			st.Write([]byte("the last one"))
			st.End(nil)
		case "/soon": // as servers do before they stop
			s.Leave(1<<31-1, 0, nil)
			st.WriteHead(fields(":status", "204"), true)
		case "/angry":
			s.Leave(0, 11, []byte("too many"))
		case "/cut":
			st.WriteHead(fields(":status", "200"), false)
			st.Write([]byte("half"))
			time.Sleep(time.Second)
			s.Close()
		}
	})
	s := l.session()
	if got := answerOf(openStream(t, s, true, asking("GET", "/last"))); !strings.HasSuffix(got, "the last one") {
		t.Errorf("got %s", got)
	}
	away, err := s.NextGoAway(nil)
	if err != nil || away.Last != 1 || away.Code != "NO_ERROR" || string(away.Debug) != "bye" {
		t.Errorf("got %+v, %v", away, err)
	}
	if _, err := s.Open(nil, asking("GET", "/"), true); !errors.Is(err, engine.ErrNoStream) {
		t.Errorf("got %v", err)
	}

	s = l.session()
	st := openStream(t, s, true, asking("GET", "/angry"))
	if _, err := st.ReadHead(); err == nil {
		t.Error("it is answered")
	}
	if away, err := s.NextGoAway(nil); err != nil || away.Code != "ENHANCE_YOUR_CALM" || string(away.Debug) != "too many" {
		t.Errorf("got %+v, %v", away, err)
	}

	s = l.session()
	st = openStream(t, s, true, asking("GET", "/cut"))
	st.ReadHead()
	if body, err := io.ReadAll(st); string(body) != "half" || err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("got %q, %v", body, err)
	}
	if _, err := s.Accept(); err == nil {
		t.Error("the connection goes on")
	}
	soon := l.session()
	answerOf(openStream(t, soon, true, asking("GET", "/soon")))
	if away, err := soon.NextGoAway(nil); err != nil || away.Last != 1<<31-1 || away.Code != "NO_ERROR" {
		t.Errorf("got %+v, %v", away, err)
	}
	if c := l.ended(3); c.outcome != "closed" || l.stream(3, 1).outcome != "closed" {
		t.Errorf("got %s, %s", c.outcome, l.stream(3, 1).outcome)
	}
}

// The browser learns that its requests were processed, those already over included:
// it would send them again otherwise.
func TestTargetLeavesAfterItsAnswers(t *testing.T) {
	synctest.Test(t, testTargetLeavesAfterItsAnswers)
}

func testTargetLeavesAfterItsAnswers(t *testing.T) {
	l := newStillLab(t)
	target := make(chan *engine.Session, 3)
	l.serveStreams(0, func(s *engine.Session, st *engine.Stream, head engine.StreamHead) {
		target <- s
		if head.Fields[3].Value == "/" {
			st.WriteHead(fields(":status", "204"), true)
		}
	})
	s := l.session()
	for i := range 2 {
		answerOf(openStream(t, s, true, asking("GET", "/")))
		l.stream(1, i+1)
	}
	st := openStream(t, s, true, asking("GET", "/never"))
	<-target
	<-target
	far := <-target
	synctest.Wait() // the record of a stream ends just before it is forgotten
	far.Leave(3, 0, nil)
	if _, err := st.ReadHead(); !isReset(err, 7) {
		t.Errorf("got %v", err)
	}
	first, err := s.NextGoAway(nil)
	if err != nil || first.Last != 3 {
		t.Fatalf("got %+v, %v", first, err)
	}
	l.stream(1, 3)
	synctest.Wait()
	// What was refused does not count, now that it is over too.
	far.Leave(3, 0, []byte("again"))
	if away, err := s.NextGoAway(first); err != nil || away.Last != 3 {
		t.Errorf("got %+v, %v", away, err)
	}
}

func TestStreamsOfABrowserThatLeaves(t *testing.T) {
	l := newLab(t)
	seen := make(chan struct{}, 2)
	l.serveStreams(0, func(s *engine.Session, st *engine.Stream, _ engine.StreamHead) {
		seen <- struct{}{}
		<-st.Cut()
		seen <- struct{}{}
	})
	s := l.session()
	openStream(t, s, true, asking("GET", "/"))
	<-seen
	s.Close()
	<-seen
	if got := l.stream(1, 1).outcome; got != "client-closed" {
		t.Errorf("got %s", got)
	}
	// Voight cuts too, and says why.
	s = l.session()
	openStream(t, s, true, asking("GET", "/"))
	<-seen
	l.cancel(errors.New("the project closes"))
	<-seen
	if got := l.stream(2, 1).outcome; got != "cancelled" {
		t.Errorf("got %s", got)
	}
	if r := l.ended(2); r.outcome != "cancelled" || r.reason != "the project closes" {
		t.Errorf("got %s, %s", r.outcome, r.reason)
	}
}

// The browser gets the limit of the target, up to that of Voight.
func TestStreamLimitPasses(t *testing.T) {
	for most, want := range map[uint32]uint32{3: 3, maxStreams + 1: maxStreams} {
		l := newLab(t)
		l.serveStreams(most, func(_ *engine.Session, st *engine.Stream, _ engine.StreamHead) {
			st.WriteHead(fields(":status", "204"), true)
		})
		s := l.session()
		if got := answerOf(openStream(t, s, true, asking("GET", "/"))); got != "HTTP/2\n:status: 204\n\n" {
			t.Errorf("got %s", got)
		}
		if n, limited := s.MaxStreams(); n != want || !limited {
			t.Errorf("got %d, %v for %d", n, limited, most)
		}
	}
}

// A browser that breaks HTTP/2 is cut, and the owner knows why.
func TestBrowserBreaksStreams(t *testing.T) {
	l := newLab(t)
	l.serveStreams(0, func(*engine.Session, *engine.Stream, engine.StreamHead) {})
	b := l.secured("target.test:443", "target.test", "h2")
	b.say(engine.Preface + "\x00\x00\x00\x04\x00\x00\x00\x00\x00" + "\x00\x00\x01\x00\x00\x00\x00\x00\x00a") // data on no stream
	io.Copy(io.Discard, b.r)
	b.Close()
	const broken = "the browser broke HTTP/2 (PROTOCOL_ERROR): "
	if r := l.ended(1); r.outcome != "closed" || !strings.HasPrefix(r.reason, broken) || !strings.Contains(l.reported(), "unreadable target.test "+broken) {
		t.Errorf("got %s, %s\n%s", r.outcome, r.reason, l.reported())
	}
}

// A target that resets the connection resets that of the browser, and one that breaks
// it is told to the owner.
func TestTargetBreaksConnections(t *testing.T) {
	l := newLab(t)
	wire := func(conn net.Conn) *net.TCPConn { return conn.(*tls.Conn).NetConn().(*net.TCPConn) }
	l.secure("target.test:443", &tls.Config{NextProtos: []string{"h2"}}, func(conn net.Conn) {
		serveSession(conn, 0, func(*engine.Session, *engine.Stream, engine.StreamHead) {
			wire(conn).SetLinger(0)
			wire(conn).Close()
		})
	})
	s := l.session()
	if _, err := openStream(t, s, true, asking("GET", "/")).ReadHead(); !errors.Is(err, syscall.ECONNRESET) {
		t.Errorf("got %v", err)
	}
	if r := l.ended(1); r.outcome != "reset" || l.stream(1, 1).outcome != "reset" {
		t.Errorf("got %s, %s", r.outcome, l.stream(1, 1).outcome)
	}
	junk := func(conn net.Conn) {
		io.WriteString(wire(conn), "this is no record of TLS")
		io.Copy(io.Discard, wire(conn))
	}
	l.secure("target.test:443", &tls.Config{NextProtos: []string{"h2"}}, func(conn net.Conn) {
		serveSession(conn, 0, func(*engine.Session, *engine.Stream, engine.StreamHead) { junk(conn) })
	})
	l.secure("old.test:443", nil, func(conn net.Conn) { hear(bufio.NewReader(conn), "\r\n\r\n"); junk(conn) })
	s = l.session()
	if _, err := openStream(t, s, true, asking("GET", "/")).ReadHead(); err == nil {
		t.Error("it is answered")
	}
	s.Close()
	b := l.secured("old.test:443", "old.test")
	b.say("GET / HTTP/1.1\r\n\r\n")
	b.end()
	b.Close()
	for i, host := range []string{"target.test", "old.test"} {
		if r := l.ended(i + 2); r.outcome != "failed" || r.reason == "" || !strings.Contains(l.reported(), "unreachable "+host+" ") {
			t.Errorf("%s: got %s, %s\n%s", host, r.outcome, r.reason, l.reported())
		}
	}
}

// Each side speaks what the target chose.
func TestVersionOfTheTarget(t *testing.T) { synctest.Test(t, testVersionOfTheTarget) }

func testVersionOfTheTarget(t *testing.T) {
	l := newStillLab(t)
	serve := func(conn net.Conn) {
		if c, ok := conn.(*tls.Conn); ok && (c.Handshake() != nil || c.ConnectionState().NegotiatedProtocol == "http/1.1") {
			echo(conn)
			return
		}
		serveSession(conn, 0, func(_ *engine.Session, st *engine.Stream, _ engine.StreamHead) {
			st.WriteHead(fields(":status", "204"), true)
		})
	}
	l.secure("new.test:443", &tls.Config{NextProtos: []string{"h2", "http/1.1"}}, serve)
	l.secure("old.test:443", &tls.Config{NextProtos: []string{"http/1.1"}}, serve)
	l.secure("silent.test:443", nil, serve)
	l.target("plain.test:80", serve)
	works := func(b *browser) {
		t.Helper()
		s := engine.NewSession(b.Conn, engine.SessionOptions{Client: true})
		defer s.Close()
		if got := answerOf(openStream(t, s, true, asking("GET", "/"))); got != "HTTP/2\n:status: 204\n\n" {
			t.Errorf("got %s", got)
		}
	}
	for _, test := range []struct {
		host    string
		offered []string
		want    string
	}{
		{"new", []string{"h2", "http/1.1"}, "h2"},
		{"new", []string{"h2"}, "h2"}, // gRPC
		{"new", []string{"h2", "other"}, "h2"},
		{"new", []string{"http/1.1"}, "http/1.1"},
		{"old", []string{"h2", "http/1.1"}, "http/1.1"},
		{"silent", []string{"h2", "http/1.1"}, ""},
		{"silent", nil, ""},
	} {
		b := l.secured(test.host+".test:443", test.host+".test", test.offered...)
		if got := b.Conn.(*tls.Conn).ConnectionState().NegotiatedProtocol; got != test.want {
			t.Errorf("%s with %q: got %q", test.host, test.offered, got)
		}
		switch {
		case test.want == "http/1.1":
			b.say("GET /old HTTP/1.1\r\nHost: a\r\n\r\n")
			b.expectEcho("GET /old HTTP/1.1\r\nHost: a\r\n\r\n")
		default: // without a word too
			works(b)
		}
	}
	works(l.tunnel("plain.test:80"))
	b := l.tunnel("plain.test:80")
	synctest.Wait() // the settings of the target come first
	works(b)
	// A client of HTTP/2 alone, with a target that has none, fails as it would.
	b = l.tunnel("old.test:443")
	if err := tls.Client(b.Conn, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2"}}).Handshake(); err == nil {
		t.Error("the browser got a protocol that the target has not")
	}
	if got := l.reported(); !strings.Contains(got, "unreachable old.test") || strings.Contains(got, "unreadable") {
		t.Errorf("got %s", got)
	}
}

func TestRulesOnStreams(t *testing.T) {
	l := newLab(t)
	l.rules = compileRules(t,
		Rule{ID: "r1", On: "request", Part: "line", Action: "replace", Find: "GET /old", With: "POST /new"},
		Rule{ID: "r2", On: "request", Part: "header", Action: "add", Name: "X-Role", With: "admin"},
		Rule{ID: "r3", On: "request", Part: "header", Action: "replace", Name: "Host", With: "other.test"},
		Rule{ID: "r4", On: "request", Part: "body", Action: "replace", Find: "user", With: "administrator"},
		Rule{ID: "r5", On: "response", Part: "line", Action: "replace", Find: "403", With: "200 OK"},
		Rule{ID: "r6", On: "response", Part: "header", Action: "remove", Name: "X-Frame-Options"},
		Rule{ID: "r7", On: "response", Part: "body", Action: "replace", Find: "no", With: "yes", If: When{Type: "text/plain"}},
		Rule{ID: "r8", On: "request", Part: "line", Action: "replace", Find: " HTTP/2", With: "", If: When{Path: "/broken"}},
		Rule{ID: "r9", On: "response", Part: "body", Action: "add", With: "x", If: When{Type: "event-stream"}},
	)
	received := make(chan string, 3)
	l.serveStreams(0, func(_ *engine.Session, st *engine.Stream, head engine.StreamHead) {
		body, _ := io.ReadAll(st)
		received <- string(engine.List(head.Fields, st.Trailers(), body))
		kind := "text/plain"
		if head.Fields[3].Value == "/events" {
			kind = "text/event-stream"
		}
		st.WriteHead(fields(":status", "403", "content-type", kind, "x-frame-options", "DENY", "content-length", "2"), false)
		st.Write([]byte("no"))
		st.End(fields("sum", "1"))
	})
	s := l.session()
	st := openStream(t, s, false, asking("GET", "/old?a=1", "content-length", "6"))
	st.Write([]byte("a=user"))
	st.End(fields("sum", "2"))
	const sent = "HTTP/2\n:method: POST\n:scheme: https\n:authority: other.test\n:path: /new?a=1\ncontent-length: 15\nx-role: admin\nHTTP/2 trailers\nsum: 2\n\na=administrator"
	if got := <-received; got != sent {
		t.Errorf("the target received\n%s", got)
	}
	const answer = "HTTP/2\n:status: 200\ncontent-type: text/plain\ncontent-length: 3\nHTTP/2 trailers\nsum: 1\n\nyes"
	if got := answerOf(st); got != answer {
		t.Errorf("got\n%s", got)
	}
	r := l.stream(1, 1)
	want := fmt.Sprintf("rules %q from %q\n", []string{"r4 changed the request", "r1 changed the request", "r2 changed the request", "r3 changed the request"},
		engine.List(asking("GET", "/old?a=1", "content-length", "6"), fields("sum", "2"), []byte("a=user"))) +
		"sent trailers [{sum 2}]\n" +
		"response [{:status 403} {content-type text/plain} {x-frame-options DENY} {content-length 2}]\n" +
		fmt.Sprintf("rules %q to %q\n", []string{"r7 changed the response", "r5 changed the response", "r6 changed the response"}, answer) +
		"trailers [{sum 1}]\nreceived"
	if got := strings.Join(r.log, "\n"); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if string(r.request) != strings.Replace(sent, "HTTP/2 trailers\nsum: 2\n", "", 1) || string(r.received) != "no" {
		t.Errorf("got %s and %s", r.request, r.received)
	}

	st = openStream(t, s, true, asking("GET", "/broken"))
	if got := <-received; !strings.Contains(got, ":path: /broken\n") {
		t.Errorf("got %s", got)
	}
	answerOf(st)
	st = openStream(t, s, true, asking("GET", "/events"))
	<-received
	if got := answerOf(st); !strings.HasSuffix(got, "\n\nno") {
		t.Errorf("got %s", got)
	}
	for _, want := range []string{`r8 failed on the request, which passed without it: the first line would be "GET /broken"`, "r9 failed on the response, which passed without it: a stream of events has no end"} {
		if !strings.Contains(l.reported(), want) {
			t.Errorf("no %s in\n%s", want, l.reported())
		}
	}
}

// The other form of a message has its body only when that changed, whoever changed it.
func TestOtherFormOnStreams(t *testing.T) {
	l := newLab(t)
	d := l.desk()
	l.rules = compileRules(t,
		Rule{On: "request", Part: "body", Action: "replace", Find: "user", With: "admin", If: When{Path: "body"}},
		Rule{On: "request", Part: "header", Action: "add", Name: "x", With: "1", If: When{Path: "head"}},
		Rule{On: "response", Part: "line", Action: "replace", Find: "403", With: "200", If: When{Path: "head"}},
		Rule{On: "response", Part: "body", Action: "add", With: "!", If: When{Path: "body"}})
	l.serveStreams(0, func(_ *engine.Session, st *engine.Stream, _ engine.StreamHead) {
		io.Copy(io.Discard, st)
		st.WriteHead(fields(":status", "403"), false)
		st.Write([]byte("no"))
		st.End(nil)
	})
	s := l.session()
	came := func(path, body string) string { return string(engine.List(asking("POST", path), nil, []byte(body))) }
	for i, test := range []struct {
		path     string
		released string // by the breakpoint, "" as it was
		from, to string // "" when nothing changed
	}{
		{"/head", "", came("/head", ""), "HTTP/2\n:status: 200\n\n"},
		{"/body", "", came("/body", "a=user"), "HTTP/2\n:status: 403\n\nno!"},
		{"/head/body", "", came("/head/body", "a=user"), "HTTP/2\n:status: 200\n\nno!"},
		{"/held", came("/other", "a=user"), came("/held", ""), ""},
		{"/held", came("/held", "a=b"), came("/held", "a=user"), ""},
		{"/held/body", came("/other", "a=user"), came("/held/body", ""), "HTTP/2\n:status: 403\n\nno!"}, // back as it came
		{"/held/body", came("/other", "a=admin"), came("/held/body", "a=user"), "HTTP/2\n:status: 403\n\nno!"},
	} {
		st := openStream(t, s, false, asking("POST", test.path))
		st.Write([]byte("a=user"))
		st.End(nil)
		if test.released != "" {
			next(t, d.came)
			d.answers <- []byte(test.released)
		}
		answerOf(st)
		log := strings.Join(l.stream(1, i+1).log, "\n")
		if !strings.Contains(log, fmt.Sprintf("] from %q", test.from)) {
			t.Errorf("%s: no request from %q in\n%s", test.path, test.from, log)
		}
		if want := fmt.Sprintf("] to %q", test.to); test.to != "" && !strings.Contains(log, want) || test.to == "" && strings.Contains(log, "] to ") {
			t.Errorf("%s: no response to %q in\n%s", test.path, test.to, log)
		}
	}
}

// A head too large to be read cannot pass, and it is said.
func TestStreamHeadTooLarge(t *testing.T) {
	l := newLab(t)
	seen := make(chan error, 1)
	l.serveStreams(0, func(_ *engine.Session, st *engine.Stream, head engine.StreamHead) {
		if head.Fields[3].Value == "/large" {
			st.WriteHead(fields(":status", "200", "x", strings.Repeat("a", 2*engine.MaxHead)), false)
			<-st.Cut()
			seen <- st.Err()
			return
		}
		st.WriteHead(fields(":status", "204"), true)
	})
	s := l.session()
	st := openStream(t, s, true, asking("GET", "/", "x", strings.Repeat("a", 2*engine.MaxHead)))
	if _, err := st.ReadHead(); !isReset(err, 2) {
		t.Errorf("got %v", err)
	}
	if got := answerOf(openStream(t, s, true, asking("GET", "/"))); got != "HTTP/2\n:status: 204\n\n" {
		t.Errorf("got %s", got)
	}
	if !strings.Contains(l.reported(), "unreadable target.test the head of a request is larger than") || len(l.unsent) != 1 {
		t.Errorf("got %s, %d", l.reported(), len(l.unsent))
	}
	// That of a response too.
	if _, err := openStream(t, s, true, asking("GET", "/large")).ReadHead(); !isReset(err, 2) {
		t.Errorf("got %v", err)
	}
	if err := next(t, seen); !isReset(err, 2) {
		t.Errorf("the target saw %v", err)
	}
	if got := l.stream(1, 2); !strings.HasPrefix(got.outcome, "failed") || !strings.Contains(l.reported(), "unreadable target.test the head of a response is larger than") {
		t.Errorf("got %s\n%s", got.outcome, l.reported())
	}
}

// The client and the server of the standard library, which are not ours, with
// bodies larger than every window.
func TestStreamsWithOthers(t *testing.T) {
	l := newLab(t)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Trailer", "Sum")
		w.Header().Set("Proto", r.Proto)
		n, _ := io.Copy(w, r.Body)
		w.Header().Set("Sum", fmt.Sprint(n))
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	l.names["target.test:443"] = server.Listener.Addr().String()
	through, _ := url.Parse("http://" + l.address)
	transport := &http.Transport{Proxy: http.ProxyURL(through), ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{RootCAs: roots(l.authority)}}
	client := &http.Client{Transport: transport}
	var all sync.WaitGroup
	for i := range 20 {
		all.Go(func() {
			body := bytes.Repeat([]byte{byte(i)}, 3<<20)
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, "POST", "https://target.test/", bytes.NewReader(body))
			resp, err := client.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			got, err := io.ReadAll(resp.Body)
			if err != nil || !bytes.Equal(got, body) || resp.ProtoMajor != 2 || resp.Header.Get("Proto") != "HTTP/2.0" || resp.Trailer.Get("Sum") != fmt.Sprint(len(body)) {
				t.Errorf("%d: got %d bytes in %s, %v, %v", i, len(got), resp.Proto, resp.Trailer, err)
			}
		})
	}
	all.Wait()
	transport.CloseIdleConnections()
	l.ended(1)
}

// The reason that a target gives when it ends a connection is in its record.
func TestTargetSaysWhyItLeaves(t *testing.T) { synctest.Test(t, testTargetSaysWhyItLeaves) }

func testTargetSaysWhyItLeaves(t *testing.T) {
	l := newStillLab(t)
	l.serveStreams(0, func(s *engine.Session, st *engine.Stream, head engine.StreamHead) {
		if head.Fields[3].Value == "/angry" {
			s.Leave(0, 11, []byte("too many"))
		} else {
			s.Leave(st.ID(), 0, []byte("bye"))
			st.WriteHead(fields(":status", "204"), true)
		}
		time.Sleep(time.Second)
		s.Close()
	})
	for i, path := range []string{"/angry", "/last"} {
		openStream(t, l.session(), true, asking("GET", path)).ReadHead()
		c := l.ended(i + 1)
		if said := strings.Contains(c.reason, "ENHANCE_YOUR_CALM") && strings.Contains(c.reason, "too many"); c.outcome != "closed" || said != (i == 0) || i == 1 && c.reason != "" {
			t.Errorf("%s: got %q, %q", path, c.outcome, c.reason)
		}
	}
}

// There is no 101 in HTTP/2: the response comes after it.
func TestStatus101OnAStream(t *testing.T) {
	l := newLab(t)
	l.serveStreams(0, func(_ *engine.Session, st *engine.Stream, _ engine.StreamHead) {
		st.WriteHead(fields(":status", "101"), false)
		st.WriteHead(fields(":status", "200", "x", "final"), false)
		st.Write([]byte("body"))
		st.End(nil)
	})
	st := openStream(t, l.session(), true, asking("GET", "/"))
	for _, want := range []string{"101", "200"} {
		if head, err := st.ReadHead(); err != nil || head.Fields[0].Value != want {
			t.Fatalf("got %v, %v, want %s", head.Fields, err, want)
		}
	}
	if body, err := io.ReadAll(st); string(body) != "body" || err != nil {
		t.Errorf("got %q, %v", body, err)
	}
}

// What a rule held is free once it left, however long the answer lasts.
func TestStreamGivesBackWhatItHeld(t *testing.T) {
	l := newLab(t)
	l.rules = compileRules(t, Rule{On: "request", Part: "body", Action: "replace", Find: "user", With: "admin"})
	last := make(chan struct{})
	l.serveStreams(0, func(_ *engine.Session, st *engine.Stream, _ engine.StreamHead) {
		body, _ := io.ReadAll(st)
		st.WriteHead(fields(":status", "200", "content-type", "text/event-stream"), false)
		st.Write(body[:5])
		<-last
		st.End(nil)
	})
	st := openStream(t, l.session(), false, asking("POST", "/events"))
	st.Write(append([]byte("user"), make([]byte, 100_000)...))
	st.End(nil)
	st.ReadHead()
	got := make([]byte, 5)
	if _, err := io.ReadFull(st, got); string(got) != "admin" {
		t.Errorf("got %q, %v", got, err)
	}
	l.wait(func() bool { return l.proxy.held.left.Load() == maxHeld })
	close(last)
	io.ReadAll(st)
}
