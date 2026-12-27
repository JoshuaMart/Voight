package engine_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/big"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// A peer is a server on localhost that records the bytes it receives and plays
// a script on each connection. It parses nothing.
type peer struct {
	t      *testing.T
	target engine.Target
	script func(*peerConn)

	mu    sync.Mutex
	conns []*peerConn
	wg    sync.WaitGroup
}

// A peerConn is a connection seen by the peer. Its script reads and writes, and
// the connection closes when it returns.
type peerConn struct {
	net.Conn
	t        *testing.T
	tcp      *net.TCPConn
	done     chan struct{} // closed when the script is over
	mu       sync.Mutex
	received []byte
}

func newPeer(t *testing.T, script func(*peerConn)) *peer {
	return startPeer(t, engine.SchemeHTTP, script)
}

func startPeer(t *testing.T, scheme string, script func(*peerConn)) *peer {
	t.Helper()
	checkLeaks(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &peer{t: t, script: script}
	p.target = engine.Target{Scheme: scheme, Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port}
	var config *tls.Config
	if scheme == engine.SchemeHTTPS {
		config = &tls.Config{Certificates: []tls.Certificate{certificate(t)}, DynamicRecordSizingDisabled: true, NextProtos: []string{"h2", "http/1.1"}}
	}
	p.wg.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			c := &peerConn{Conn: conn, t: t, tcp: conn.(*net.TCPConn), done: make(chan struct{})}
			if config != nil {
				c.Conn = tls.Server(conn, config)
			}
			p.mu.Lock()
			p.conns = append(p.conns, c)
			p.mu.Unlock()
			p.wg.Go(func() {
				defer close(c.done)
				defer c.Close()
				p.script(c)
			})
		}
	})
	t.Cleanup(func() {
		listener.Close()
		p.mu.Lock()
		for _, c := range p.conns {
			c.tcp.Close()
		}
		p.mu.Unlock()
		p.wg.Wait()
	})
	return p
}

// received returns what each connection received, once every script is over.
func (p *peer) received(connections int) []string {
	p.t.Helper()
	var conns []*peerConn
	for deadline := time.Now().Add(10 * time.Second); len(conns) < connections && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		p.mu.Lock()
		conns = p.conns
		p.mu.Unlock()
	}
	if len(conns) != connections {
		p.t.Errorf("the peer saw %d connections, want %d", len(conns), connections)
	}
	var all []string
	for _, c := range conns {
		<-c.done
		c.mu.Lock()
		all = append(all, string(c.received))
		c.mu.Unlock()
	}
	return all
}

func (c *peerConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.mu.Lock()
	c.received = append(c.received, p[:n]...)
	c.mu.Unlock()
	return n, err
}

// drain records everything until the engine closes the connection, which it must do.
func (c *peerConn) drain() {
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.Copy(io.Discard, c); errors.Is(err, os.ErrDeadlineExceeded) {
		c.t.Error("the engine does not close the connection")
	}
}

// expect waits for n more bytes and returns them.
func (c *peerConn) expect(n int) string {
	buf := make([]byte, n)
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	got, err := io.ReadFull(c, buf)
	if err != nil {
		c.t.Errorf("the peer waited for %d bytes, got %q: %v", n, buf[:got], err)
	}
	return string(buf[:got])
}

func (c *peerConn) say(s string) {
	if _, err := io.WriteString(c.Conn, s); err != nil {
		c.t.Errorf("the peer cannot write: %v", err)
	}
}

// reset cuts the connection with a RST.
func (c *peerConn) reset() {
	c.tcp.SetLinger(0)
	c.tcp.Close()
}

// answers returns a script that waits for the request, answers, and drains.
func answers(request int, response string) func(*peerConn) {
	return func(c *peerConn) {
		c.expect(request)
		c.say(response)
		c.drain()
	}
}

var certificate = func() func(t *testing.T) tls.Certificate {
	var once sync.Once
	var cert tls.Certificate
	return func(t *testing.T) tls.Certificate {
		once.Do(func() {
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			template := &x509.Certificate{
				SerialNumber: big.NewInt(1), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
				NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
			}
			der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
			if err != nil {
				t.Fatal(err)
			}
			cert = tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
		})
		return cert
	}
}()

// checkLeaks fails the test when goroutines of the engine outlive it.
func checkLeaks(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		var stacks string
		for range 100 {
			buf := make([]byte, 1<<20)
			stacks = string(buf[:runtime.Stack(buf, true)])
			if !strings.Contains(stacks, "voight/engine.(") && !strings.Contains(stacks, "voight/engine.openAll") {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Errorf("goroutines of the engine are still running:\n%s", stacks)
	})
}

var dial = new(net.Dialer).DialContext

// run plays a sequence that must be valid and reach its target.
func run(t *testing.T, sequence engine.Sequence) *engine.Result {
	t.Helper()
	if sequence.Timeout == 0 {
		sequence.Timeout = 20 * time.Second
	}
	result, err := engine.Run(context.Background(), dial, sequence)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// one plays a sequence of one connection.
func one(t *testing.T, target engine.Target, steps ...engine.Step) *engine.ConnectionResult {
	t.Helper()
	return &run(t, engine.Sequence{Target: target, Connections: []engine.Connection{{Steps: steps}}}).Connections[0]
}

func send(data string) engine.Send { return engine.Send{Data: []byte(data)} }

func read(responses int) engine.Read { return engine.Read{Responses: responses} }

func equal(t *testing.T, what string, got, want any) {
	t.Helper()
	if g, ok := got.([]byte); ok {
		got = string(g)
	}
	if g, ok := got.(engine.Part); ok {
		got = g.String()
	}
	if got != want {
		t.Errorf("%s: got %q, want %q", what, got, want)
	}
}

func sameBytes(t *testing.T, got, want []byte) {
	t.Helper()
	if bytes.Equal(got, want) {
		return
	}
	i := 0
	for i < len(got) && i < len(want) && got[i] == want[i] {
		i++
	}
	t.Errorf("got %d bytes, want %d, first difference at offset %d", len(got), len(want), i)
}

const get = "GET / HTTP/1.1\r\nHost: lab.test\r\n\r\n"

const ok = "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"
