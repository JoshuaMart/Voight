package proxy

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// connect opens a tunnel, and reads what is in it unless it is out of scope.
func (c *client) connect(req *engine.Request) {
	host, port, err := splitAuthority(req.Target.String(), 443)
	if err != nil {
		c.refuse(400, "Bad Request", err.Error())
		return
	}
	backend := c.proxy.backend
	route, err := backend.Route(host)
	if err != nil {
		c.refuse(503, "Service Unavailable", err.Error())
		return
	}
	released := false
	defer func() {
		if !released {
			route.Release()
		}
	}()
	accepted := c.wire
	watch := context.AfterFunc(route.Context, func() { accepted.Close() })
	defer watch()

	to := target{engine.SchemeHTTPS, host, port}
	ctx, cancel := context.WithTimeout(route.Context, openTimeout)
	defer cancel()
	start := time.Now()
	wire, err := backend.Dial(ctx, "tcp", to.engine().Address())
	if err != nil {
		err = &engine.DialError{Address: to.engine().Address(), Err: err}
		c.unreachable(route, Connection{Scheme: to.scheme, Host: host, Port: port}, req.Raw, err)
		c.refuse(502, "Bad Gateway", why(err))
		return
	}
	connected := time.Now()
	defer func() {
		if !released {
			wire.Close()
		}
	}()
	watchTarget := context.AfterFunc(route.Context, func() { wire.Close() })
	defer watchTarget()
	if _, err := io.WriteString(c.conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	browser := &peeked{Conn: c.wire, first: slices.Clone(c.in.Buffered())}
	far := &peeked{Conn: wire}
	switch {
	case route.OutOfScope:
		backend.Report(ReportOutOfScope, host, "")
		relay(browser, far)
		return
	case route.Hidden:
		backend.Report(ReportHidden, host, "")
		relay(browser, far)
		return
	}
	hello, unread, err := identify(browser, far)
	switch {
	case err != nil:
		return // a connection opened in advance, and not used
	case unread != "":
		backend.Report(ReportUnreadable, host, unread)
		relay(browser, far)
		return
	case hello == nil:
		to.scheme = engine.SchemeHTTP // what browsers do for ws://
	}

	destination := to.engine()
	opened := Connection{Scheme: to.scheme, Host: host, Port: port}
	name := host
	if hello != nil {
		if hello.ServerName != "" {
			name = hello.ServerName
		}
		opened.Offered = hello.SupportedProtos
		destination.TLS = engine.TLSConfig(hello.ServerName)
		destination.TLS.NextProtos = spoken(hello.SupportedProtos)
	}
	securing, stop := context.WithTimeout(route.Context, openTimeout)
	defer stop()
	conn, err := engine.Dial(securing, func(context.Context, string, string) (net.Conn, error) { return far, nil }, destination)
	if err != nil {
		c.unreachable(route, opened, req.Raw, err)
		return
	}
	opened.Info = conn.Info()
	opened.Info.DialStart, opened.Info.Connected = start, connected
	c.wire, c.conn, c.tunneled = browser, browser, true
	version := ""
	if hello == nil && startsHTTP2(browser) {
		version = engine.ProtocolHTTP2
	}
	if hello != nil {
		version = opened.Info.TLS.NegotiatedProtocol
		check := c.proxy.verifier.start(opened.Info.TLS, name)
		secured := tls.Server(browser, c.serverConfig(name, version))
		if err := secured.HandshakeContext(securing); err != nil {
			conn.Close()
			if context.Cause(route.Context) == nil {
				backend.Report(ReportRefused, host, refusal(err))
			}
			return
		}
		state := secured.ConnectionState()
		opened.Client, opened.Certificate = &state, check.wait()
		c.conn = secured
		if version == "" { // some clients then speak HTTP/2 without asking
			after := &peeked{Conn: secured}
			secured.SetReadDeadline(time.Now().Add(prefaceTimeout))
			if startsHTTP2(after) {
				version = engine.ProtocolHTTP2
			}
			secured.SetReadDeadline(time.Time{})
			c.conn = after
		}
	}
	released = true
	watch() // what follows does it, and says why
	watchTarget()
	if version == engine.ProtocolHTTP2 {
		opened.Protocol = version
		c.relayStreams(to, route, conn, opened)
		return
	}
	c.in = engine.NewRequestReader(c.conn)
	c.start(to, again(destination), route, conn, opened)
	for {
		req, err := c.in.ReadRequest()
		if err != nil {
			c.readFailed(err)
			return
		}
		if !c.forward(req, req.Head.Raw) {
			return
		}
	}
}

// serverConfig is how the browser's side of a TLS connection is answered: with the
// protocol that the target chose, if any. It takes old clients, as the target would.
func (c *client) serverConfig(name, protocol string) *tls.Config {
	config := &tls.Config{
		GetCertificate:         func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return c.proxy.authority.Leaf(name) },
		MinVersion:             tls.VersionTLS10,
		CipherSuites:           engine.TLSConfig("").CipherSuites,
		SessionTicketsDisabled: true,
	}
	if protocol != "" {
		config.NextProtos = []string{protocol}
	}
	return config
}

func refusal(err error) string {
	if strings.Contains(err.Error(), "remote error: tls:") {
		return "it refused the certificate of Voight (" + strings.TrimPrefix(err.Error(), "remote error: tls: ") + ")"
	}
	return "it gave up while TLS started: " + err.Error()
}
