package proxy

import (
	"bufio"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/JoshuaMart/voight/engine"
)

// Both sides get the bytes of the other, those that no parser likes included, up to a
// head that has no end.
func TestByteForByte(t *testing.T) {
	l := newLab(t)
	asked := strings.Join([]string{
		"GET /bare HTTP/1.1\nHost: a\nhost:\tb\n\n",
		"HEAD /\x00\xff\xc3%zz HTTP/1.1\r\nX : 1\r\n folded\r\nX:\r\n\r\n",
		"POST /both HTTP/1.1\r\nContent-Length: 4\r\nTransfer-Encoding: chunked\r\n\r\n03;ext=\"1\"\r\nabc\r\n0;last\r\nTrailer : x\r\n\r\n",
		"POST /odd HTTP/1.1\r\nTransfer-Encoding : xchunked\r\nContent-Length: 2\r\n\r\nab",
		"\r\nGET /empty/line/first HTTP/1.0\r\nExpect: 100-continue\r\n\r\n",
		"GET /cut HTTP/1.1\r\nX",
	}, "")
	answered := strings.Join([]string{
		"HTTP/1.1 200\nset-cookie: a\nSet-Cookie:  a \nContent-Length: 1\n\nx",
		"HTTP/1.1 200 \xff\x00\r\nContent-Length: 5\r\n\r\n", // to a HEAD
		"HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nContent-Length: 3\r\n\r\n0001;ext\r\ny\r\n000\r\nSum : 1\r\n\r\n",
		"HTTP/1.1 304 Not Modified\r\nContent-Length: 5\r\n\r\n",
		"HTTP/1.1 204 No Content\r\nTransfer-Encoding: chunked\r\n\r\n",
		"HTTP/1.1 200 OK\r\nX",
	}, "")
	got := make(chan string, 1)
	l.target("a.test:80", func(conn net.Conn) {
		all, _ := io.ReadAll(conn)
		got <- string(all)
		io.WriteString(conn, answered)
	})
	b := l.tunnel("a.test:80")
	b.say(asked)
	closeWrite(b.raw)
	if text := next(t, got); text != asked {
		t.Errorf("the target got\n%q\nand not\n%q", text, asked)
	}
	if text, err := io.ReadAll(b.r); string(text) != answered || err != nil {
		t.Errorf("the browser got\n%q, %v\nand not\n%q", text, err, answered)
	}
	r := l.ended(1)
	if string(r.sent) != asked || string(r.received) != answered {
		t.Errorf("recorded\n%q\nand\n%q", r.sent, r.received)
	}
	if n := strings.Count(r.all(), "request "); n != 6 {
		t.Errorf("%d requests in\n%s", n, r.all())
	}
}

// In a tunnel, a head too large to be read has nowhere else to go: it passes unread.
func TestLargeHeadsPass(t *testing.T) {
	l := newLab(t)
	large := "X: " + strings.Repeat("a", engine.MaxHead+1) + "\r\n\r\nand the rest"
	l.target("a.test:80", func(conn net.Conn) {
		if got := hear(bufio.NewReader(conn), "rest"); got != "GET / HTTP/1.1\r\n"+large {
			t.Errorf("the target got %d bytes", len(got))
		}
		io.WriteString(conn, "HTTP/1.1 200 OK\r\n"+large)
	})
	b := l.tunnel("a.test:80")
	b.say("GET / HTTP/1.1\r\n" + large)
	b.expect("HTTP/1.1 200 OK\r\n" + large)
	b.end()
	b.Close()
	if r := l.ended(1); !r.hasSent("and the rest") || !r.hasReceived("and the rest") {
		t.Errorf("%d and %d bytes are recorded", len(r.sent), len(r.received))
	}
}
