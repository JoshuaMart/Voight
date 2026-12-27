package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// A desk is where the requests held wait for an answer.
type desk struct {
	came    chan Paused
	answers chan []byte
	done    chan string
}

func (l *lab) desk() *desk {
	d := &desk{came: make(chan Paused, 10), answers: make(chan []byte), done: make(chan string, 10)}
	l.pause = func(ctx context.Context, p Paused) Released {
		d.came <- p
		r := Released{Done: func(exchange int64, problem string) { d.done <- fmt.Sprintf("%d %s", exchange, problem) }}
		select {
		case r.Request = <-d.answers:
		case <-ctx.Done():
		}
		return r
	}
	return d
}

// next waits for something, with a limit: a proxy that waits by mistake waits for ever.
func next[T any](t *testing.T, from chan T) (v T) {
	t.Helper()
	select {
	case v = <-from:
	case <-time.After(20 * time.Second):
		t.Fatal("nothing came")
	}
	return v
}

func TestPause(t *testing.T) {
	l := newLab(t)
	d := l.desk()
	l.rules = compileRules(t, Rule{ID: "r1", On: "request", Part: "header", Name: "X", Action: "replace", With: "new"})
	seen := make(chan string, 10)
	l.target("a.test:80", func(conn net.Conn) {
		r := engine.NewRequestReader(conn)
		for {
			req, err := r.ReadRequest()
			if err != nil {
				return
			}
			body, _ := io.ReadAll(req)
			seen <- string(req.Head.Raw) + string(body)
			io.WriteString(conn, okay)
		}
	})
	b := l.browser()
	const post = "POST http://a.test/held HTTP/1.1\r\nX: old\r\nContent-Length: 4\r\n\r\nuser"
	const ruled = "POST /held HTTP/1.1\r\nX: new\r\nContent-Length: 4\r\n\r\nuser"

	// As it is, after the rules.
	b.say(post)
	p := next(t, d.came)
	if string(p.Request) != ruled || p.Host != "a.test" || p.Port != 80 || p.Scheme != "http" || p.Protocol != "" {
		t.Errorf("got %+v, %q", p, p.Request)
	}
	if len(seen) > 0 {
		t.Error("it left before the answer")
	}
	d.answers <- nil
	if got := next(t, seen); got != ruled {
		t.Errorf("got %q", got)
	}
	b.expect(okay)
	if got := next(t, d.done); got != "1 " {
		t.Errorf("done with %q", got)
	}

	// Another one in its place, and the browser's own is kept.
	b.say(post)
	next(t, d.came)
	const other = "PUT /other HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nadmin\r\n0\r\n\r\n"
	d.answers <- []byte(other)
	if got := next(t, seen); got != other {
		t.Errorf("got %q", got)
	}
	b.expect(okay)
	if got := next(t, d.done); got != "2 " {
		t.Errorf("done with %q", got)
	}
	// Those that no breakpoint wants pass, and the connection goes on.
	b.say("GET http://a.test/free HTTP/1.1\r\n\r\n")
	next(t, seen)
	b.expect(okay)
	b.Close()
	r := l.ended(1)
	for _, want := range []string{"request PUT /other", ` s and changed it"] from "POST http://a.test/held HTTP/1.1\r\nX: old\r\nContent-Length: 4\r\n\r\nuser"`} {
		if !strings.Contains(r.all(), want) {
			t.Errorf("%s is not in\n%s", want, r.all())
		}
	}
}

// Many targets close a connection after a few seconds without a request.
func TestPauseOutlivesTheConnection(t *testing.T) {
	for name, secure := range map[string]bool{"plain": false, "secure": true} {
		t.Run(name, func(t *testing.T) { synctest.Test(t, func(t *testing.T) { testPauseOutlivesTheConnection(t, secure) }) })
	}
}

func testPauseOutlivesTheConnection(t *testing.T, secure bool) {
	l := newStillLab(t)
	d := l.desk()
	leave := make(chan struct{})
	serve := func(conn net.Conn) {
		r := bufio.NewReader(conn)
		first := strings.Contains(hear(r, "\r\n\r\n"), "/first")
		io.WriteString(conn, okay)
		if first {
			<-leave
			return
		}
		io.Copy(io.Discard, r)
	}
	address, from := "a.test:80", "http://a.test"
	if secure {
		address, from = "a.test:443", ""
		l.secure(address, nil, serve)
	} else {
		l.target(address, serve)
	}
	// hold leaves a request held, on a connection that the target then closes.
	hold := func() *browser {
		var b *browser
		if secure {
			b = l.secured(address, "a.test", "h2", "http/1.1")
		} else {
			b = l.browser()
		}
		b.say("GET " + from + "/first HTTP/1.1\r\n\r\n")
		b.expect(okay)
		b.say("GET " + from + "/held HTTP/1.1\r\n\r\n")
		next(t, d.came)
		leave <- struct{}{}
		synctest.Wait()
		return b
	}
	b := hold()
	d.answers <- nil
	b.expect(okay)
	if got := next(t, d.done); got != "1 " {
		t.Errorf("done with %q", got)
	}
	if first := l.ended(1); first.outcome != "closed" || first.hasSent("/held") {
		t.Errorf("got %s, %q", first.outcome, first.sent)
	}
	b.Close()
	if second := l.ended(2); !second.hasSent("GET /held") {
		t.Errorf("got %q", second.sent)
	}

	// One that is gone for good.
	b = hold()
	l.mu.Lock()
	delete(l.names, address)
	l.mu.Unlock()
	d.answers <- nil
	if got := hear(b.r, "\r\n\r\n"); !strings.HasPrefix(got, "HTTP/1.1 502 ") {
		t.Errorf("got %q", got)
	}
	if got := next(t, d.done); !strings.HasPrefix(got, "0 ") || len(got) < 5 {
		t.Errorf("done with %q", got)
	}
	b.Close()
	if len(l.unsent) != 1 || !strings.Contains(l.unsent[0], `"GET /held HTTP/1.1`) || !strings.HasPrefix(l.reported(), "unreachable a.test") {
		t.Errorf("got %q, %q", l.unsent, l.reported())
	}
}

// Nothing leaves for a browser that is gone, and nothing waits once the project closes.
func TestPauseEnds(t *testing.T) {
	l := newLab(t)
	d := l.desk()
	l.target("a.test:80", echo)
	b := l.browser()
	b.say("GET http://a.test/held HTTP/1.1\r\n\r\n")
	next(t, d.came)
	b.Close()
	if got := next(t, d.done); got != "0 "+errBrowserLeft.Error() {
		t.Errorf("done with %q", got)
	}
	if r := l.ended(1); len(r.sent) > 0 {
		t.Errorf("%q left", r.sent)
	}
	l.mu.Lock()
	if len(l.unsent) != 1 || !strings.Contains(l.unsent[0], `"GET /held HTTP/1.1`) {
		t.Errorf("got %q", l.unsent)
	}
	l.mu.Unlock()

	// With the next request there already, the end of the browser cannot be seen.
	b = l.browser()
	b.say("GET http://a.test/held HTTP/1.1\r\n\r\nGET http://a.test/2 HTTP/1.1\r\n\r\n")
	next(t, d.came)
	l.cancel(errors.New("the project closes"))
	next(t, d.done)
	if r := l.ended(2); r.outcome != "cancelled" {
		t.Errorf("got %s", r.outcome)
	}
	if len(l.unsent) != 1 {
		t.Errorf("got %q", l.unsent)
	}
}

// What is held does not keep the proxy from closing.
func TestCloseDuringAPause(t *testing.T) { synctest.Test(t, testCloseDuringAPause) }

func testCloseDuringAPause(t *testing.T) {
	l := newStillLab(t)
	d := l.desk()
	l.target("a.test:80", echo)
	l.serveStreams(0, func(*engine.Session, *engine.Stream, engine.StreamHead) { t.Error("a request left") })
	l.browser().say("GET http://a.test/held HTTP/1.1\r\n\r\nGET http://a.test/2 HTTP/1.1\r\n\r\n")
	openStream(t, l.session(), true, asking("GET", "/held"))
	next(t, d.came)
	next(t, d.came)
	l.proxy.Close(errors.New("the daemon stops"))
	for i := range 2 {
		if got := next(t, d.done); got != "0 "+errBrowserLeft.Error() {
			t.Errorf("done with %q", got)
		}
		if r := l.ended(i + 1); r.outcome != "cancelled" || r.reason != "the daemon stops" {
			t.Errorf("got %s, %s", r.outcome, r.reason)
		}
	}
	if len(l.unsent) > 0 {
		t.Errorf("got %q", l.unsent)
	}
}

// A target that takes no more requests while one is held never gets it: the browser is
// told that it may send it again, and nothing is recorded.
func TestHeldStreamOfATargetThatLeaves(t *testing.T) {
	synctest.Test(t, testHeldStreamOfATargetThatLeaves)
}

func testHeldStreamOfATargetThatLeaves(t *testing.T) {
	l := newStillLab(t)
	d := l.desk()
	l.serveStreams(0, func(s *engine.Session, st *engine.Stream, _ engine.StreamHead) {
		s.Leave(st.ID(), 0, nil)
		st.WriteHead(fields(":status", "204"), true)
	})
	s := l.session()
	held := openStream(t, s, true, asking("GET", "/held"))
	next(t, d.came)
	answerOf(openStream(t, s, true, asking("GET", "/")))
	synctest.Wait()
	d.answers <- nil
	if _, err := held.ReadHead(); !isReset(err, 7) {
		t.Errorf("got %v", err)
	}
	if got := next(t, d.done); got != "0 the target takes no more requests on this connection" {
		t.Errorf("done with %q", got)
	}
	s.Close()
	if r := l.ended(1); len(r.streams) != 1 {
		t.Errorf("%d are recorded", len(r.streams))
	}
}

func TestPauseOnStreams(t *testing.T) {
	l := newLab(t)
	d := l.desk()
	received := make(chan string, 5)
	l.serveStreams(0, func(_ *engine.Session, st *engine.Stream, head engine.StreamHead) {
		body, _ := io.ReadAll(st)
		received <- string(engine.List(head.Fields, st.Trailers(), body))
		st.WriteHead(fields(":status", "204"), true)
	})
	s := l.session()
	st := openStream(t, s, false, asking("POST", "/held"))
	st.Write([]byte("a=user"))
	st.End(nil)
	p := next(t, d.came)
	const listing = "HTTP/2\n:method: POST\n:scheme: https\n:authority: target.test\n:path: /held\n\na=user"
	if string(p.Request) != listing || p.Protocol != "h2" || p.Scheme != "https" || p.Port != 443 {
		t.Errorf("got %+v\n%s", p, p.Request)
	}
	// The others pass meanwhile.
	answerOf(openStream(t, s, true, asking("GET", "/free")))
	if got := next(t, received); !strings.Contains(got, "/free") {
		t.Errorf("got %s", got)
	}
	d.answers <- []byte("HTTP/2\n:method: PUT\n:scheme: https\n:authority: target.test\n:path: /other\n\na=admin")
	if got := next(t, received); got != "HTTP/2\n:method: PUT\n:scheme: https\n:authority: target.test\n:path: /other\n\na=admin" {
		t.Errorf("got %s", got)
	}
	answerOf(st)
	if got := next(t, d.done); got != "1 " {
		t.Errorf("done with %q", got)
	}
	r := l.stream(1, 2)
	if got := strings.Join(r.log, "\n"); !strings.Contains(got, fmt.Sprintf("and changed it\"] from %q", listing)) {
		t.Errorf("got %s", got)
	}

	st = openStream(t, s, true, asking("GET", "/held"))
	next(t, d.came)
	st.Reset(8)
	if got := next(t, d.done); got != "0 "+errBrowserLeft.Error() {
		t.Errorf("done with %q", got)
	}
	l.wait(func() bool { l.mu.Lock(); defer l.mu.Unlock(); return len(l.unsent) == 1 })
}

func TestCheckRequest(t *testing.T) {
	for request, want := range map[string]string{
		"GET / HTTP/1.1\r\n\r\n":                                           "",
		"POST / HTTP/1.1\r\nContent-Length: 2\r\n\r\nab":                   "",
		"POST / HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n":   "",
		"GET / HTTP/1.1\r\n":                                               "blank line",
		"":                                                                 "blank line",
		"POST / HTTP/1.1\r\nContent-Length: 3\r\n\r\nab":                   "shorter",
		"POST / HTTP/1.1\r\nContent-Length: 1\r\n\r\nab":                   "1 bytes follow",
		"GET / HTTP/1.1\r\n\r\nGET / HTTP/1.1\r\n\r\n":                     "18 bytes follow",
		"POST / HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nab\r\n": "shorter",
	} {
		err := CheckRequest([]byte(request), "")
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: %v", request, err)
		}
	}
	if err := CheckRequest([]byte("not a listing"), "h2"); err == nil {
		t.Error("no error")
	}
}

// A request released while the proxy is closing a connection that the target ended goes
// on another one too.
func TestPauseEndsAsTheTargetCloses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newStillLab(t)
		d := l.desk()
		l.secure("a.test:443", nil, func(conn net.Conn) {
			r := bufio.NewReader(conn)
			first := strings.Contains(hear(r, "\r\n\r\n"), "/first")
			io.WriteString(conn, okay)
			if first {
				closeWrite(conn) // it reads nothing more: the proxy takes a while to close
			}
			<-t.Context().Done()
		})
		b := l.secured("a.test:443", "a.test")
		b.say("GET /first HTTP/1.1\r\n\r\n")
		b.expect(okay)
		b.say("GET /held HTTP/1.1\r\n\r\n")
		next(t, d.came)
		synctest.Wait()
		d.answers <- nil
		b.expect(okay)
	})
}
