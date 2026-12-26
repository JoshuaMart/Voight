package proxy

import (
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"time"
)

// A peeked is a connection whose first bytes were looked at. They are read again.
type peeked struct {
	net.Conn
	first []byte
}

func (c *peeked) Read(p []byte) (int, error) {
	if len(c.first) > 0 {
		n := copy(p, c.first)
		c.first = c.first[n:]
		return n, nil
	}
	return c.Conn.Read(p)
}

// CloseWrite closes one way.
func (c *peeked) CloseWrite() error { return closeWrite(c.Conn) }

// peek waits for some bytes, unless some are there.
func (c *peeked) peek() error {
	if len(c.first) > 0 {
		return nil
	}
	buf := make([]byte, 4<<10)
	n, err := c.Conn.Read(buf)
	c.first = buf[:n]
	if n > 0 {
		return nil
	}
	return err
}

func closeWrite(conn net.Conn) error {
	if half, ok := conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return conn.Close()
}

// past interrupts the reads in progress.
var past = time.Unix(1, 0)

// whoStarts waits for the first bytes of a tunnel, and tells whether they come
// from the target, as in the protocols where the server speaks first. It fails
// when a side closes before.
func whoStarts(browser, target *peeked) (server bool, err error) {
	type first struct {
		conn *peeked
		err  error
	}
	starts := make(chan first, 2)
	for _, conn := range []*peeked{browser, target} {
		go func() { starts <- first{conn, conn.peek()} }()
	}
	one := <-starts
	other := target
	if one.conn == target {
		other = browser
	}
	other.SetReadDeadline(past)
	<-starts // whatever it saw is seen again by the next read
	other.SetReadDeadline(time.Time{})
	return one.conn == target, one.err
}

var errHello = errors.New("the hello is read")

// A listening only hears: what TLS would answer to a hello goes nowhere.
type listening struct {
	*peeked
	heard []byte
}

func (l *listening) Read(p []byte) (int, error) {
	n, err := l.peeked.Read(p)
	l.heard = append(l.heard, p[:n]...)
	return n, err
}

func (*listening) Write(p []byte) (int, error) { return len(p), nil }

// readHello reads what the browser asks for when it starts TLS, without
// answering. The bytes stay to be read. It returns nil when this is not TLS.
func readHello(conn *peeked) *tls.ClientHelloInfo {
	var hello *tls.ClientHelloInfo
	l := &listening{peeked: conn}
	tls.Server(l, &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		hello = h
		return nil, errHello
	}}).Handshake()
	conn.first = append(l.heard, conn.first...)
	return hello
}

// identify tells what a tunnel carries: TLS with the hello of the browser, or HTTP
// without one. unread is why Voight cannot read it, if so. It fails when a side closes
// before it says anything.
func identify(browser, target *peeked) (hello *tls.ClientHelloInfo, unread string, err error) {
	server, err := whoStarts(browser, target)
	if err != nil {
		return nil, "", err
	}
	if server && !(startsWithSettings(target.first) && startsHTTP2(browser)) {
		return nil, "the server speaks first: this is not HTTP", nil
	}
	if browser.first[0] != 0x16 {
		if looksLikeHTTP(browser.first) {
			return nil, "", nil
		}
		return nil, "neither TLS nor HTTP", nil
	}
	hello = readHello(browser)
	switch {
	case hello == nil:
		return nil, "neither TLS nor HTTP", nil
	case len(hello.SupportedProtos) > 0 && len(spoken(hello.SupportedProtos)) == 0:
		return nil, "it only speaks " + strings.Join(hello.SupportedProtos, ", "), nil
	}
	return hello, "", nil
}

// relay passes the bytes both ways without looking at them, until both sides
// have closed theirs.
func relay(browser, target net.Conn) {
	var left atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		pass(browser, target, &left)
	}()
	pass(target, browser, &left)
	<-done
}

// pass copies one way. At the end, it closes that way, and the other one lasts
// for as long as it is used.
func pass(to, from net.Conn, left *atomic.Bool) {
	err := each(from, func(p []byte) error {
		if left.Load() {
			from.SetReadDeadline(time.Now().Add(leftTimeout))
		}
		_, err := to.Write(p)
		return err
	})
	if errors.Is(err, io.EOF) {
		left.Store(true)
		to.SetReadDeadline(time.Now().Add(leftTimeout))
		closeWrite(to)
		return
	}
	to.Close()
	from.Close()
}

// each gives to do all that comes from a reader, until one of them fails. It holds
// little while nothing comes: thousands of tunnels may be idle.
func each(from io.Reader, do func([]byte) error) error {
	small := make([]byte, 2<<10)
	var large *[32 << 10]byte
	defer func() {
		if large != nil {
			buffers.Put(large)
		}
	}()
	for buf := small; ; {
		n, err := from.Read(buf)
		if n > 0 {
			if err := do(buf[:n]); err != nil {
				return err
			}
		}
		if err != nil {
			return err
		}
		if large == nil && n == len(buf) {
			large = buffers.Get().(*[32 << 10]byte)
			buf = large[:]
		} else if large != nil && n < len(small) {
			buffers.Put(large)
			large, buf = nil, small
		}
	}
}

// looksLikeHTTP tells a request from the first words of another protocol, which
// may start with a letter too.
func looksLikeHTTP(first []byte) bool {
	first = bytes.TrimLeft(first, "\r\n")
	line, _, _ := bytes.Cut(first, []byte("\n"))
	method, rest, found := bytes.Cut(line, []byte(" "))
	for _, b := range method {
		if b <= ' ' || b >= 0x7f || bytes.IndexByte([]byte(`"(),/:;<=>?@[\]{}`), b) >= 0 {
			return false
		}
	}
	if !found || len(rest) == 0 {
		return len(line) == len(first) // the rest of the line is on its way
	}
	return bytes.IndexByte([]byte("/*hH"), rest[0]) >= 0 || bytes.Contains(rest, []byte(" HTTP/"))
}
