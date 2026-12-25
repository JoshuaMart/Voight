package engine_test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// A scriptedConn delivers bytes in pieces, then the end of the connection. It
// accepts every write.
type scriptedConn struct {
	net.Conn
	data  []byte
	piece int
}

func (c *scriptedConn) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p[:min(len(p), c.piece)], c.data)
	c.data = c.data[n:]
	return n, nil
}

func (c *scriptedConn) Write(p []byte) (int, error) { return len(p), nil }
func (c *scriptedConn) Close() error                { return nil }
func (c *scriptedConn) LocalAddr() net.Addr         { return &net.TCPAddr{} }
func (c *scriptedConn) RemoteAddr() net.Addr        { return &net.TCPAddr{} }

func openScripted(t *testing.T, data []byte, piece int) *engine.Conn {
	t.Helper()
	dial := func(context.Context, string, string) (net.Conn, error) {
		return &scriptedConn{data: data, piece: piece}, nil
	}
	conn, err := engine.Dial(context.Background(), dial, engine.Target{Scheme: "http", Host: "lab.test"})
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func readAll(r io.Reader, size int) ([]byte, error) {
	var all []byte
	buf := make([]byte, size)
	for {
		n, err := r.Read(buf)
		all = append(all, buf[:n]...)
		if err != nil {
			return all, err
		}
	}
}

func open(t *testing.T, target engine.Target) *engine.Conn {
	t.Helper()
	conn, err := engine.Dial(context.Background(), dial, target)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// The head is available before the body, and the body as it comes.
func TestConnStreams(t *testing.T) {
	next := make(chan struct{})
	p := newPeer(t, func(c *peerConn) {
		c.expect(len(get))
		c.say("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n")
		<-next
		c.say("3\r\nabc\r\n")
		<-next
		c.say("0\r\n\r\n" + ok)
		c.drain()
	})
	conn := open(t, p.target)
	if _, err := conn.Write([]byte(get + get)); err != nil {
		t.Fatal(err)
	}
	stream, err := conn.ReadResponse()
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "framing", stream.Head.Framing, engine.FramingChunked)
	equal(t, "method", stream.Method(), "GET")
	if _, err := conn.ReadResponse(); !errors.Is(err, engine.ErrUnreadBody) {
		t.Errorf("got %v, want ErrUnreadBody", err)
	}
	next <- struct{}{}
	buf := make([]byte, 8)
	if _, err := io.ReadFull(stream, buf); err != nil || string(buf) != "3\r\nabc\r\n" {
		t.Errorf("got %q, %v", buf, err)
	}
	equal(t, "complete", stream.Complete(), false)
	next <- struct{}{}
	end, err := io.ReadAll(stream)
	equal(t, "end of the body", end, "0\r\n\r\n")
	if err != nil || !stream.Complete() || stream.End().Before(stream.Head.End) {
		t.Errorf("the body did not end well: %v", err)
	}
	stream, err = conn.ReadResponse()
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(stream)
	equal(t, "second body", body, "ok")
}

// A read that times out in the middle of a head goes on from there.
func TestConnResumesAfterTimeout(t *testing.T) {
	next := make(chan struct{})
	p := newPeer(t, func(c *peerConn) {
		c.say(ok[:10])
		<-next
		c.say(ok[10:])
		c.drain()
	})
	conn := open(t, p.target)
	for len(conn.Buffered()) == 0 {
		conn.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
		if _, err := conn.ReadResponse(); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("got %v, want a timeout", err)
		}
	}
	equal(t, "buffered", conn.Buffered(), ok[:10])
	close(next)
	conn.SetReadDeadline(time.Time{})
	stream, err := conn.ReadResponse()
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(stream)
	equal(t, "body", body, "ok")
}

func TestConnTunnel(t *testing.T) {
	const connect = "CONNECT a:1 HTTP/1.1\r\nHost: a:1\r\n\r\n"
	p := newPeer(t, func(c *peerConn) {
		c.expect(len(connect))
		c.say("HTTP/1.1 200 OK\r\n\r\nhello")
		c.say(c.expect(4))
	})
	conn := open(t, p.target)
	conn.Write([]byte(connect))
	stream, err := conn.ReadResponse()
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "framing", stream.Head.Framing, engine.FramingTunnel)
	conn.Write([]byte("ping"))
	all, err := io.ReadAll(conn)
	if err != nil || string(all) != "helloping" {
		t.Errorf("got %q, %v", all, err)
	}
}

func TestConnCutBody(t *testing.T) {
	conn := openScripted(t, []byte("HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nabc"), 1)
	stream, err := conn.ReadResponse()
	if err != nil {
		t.Fatal(err)
	}
	body, err := readAll(stream, 10)
	if string(body) != "abc" || err != io.ErrUnexpectedEOF {
		t.Errorf("got %q, %v", body, err)
	}
	if _, err := conn.ReadResponse(); !errors.Is(err, engine.ErrUnreadBody) {
		t.Errorf("got %v, want ErrUnreadBody", err)
	}
}

func TestConnHeadLimit(t *testing.T) {
	conn := openScripted(t, []byte("HTTP/1.1 200 OK\r\nA: "+strings.Repeat("a", 2*engine.MaxHead)), 4096)
	if _, err := conn.ReadResponse(); !errors.Is(err, engine.ErrHeadTooLarge) {
		t.Errorf("got %v, want ErrHeadTooLarge", err)
	}
	if n := len(conn.Buffered()); n <= engine.MaxHead || n > 2*engine.MaxHead {
		t.Errorf("%d bytes buffered", n)
	}
}

// The framing follows the request each response answers, however it was written.
func TestConnFollowsRequests(t *testing.T) {
	head := strings.Replace(get, "GET", "HEAD", 1)
	conn := openScripted(t, []byte(ok+"HTTP/1.1 200 OK\r\nContent-Length: 9\r\n\r\n"+ok), 100)
	requests := "POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 9\r\n\r\nHEAD / HT" + head + get
	for i := range requests {
		conn.Write([]byte(requests[i : i+1]))
	}
	for _, want := range []string{"POST", "HEAD", "GET"} {
		stream, err := conn.ReadResponse()
		if err != nil {
			t.Fatal(err)
		}
		equal(t, "method", stream.Method(), want)
		io.Copy(io.Discard, stream)
	}
}

func TestDialErrors(t *testing.T) {
	p := newPeer(t, func(c *peerConn) { c.say("not TLS"); c.drain() })
	ctx := context.Background()
	https := p.target
	https.Scheme = engine.SchemeHTTPS
	_, err := engine.Dial(ctx, dial, https)
	var failed *engine.DialError
	if !errors.As(err, &failed) || !failed.Handshake {
		t.Errorf("got %v, want a failed handshake", err)
	}
	refused := func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("refused by policy") }
	_, err = engine.Dial(ctx, refused, p.target)
	if !errors.As(err, &failed) || failed.Handshake || failed.Err.Error() != "refused by policy" {
		t.Errorf("got %v, want the error of the dialer", err)
	}
	for _, target := range []engine.Target{{Host: "a"}, {Scheme: "ftp", Host: "a"}, {Scheme: "http"}, {Scheme: "http", Host: "a", Port: 70000}} {
		if _, err := engine.Dial(ctx, dial, target); err == nil {
			t.Errorf("target %+v was accepted", target)
		}
	}
	if _, err := engine.Dial(ctx, nil, p.target); err == nil {
		t.Error("a nil dialer was accepted")
	}
}

func TestTargetAddress(t *testing.T) {
	for want, target := range map[string]engine.Target{
		"a:80":     {Scheme: "http", Host: "a"},
		"a:443":    {Scheme: "https", Host: "a"},
		"[::1]:81": {Scheme: "http", Host: "::1", Port: 81},
	} {
		equal(t, "address", target.Address(), want)
	}
}

// A name that is not ASCII goes to the dialer and in the SNI in the form that DNS
// knows. The other names stay as typed.
func TestUnicodeHost(t *testing.T) {
	for host, want := range map[string]string{"BÜCHER.test": "xn--bcher-kva.test", "Lab.Test": "Lab.Test"} {
		client, server := net.Pipe()
		var asked string
		dial := func(_ context.Context, _, address string) (net.Conn, error) {
			asked = address
			return client, nil
		}
		names := make(chan string, 1)
		go func() {
			config := &tls.Config{GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
				names <- hello.ServerName
				return nil, errors.New("seen")
			}}
			tls.Server(server, config).Handshake()
			server.Close()
		}()
		engine.Dial(context.Background(), dial, engine.Target{Scheme: "https", Host: host})
		equal(t, "address", asked, want+":443")
		equal(t, "SNI", strings.ToLower(<-names), strings.ToLower(want))
	}
}

// A client that has said everything still reads its answer.
func TestCloseWrite(t *testing.T) {
	for _, scheme := range []string{engine.SchemeHTTP, engine.SchemeHTTPS} {
		t.Run(scheme, func(t *testing.T) {
			const get = "GET / HTTP/1.1\r\nHost: a\r\n\r\n"
			p := startPeer(t, scheme, func(c *peerConn) {
				c.drain() // until the client has closed its side
				c.say("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
			})
			conn, err := engine.Dial(t.Context(), new(net.Dialer).DialContext, p.target)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			io.WriteString(conn, get)
			if err := conn.CloseWrite(); err != nil {
				t.Fatal(err)
			}
			resp, err := conn.ReadResponse()
			if err != nil {
				t.Fatal(err)
			}
			if body, err := io.ReadAll(resp); string(body) != "ok" || err != nil {
				t.Errorf("got %q, %v", body, err)
			}
			if got := p.received(1)[0]; got != get {
				t.Errorf("got %q", got)
			}
		})
	}
}
