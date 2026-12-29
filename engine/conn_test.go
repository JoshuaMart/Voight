package engine_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"slices"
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
	if err != nil || !stream.Complete() || !stream.End().After(stream.Head.End) {
		t.Errorf("the body did not end well: %v, at %v for a head at %v", err, stream.End(), stream.Head.End)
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

// A response that comes before any request answers the first one, and the next ones
// go on in their order.
func TestConnEarlyResponse(t *testing.T) {
	conn := openScripted(t, []byte(ok+"HTTP/1.1 200 OK\r\nContent-Length: 9\r\n\r\n"+ok), 100)
	for i, want := range []string{"", "HEAD", "GET"} {
		stream, err := conn.ReadResponse()
		if err != nil {
			t.Fatal(err)
		}
		equal(t, "method", stream.Method(), want)
		io.Copy(io.Discard, stream)
		if i == 0 {
			io.WriteString(conn, get+strings.Replace(get, "GET", "HEAD", 1)+get)
		}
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
	p.received(1) // it is closed
	if failed.After != 0 {
		t.Errorf("got %v, for a failure that is no timeout", failed)
	}
	mute := newPeer(t, func(c *peerConn) { c.drain() })
	https.Port = mute.target.Port
	short, cancel := context.WithTimeout(ctx, 60*time.Millisecond)
	defer cancel()
	if _, err = engine.Dial(short, dial, https); !errors.As(err, &failed) || failed.After < 50*time.Millisecond || !strings.Contains(err.Error(), "exceeded, after ") {
		t.Errorf("got %v, want how long the handshake was waited for", err)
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

// handshake returns the address that the dialer gets, and what a connection of a
// sequence says to start TLS.
func handshake(t *testing.T, target engine.Target, protocol string) (address string, hello *tls.ClientHelloInfo) {
	t.Helper()
	client, server := net.Pipe()
	dial := func(_ context.Context, _, asked string) (net.Conn, error) {
		address = asked
		return client, nil
	}
	said := make(chan *tls.ClientHelloInfo, 1)
	go func() {
		config := &tls.Config{GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			said <- hello
			return nil, errors.New("seen")
		}}
		tls.Server(server, config).Handshake()
		server.Close()
	}()
	engine.Run(t.Context(), dial, engine.Sequence{Target: target, Connections: []engine.Connection{{Protocol: protocol}}})
	return address, <-said
}

// A name that is not ASCII goes to the dialer and in the SNI in the form that DNS
// knows. The other names stay as typed.
func TestUnicodeHost(t *testing.T) {
	for host, want := range map[string]string{"BÜCHER.test": "xn--bcher-kva.test", "Lab.Test": "Lab.Test"} {
		address, hello := handshake(t, engine.Target{Scheme: "https", Host: host}, "")
		equal(t, "address", address, want+":443")
		equal(t, "SNI", strings.ToLower(hello.ServerName), strings.ToLower(want))
	}
}

// One protocol is offered, so that the target chooses none, and old servers are
// spoken to. A configuration of the caller is used as it is.
func TestTLSOffer(t *testing.T) {
	target := engine.Target{Scheme: "https", Host: "lab.test"}
	for protocol, want := range map[string]string{"": "http/1.1", engine.ProtocolHTTP1: "http/1.1", engine.ProtocolHTTP2: "h2"} {
		_, hello := handshake(t, target, protocol)
		equal(t, "protocols", strings.Join(hello.SupportedProtos, " "), want)
		if !slices.Contains(hello.SupportedVersions, tls.VersionTLS10) {
			t.Errorf("the versions are %x", hello.SupportedVersions)
		}
		for _, suite := range tls.InsecureCipherSuites() {
			if !slices.Contains(hello.CipherSuites, suite.ID) {
				t.Errorf("%s is not offered", suite.Name)
			}
		}
	}
	target.TLS = &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2", "odd"}}
	for _, protocol := range []string{engine.ProtocolHTTP1, engine.ProtocolHTTP2} {
		_, hello := handshake(t, target, protocol)
		equal(t, "protocols of the caller", strings.Join(hello.SupportedProtos, " "), "h2 odd")
		equal(t, "SNI of the caller", hello.ServerName, "")
	}
}

// renamed changes the protocol that a target chose, in the clear in TLS 1.2, as a server
// does that chooses one whatever the client offered.
type renamed struct{ net.Conn }

func (c renamed) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	copy(p, bytes.Replace(p[:n], []byte("\x00\x03\x02h2"), []byte("\x00\x03\x02h1"), 1))
	return n, err
}

// A target without HTTP/2 says so in three ways, and none is a fault of its TLS.
func TestTargetWithoutHTTP2(t *testing.T) {
	borrowed := httptest.NewUnstartedServer(nil)
	borrowed.StartTLS()
	defer borrowed.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	for name, test := range map[string]struct {
		protocols []string
		rename    bool
		cause     string
	}{
		"chooses nothing": {nil, false, "the target does not speak HTTP/2"},
		"ends":            {[]string{"http/1.1"}, false, "the target does not speak HTTP/2: remote error: tls: no application protocol"},
		"chooses its own": {[]string{"h2"}, true, "the target does not speak HTTP/2: tls: server selected unadvertised ALPN protocol"},
	} {
		t.Run(name, func(t *testing.T) {
			dial := func(context.Context, string, string) (net.Conn, error) {
				client, err := net.Dial("tcp", listener.Addr().String())
				if err != nil {
					return nil, err
				}
				go func() {
					server, err := listener.Accept()
					if err != nil {
						return
					}
					defer server.Close()
					tls.Server(server, &tls.Config{Certificates: borrowed.TLS.Certificates, NextProtos: test.protocols, MaxVersion: tls.VersionTLS12}).Handshake()
				}()
				if test.rename {
					return renamed{client}, nil
				}
				return client, nil
			}
			_, err := engine.Run(t.Context(), dial, engine.Sequence{
				Target: engine.Target{Scheme: "https", Host: "lab.test"}, Timeout: 5 * time.Second,
				Connections: []engine.Connection{{Protocol: engine.ProtocolHTTP2, Steps: []engine.Step{engine.Close{}}}},
			})
			var failed *engine.DialError
			if !errors.As(err, &failed) || !failed.Handshake || failed.Err.Error() != test.cause {
				t.Errorf("got %v", err)
			}
		})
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

// The bound of the opening ends a dialer that waits, and nothing that comes after.
func TestOpenTimeout(t *testing.T) {
	sequence := engine.Sequence{
		Target: engine.Target{Scheme: "http", Host: "lab.test"}, Timeout: 20 * time.Second, OpenTimeout: 300 * time.Millisecond,
		Connections: []engine.Connection{{Steps: []engine.Step{engine.Send{Data: []byte("GET / HTTP/1.1\r\n\r\n")}, engine.Read{Responses: 1}}}},
	}
	start := time.Now()
	_, err := engine.Run(t.Context(), func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}, sequence)
	if took := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || took > 10*time.Second {
		t.Errorf("got %v after %s", err, took)
	}
	p := startPeer(t, engine.SchemeHTTP, func(c *peerConn) {
		c.expect(18)
		time.Sleep(600 * time.Millisecond)
		c.say("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
	})
	sequence.Target = p.target
	equal(t, "the end of a slow answer", run(t, sequence).Connections[0].Steps[1].Outcome, engine.OutcomeComplete)
}
