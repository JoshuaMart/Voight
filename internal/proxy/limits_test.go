package proxy

import (
	"bufio"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// A body that takes too long goes on without the rule or the breakpoint that waited
// for it. Nothing of it is lost, and it is said.
func TestSlowBodies(t *testing.T) { synctest.Test(t, testSlowBodies) }

func testSlowBodies(t *testing.T) {
	l := newStillLab(t)
	d := l.desk()
	l.rules = compileRules(t,
		Rule{On: "request", Part: "body", Action: "replace", Find: "a", With: "b", If: When{Path: "/up"}},
		Rule{On: "response", Part: "body", Action: "replace", Find: "a", With: "b", If: When{Path: "/down"}})
	var start time.Time
	at := func(want time.Duration) {
		t.Helper()
		if got := time.Since(start); got != want {
			t.Errorf("it came after %v, not %v", got, want)
		}
	}
	l.target("a.test:80", func(conn net.Conn) {
		r := bufio.NewReader(conn)
		for {
			head := hear(r, "\r\n\r\n")
			if head == "" {
				return
			}
			if strings.HasPrefix(head, "POST") {
				hear(r, "aaa")
				at(ruleTimeout)
				hear(r, "aaa")
				at(time.Minute)
			}
			io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 6\r\n\r\naaa")
			if strings.HasPrefix(head, "GET") {
				time.Sleep(time.Minute)
			}
			io.WriteString(conn, "aaa")
		}
	})
	b := l.browser()
	for _, path := range []string{"/up", "/held"} {
		start = time.Now()
		b.say("POST http://a.test" + path + " HTTP/1.1\r\nContent-Length: 6\r\n\r\naaa")
		time.Sleep(time.Minute)
		b.say("aaa")
		b.expect("HTTP/1.1 200 OK\r\nContent-Length: 6\r\n\r\naaaaaa")
	}
	start = time.Now()
	b.say("GET http://a.test/down HTTP/1.1\r\n\r\n")
	b.expect("HTTP/1.1 200 OK\r\nContent-Length: 6\r\n\r\naaa")
	at(ruleTimeout)
	b.expect("aaa")
	at(time.Minute)
	b.Close()
	const (
		up   = "r1 failed on the request, which passed without it: the body did not end within 10s"
		held = "a breakpoint did not hold the request: the body did not end within 10s"
		down = "r2 failed on the response, which passed without it: the body did not end within 10s"
	)
	for _, note := range []string{up, held, down} {
		if r := l.ended(1); !strings.Contains(r.all(), note) {
			t.Errorf("%q is not in\n%s", note, r.all())
		}
	}

	l.serveStreams(0, func(_ *engine.Session, st *engine.Stream, head engine.StreamHead) {
		p := make([]byte, 3)
		if head.Fields[0].Value == "POST" {
			io.ReadFull(st, p)
			at(ruleTimeout)
			io.ReadFull(st, p)
			at(time.Minute)
		}
		st.WriteHead(fields(":status", "200"), false)
		st.Write([]byte("aaa"))
		if head.Fields[0].Value == "GET" {
			time.Sleep(time.Minute)
		}
		st.Write([]byte("aaa"))
		st.End(nil)
	})
	s := l.session()
	for i, test := range []struct{ method, path, note string }{{"POST", "/up", up}, {"POST", "/held", held}, {"GET", "/down", down}} {
		start = time.Now()
		st := openStream(t, s, test.method == "GET", asking(test.method, test.path))
		st.SetReadDeadline(time.Time{})
		if test.method == "POST" {
			st.Write([]byte("aaa"))
			time.Sleep(time.Minute)
			st.Write([]byte("aaa"))
			st.End(nil)
		} else {
			st.ReadHead()
			at(ruleTimeout)
			synctest.Wait()
			if l.proxy.held.left.Load() != maxHeld {
				t.Error("the rest may take hours, and what came is still held")
			}
		}
		if body, err := io.ReadAll(st); string(body) != "aaaaaa" || err != nil {
			t.Errorf("%s: got %q, %v", test.path, body, err)
		}
		if got := l.stream(2, i+1); !strings.Contains(strings.Join(got.log, "\n"), test.note) || got.outcome != "complete" {
			t.Errorf("%s: got %s, %q", test.path, got.outcome, got.log)
		}
	}
	if got := l.reported(); got != "rule-failed a.test "+up+"\nrule-failed a.test "+down+"\nrule-failed target.test "+up+"\nrule-failed target.test "+down {
		t.Errorf("got\n%s", got)
	}
	if len(d.came) > 0 {
		t.Error("a breakpoint held a part of a request")
	}
}

// A browser has a time for its first request, and none after.
func TestSilentBrowsers(t *testing.T) { synctest.Test(t, testSilentBrowsers) }

func testSilentBrowsers(t *testing.T) {
	l := newStillLab(t)
	l.target("a.test:80", echo)
	for _, first := range []string{"", "GET http://a.test/ HTT"} {
		start := time.Now()
		b := l.browser()
		b.say(first)
		b.end()
		if got := time.Since(start); got != firstTimeout {
			t.Errorf("after %q, it was cut in %v", first, got)
		}
	}
	const day = 24 * time.Hour
	b := l.browser()
	for range 2 {
		b.say("GET http://a.test/ HTTP/1.1\r\n\r\n")
		b.expectEcho("GET / HTTP/1.1\r\n\r\n")
		time.Sleep(day)
	}
	b = l.tunnel("a.test:80")
	time.Sleep(day)
	b.say("GET / HTTP/1.1\r\n\r\n")
	b.expectEcho("GET / HTTP/1.1\r\n\r\n")
}

// Once the browser has closed its side, the target goes on for as long as it says
// something.
func TestSilenceAfterTheBrowserLeft(t *testing.T) {
	synctest.Test(t, testSilenceAfterTheBrowserLeft)
}

func testSilenceAfterTheBrowserLeft(t *testing.T) {
	l := newStillLab(t)
	l.outOfScope["out.test"], l.outOfScope["mute.test"] = true, true
	slow := func(conn net.Conn) {
		io.Copy(io.Discard, conn)
		for range 3 {
			time.Sleep(leftTimeout - time.Second)
			io.WriteString(conn, "more")
		}
		<-t.Context().Done()
	}
	l.target("a.test:80", upgrade("HTTP/1.1 200 OK\r\n\r\n", func(conn net.Conn, _ *bufio.Reader) { slow(conn) }))
	l.target("out.test:443", slow)
	l.target("mute.test:443", func(conn net.Conn) { io.Copy(io.Discard, conn); <-t.Context().Done() })
	for _, address := range []string{"a.test:80", "out.test:443", "mute.test:443"} {
		b := l.tunnel(address)
		b.say("GET / HTTP/1.1\r\n\r\n")
		if address == "a.test:80" {
			b.expect("HTTP/1.1 200 OK\r\n\r\n")
		}
		start := time.Now()
		closeWrite(b.raw)
		want := leftTimeout
		if address != "mute.test:443" {
			b.expect("moremoremore")
			want += 3 * (leftTimeout - time.Second)
		}
		b.end()
		if got := time.Since(start); got != want {
			t.Errorf("%s: it was cut after %v", address, got)
		}
	}
	if r := l.ended(1); r.outcome != "client-closed" {
		t.Errorf("got %s", r.outcome)
	}
}

// A target that does not open is given up, unless the project closes before: that is
// no fault of the target.
func TestTargetThatNeverOpens(t *testing.T) { synctest.Test(t, testTargetThatNeverOpens) }

func testTargetThatNeverOpens(t *testing.T) {
	l := newStillLab(t)
	nobody := l.listen().Addr().String()
	l.names["plain.test:80"], l.names["tunnel.test:443"] = nobody, nobody
	l.target("tls.test:443", func(conn net.Conn) { io.Copy(io.Discard, conn) })
	start := time.Now()
	for _, say := range []string{"GET http://plain.test/ HTTP/1.1\r\n\r\n", "CONNECT tunnel.test:443 HTTP/1.1\r\n\r\n"} {
		b := l.browser()
		b.say(say)
		b.expect("HTTP/1.1 502 Bad Gateway\r\n")
		b.Close()
	}
	secure := func() *tls.Conn {
		return tls.Client(l.tunnel("tls.test:443").raw, &tls.Config{InsecureSkipVerify: true})
	}
	if err := secure().Handshake(); err == nil {
		t.Error("the browser is not told")
	}
	if got := time.Since(start); got != 3*openTimeout {
		t.Errorf("they were given up after %v", got)
	}
	want := []string{"unreachable plain.test", "unreachable tunnel.test", "unreachable tls.test"}
	check := func() {
		t.Helper()
		synctest.Wait()
		l.mu.Lock()
		defer l.mu.Unlock()
		if len(l.reports) != 3 || len(l.unsent) != 3 {
			t.Fatalf("got %q, %q", l.reports, l.unsent)
		}
		for i, report := range l.reports {
			if !strings.HasPrefix(report, want[i]) {
				t.Errorf("got %q", report)
			}
		}
		if !strings.HasPrefix(l.unsent[2], `https://tls.test:443 "CONNECT tls.test:443`) {
			t.Errorf("got %q", l.unsent[2])
		}
	}
	check()
	l.browser().say("GET http://plain.test/ HTTP/1.1\r\n\r\n")
	l.browser().say("CONNECT tunnel.test:443 HTTP/1.1\r\n\r\n")
	go secure().Handshake()
	synctest.Wait()
	l.cancel(errors.New("the project closes"))
	check()
}

// A target may refuse a request in the middle: what it said before still comes.
func TestAnswerToACutUpload(t *testing.T) { synctest.Test(t, testAnswerToACutUpload) }

func testAnswerToACutUpload(t *testing.T) {
	l := newStillLab(t)
	const answer = "HTTP/1.1 413 Too Large\r\nContent-Length: 0\r\n\r\n"
	l.target("a.test:80", func(conn net.Conn) {
		hear(bufio.NewReader(conn), "12345")
		conn.(*duplex).Conn.Close() // it reads no more
		time.Sleep(time.Second)
		io.WriteString(conn, answer)
	})
	b := l.browser()
	b.say("POST http://a.test/ HTTP/1.1\r\nContent-Length: 100\r\n\r\n12345")
	synctest.Wait()
	b.say("67890")
	b.expect(answer)
	b.end()
}

// Each piece is in the record before its peer gets it, so that a daemon that dies has
// let nothing through that is not in the file.
func TestRecordedFirst(t *testing.T) { synctest.Test(t, testRecordedFirst) }

func testRecordedFirst(t *testing.T) {
	l := newStillLab(t)
	const recording = time.Hour
	l.recording.Store(int64(recording))
	pass := func(from io.Writer, to io.Reader, text string) {
		t.Helper()
		start := time.Now()
		io.WriteString(from, text)
		got := make([]byte, len(text))
		if _, err := io.ReadFull(to, got); string(got) != text || time.Since(start) != recording {
			t.Errorf("got %q, %v after %v", got, err, time.Since(start))
		}
	}
	conns := make(chan net.Conn, 1)
	l.target("a.test:80", func(conn net.Conn) { conns <- conn; <-t.Context().Done() })
	b := l.tunnel("a.test:80")
	target := <-conns
	for _, text := range []string{"POST / HTTP/1.1\r\nContent-Length: 6\r\n\r\n", "one", "two"} {
		pass(b, target, text)
	}
	for _, text := range []string{"HTTP/1.1 100 Continue\r\n\r\n", "HTTP/1.1 200 OK\r\nContent-Length: 6\r\n\r\n", "one", "two"} {
		pass(target, b.r, text)
	}
	pass(b, target, askWebSocket)
	pass(target, b.r, acceptWebSocket)
	pass(b, target, string(frame(0x81, true, "hello")))
	pass(target, b.r, string(frame(0x81, false, "hello")))

	streams := make(chan *engine.Stream, 1)
	l.serveStreams(0, func(_ *engine.Session, st *engine.Stream, _ engine.StreamHead) { streams <- st; <-st.Cut() })
	s := l.session()
	start := time.Now()
	near := openStream(t, s, false, asking("POST", "/"))
	near.SetReadDeadline(time.Time{})
	far := <-streams
	if got := time.Since(start); got != recording {
		t.Errorf("the stream started after %v", got)
	}
	pass(near, far, "one")
	start = time.Now()
	far.WriteHead(fields(":status", "200"), false)
	near.ReadHead()
	if got := time.Since(start); got != recording {
		t.Errorf("the answer came after %v", got)
	}
	pass(far, near, "one")

	// The order is that of the browser, however long each record takes.
	l.recording.Store(int64(2 * recording))
	openStream(t, s, false, asking("POST", "/slow"))
	synctest.Wait()
	l.recording.Store(int64(recording))
	openStream(t, s, false, asking("POST", "/fast"))
	if first, second := <-streams, <-streams; first.ID() > second.ID() {
		t.Error("the target got the second stream first")
	}
	l.recording.Store(0)
}
