package proxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// A client is a connection of the browser. Its goroutine reads the requests and
// passes them on; that of its upstream passes the responses back.
type client struct {
	proxy *Proxy
	wire  net.Conn // as accepted
	conn  net.Conn // the same, or what TLS reads in it
	in    *engine.RequestReader
	up    *upstream // where the last request went, if any
	// tunneled is a connection for one target, that of its CONNECT.
	tunneled bool
	// switching is a request whose answer may change the protocol.
	switching *exchange
}

// serve reads the first request, which says what the connection is for.
func (c *client) serve() {
	c.wire.SetReadDeadline(time.Now().Add(firstTimeout))
	for {
		req, err := c.in.ReadRequest()
		if c.up == nil {
			c.wire.SetReadDeadline(time.Time{})
		}
		if err != nil {
			c.readFailed(err)
			return
		}
		if req.Head.Method.String() == "CONNECT" {
			if c.settle() {
				c.connect(req.Head)
			}
			return
		}
		to, head, err := direct(req.Head)
		if err != nil {
			if c.settle() {
				c.refuse(400, "Bad Request", err.Error())
			}
			return
		}
		if c.up == nil || c.up.to != to {
			// One target at a time: the answers of the last one come first.
			if !c.settle() || !c.open(to, req.Head) {
				return
			}
		}
		if !c.forward(req, head) {
			return
		}
	}
}

// settle waits for the answers in progress and leaves the target. It reports
// whether the browser is still served: a target that ends takes it along.
func (c *client) settle() bool {
	if c.up == nil {
		return true
	}
	if !c.up.idle() {
		c.finish("", "")
		return false
	}
	c.up.leave(string(engine.OutcomeClosed), "")
	c.up = nil
	c.conn.SetReadDeadline(time.Time{})
	return true
}

// A target is where a request goes.
type target struct {
	scheme, host string
	port         int
}

func (t target) engine() engine.Target {
	return engine.Target{Scheme: t.scheme, Host: t.host, Port: t.port}
}

// direct reads where a request sent to a proxy goes, and writes its head as the
// target expects it: only the path in the request line, and without what was for
// the proxy.
func direct(req *engine.Request) (to target, head []byte, err error) {
	url := req.Target.String()
	const scheme = "http://"
	if len(url) < len(scheme) || !strings.EqualFold(url[:len(scheme)], scheme) {
		return to, nil, errors.New("this is the proxy of Voight, not a web server: give its address to a browser as an HTTP proxy")
	}
	rest := url[len(scheme):]
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	authority, path := rest[:end], rest[end:]
	authority = authority[strings.LastIndexByte(authority, '@')+1:]
	if to.host, to.port, err = splitAuthority(authority, 80); err != nil {
		return to, nil, err
	}
	to.scheme = engine.SchemeHTTP
	switch {
	case path == "" && req.Method.String() == "OPTIONS":
		path = "*"
	case !strings.HasPrefix(path, "/"):
		path = "/" + path
	}
	patch := req.Patch().Replace(req.Target, []byte(path))
	for _, name := range []string{"Proxy-Connection", "Proxy-Authorization"} {
		for _, h := range req.Lookup(name) {
			patch.Replace(h.Line, nil)
		}
	}
	head, err = patch.Bytes()
	return to, head, err
}

func splitAuthority(authority string, port int) (string, int, error) {
	host := authority
	if i := strings.LastIndexByte(authority, ':'); i > strings.LastIndexByte(authority, ']') {
		n, err := strconv.ParseUint(authority[i+1:], 10, 16)
		if err != nil && i+1 < len(authority) || err == nil && n == 0 {
			return "", 0, fmt.Errorf("%q has no valid port", authority)
		}
		if err == nil {
			port = int(n)
		}
		host = authority[:i]
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if host == "" || strings.ContainsAny(host, " /\\?#@[]\x00") {
		return "", 0, fmt.Errorf("%q is not a host", authority)
	}
	return host, port, nil
}

// refuse answers in the name of Voight, which is what a proxy does when there is
// no target to answer.
func (c *client) refuse(status int, reason, message string) {
	body := "Voight: " + message + "\n"
	fmt.Fprintf(c.conn, "HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", status, reason, len(body), body)
	c.linger()
}

// linger lets the browser read the last bytes: closing at once, with some of its
// own bytes unread, would destroy them.
func (c *client) linger() {
	c.wire.SetDeadline(time.Now().Add(lingerTimeout))
	closeWrite(c.conn)
	if c.conn != c.wire {
		closeWrite(c.wire)
	}
	buf := buffers.Get().(*[32 << 10]byte)
	defer buffers.Put(buf)
	for {
		if _, err := c.wire.Read(buf[:]); err != nil {
			return
		}
	}
}

// open connects to the target of a plain request.
func (c *client) open(to target, req *engine.Request) bool {
	route, err := c.proxy.backend.Route(to.host)
	if err != nil {
		c.refuse(503, "Service Unavailable", err.Error())
		return false
	}
	if route.OutOfScope {
		c.proxy.backend.Report(ReportOutOfScope, to.host, "")
	}
	ctx, cancel := context.WithTimeout(route.Context, openTimeout)
	defer cancel()
	conn, err := engine.Dial(ctx, c.proxy.backend.Dial, to.engine())
	if err != nil {
		c.unreachable(route, Connection{Scheme: to.scheme, Host: to.host, Port: to.port}, req.Raw, err)
		route.Release()
		c.refuse(502, "Bad Gateway", why(err))
		return false
	}
	c.start(to, to.engine(), route, conn, Connection{Scheme: to.scheme, Host: to.host, Port: to.port, Info: conn.Info()})
	return true
}

func why(err error) string { return strings.TrimPrefix(err.Error(), "engine: ") }

// unreachable tells of a target that did not open. A project that closes is not
// its fault.
func (c *client) unreachable(route *Route, to Connection, request []byte, err error) {
	if cause := context.Cause(route.Context); cause != nil {
		return
	}
	if !route.OutOfScope {
		route.Unsent(to, request, why(err))
	}
	c.proxy.backend.Report(ReportUnreachable, to.Host, why(err))
}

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
	server, err := whoStarts(browser, far)
	if err != nil {
		return // a connection opened in advance, and not used
	}
	unread := func(why string) {
		backend.Report(ReportUnreadable, host, why)
		relay(browser, far)
	}
	if server && !(startsWithSettings(far.first) && startsHTTP2(browser)) {
		unread("the server speaks first: this is not HTTP")
		return
	}
	var hello *tls.ClientHelloInfo
	switch first := browser.first[0]; {
	case first == 0x16:
		if hello = readHello(browser); hello == nil {
			unread("neither TLS nor HTTP")
			return
		}
		if len(hello.SupportedProtos) > 0 && len(spoken(hello.SupportedProtos)) == 0 {
			unread("it only speaks " + strings.Join(hello.SupportedProtos, ", "))
			return
		}
	case looksLikeHTTP(browser.first):
		to.scheme = engine.SchemeHTTP // what browsers do for ws://
	default:
		unread("neither TLS nor HTTP")
		return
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

// start puts a target behind the client.
func (c *client) start(to target, destination engine.Target, route *Route, conn *engine.Conn, opened Connection) {
	up := &upstream{proxy: c.proxy, browser: c.conn, to: to, destination: destination, opened: opened, route: route, conn: conn, record: nothing{}, done: make(chan struct{})}
	up.changed.L = &up.mu
	if route.OutOfScope {
		route.Rules = func() *Ruleset { return nil }
	} else {
		up.record = route.Open(opened)
	}
	c.up = up
	wire := c.wire
	up.stop = context.AfterFunc(route.Context, func() {
		up.end(string(engine.OutcomeCancelled), context.Cause(route.Context).Error())
		wire.Close()
	})
	go up.responses()
}

// forward passes a request on. head is the one for the target. It reports whether
// another request may follow.
func (c *client) forward(req *engine.RequestStream, head []byte) bool {
	up := c.up
	if x := c.switching; x != nil {
		c.switching = nil
		if up.verdict(x) { // this was no request
			c.tunnel(io.MultiReader(bytes.NewReader(req.Head.Raw), req, c.in))
			return false
		}
	}
	raw := req.Head.Raw
	sent := req.Head
	if !bytes.Equal(head, raw) {
		sent = parseHead(head, sent)
	}
	from := head
	x := &exchange{asked: asked{up.to.host, sent.Method.String(), pathOf(sent)}}
	x.switches = x.method == "CONNECT" || len(sent.Lookup("Upgrade")) > 0
	buf := buffers.Get().(*[32 << 10]byte)
	defer buffers.Put(buf)

	var notes []string
	first, body := up.route.Rules().matching(onRequest, x.asked, &sent.Message, 0)
	pause := up.route.pause(x.asked)
	data := head
	var problem error
	give := func() {}
	if (len(body) > 0 || pause != nil) && sent.Framing != engine.FramingNone {
		var held []byte
		held, problem = c.hold(req, up)
		size := cap(held)
		give = sync.OnceFunc(func() { c.proxy.held.give(size) })
		defer give()
		data = append(slices.Clip(head), held...)
	} else {
		body = nil
		data = append(slices.Clip(head), c.ready(req)...)
	}
	whole := req.Complete()
	came := data[len(head):]
	switch {
	case len(body) > 0 && problem == nil:
		var changed []byte
		if changed, notes = applyBody(body, data, "", false); !bytes.Equal(changed, data) {
			data, head = changed, headOf(changed)
		}
	case problem != nil:
		for i := range body {
			notes = append(notes, body[i].noteFailed(problem))
		}
	}
	if changed, more := applyHead(first, head, false); len(more) > 0 {
		notes = append(notes, more...)
		if !bytes.Equal(changed, head) {
			data = append(slices.Clip(changed), data[len(head):]...)
			head = changed
		}
	}
	c.proxy.tell(up.to.host, notes)
	done := func(int64, string) {}
	switch {
	case pause != nil && problem != nil:
		notes = append(notes, noteNotHeld(problem))
	case pause != nil:
		since := time.Now()
		released, left := c.pause(pause, Paused{Scheme: up.to.scheme, Host: up.to.host, Port: up.to.port, Request: data})
		done = released.Done
		if left {
			done(0, errBrowserLeft.Error())
			if up.route.Context.Err() == nil && c.proxy.ctx.Err() == nil {
				up.route.Unsent(up.opened, data, errBrowserLeft.Error())
			}
			c.finish(string(engine.OutcomeClosed), "")
			return false
		}
		changed := released.Request != nil && !bytes.Equal(released.Request, data)
		if changed {
			data, head = released.Request, headOf(released.Request)
		}
		notes = append(notes, noteHeld(since, changed))
		if up.spent() {
			if err := c.reopen(data); err != nil {
				done(0, why(err))
				return false
			}
			up = c.up
		}
	}
	var original []byte
	switch {
	case !bytes.Equal(data[len(head):], came):
		original = append(slices.Clip(raw), came...)
	case !bytes.Equal(head, from):
		original = raw
	}
	if !bytes.Equal(head, from) {
		sent = parseHead(head, sent)
	}

	if !up.push(x) {
		done(0, "the target closed the connection")
		c.finish("", "")
		return false
	}
	up.record.Request(sent, data, original, notes)
	done(up.record.Exchange(), "")
	_, err := up.conn.Write(data)
	give() // the rest may take hours
	for err == nil && !whole {
		var n int
		var failure error
		n, failure = req.Read(buf[:])
		if n > 0 {
			up.record.Sending(buf[:n])
			_, err = up.conn.Write(buf[:n])
		}
		if whole = req.Complete(); failure != nil && !whole {
			up.record.Sent(false)
			c.readFailed(failure)
			return false
		}
	}
	up.record.Sent(err == nil)
	if err != nil {
		// The target closed, maybe after an answer that is on its way.
		up.hurry(lingerTimeout)
		<-up.done
		c.finish(outcomeOf(err), "the request could not be sent whole: "+err.Error())
		return false
	}
	if x.switches {
		// The next bytes say whether the browser is still there: they are read, and
		// wait for the answer.
		c.switching = x
	}
	return true
}

// headOf is the head of a whole request.
func headOf(request []byte) []byte {
	parsed, _ := engine.ParseRequest(request)
	return request[:len(request)-len(parsed.Body.Bytes)]
}

// parseHead reads a head alone: its body follows elsewhere.
func parseHead(head []byte, other *engine.Request) *engine.Request {
	s, err := engine.NewRequestReader(bytes.NewReader(head)).ReadRequest()
	if err != nil {
		return other // a rule made it too large, or left no end
	}
	return s.Head
}

// pathOf is the target of a request as the history shows it.
func pathOf(req *engine.Request) string { return req.Target.String() }

// ready returns the bytes of the body that already came.
func (c *client) ready(req *engine.RequestStream) []byte {
	var body []byte
	for !req.Complete() && len(c.in.Buffered()) > 0 {
		part := make([]byte, len(c.in.Buffered()))
		n, err := req.Read(part)
		if body = append(body, part[:n]...); err != nil {
			break
		}
	}
	return body
}

// hold reads a body whole, for a rule. It returns what came with the reason when
// it cannot: the rest goes on without the rule.
func (c *client) hold(req *engine.RequestStream, up *upstream) ([]byte, error) {
	c.conn.SetReadDeadline(time.Now().Add(ruleTimeout))
	held, err := hold(req, req.Complete, &c.proxy.held)
	c.conn.SetReadDeadline(time.Time{})
	if up.interrupts() {
		c.conn.SetReadDeadline(past) // the one just removed
	}
	return held, err
}

// hold reads a body until its end, within the limits of the rules.
func hold(body io.Reader, complete func() bool, held *budget) ([]byte, error) {
	var all []byte
	buf := buffers.Get().(*[32 << 10]byte)
	defer buffers.Put(buf)
	for !complete() {
		if len(all) > maxRuleBody {
			return all, fmt.Errorf("the body is larger than %d MB", maxRuleBody>>20)
		}
		n, err := body.Read(buf[:])
		if n > 0 {
			before := cap(all)
			all = append(all, buf[:n]...)
			if grown := cap(all) - before; grown > 0 && !held.take(grown) {
				held.left.Add(-int64(grown)) // given back with the rest
				return all, errors.New("too many bodies wait for a rule already")
			}
		}
		if err != nil && !complete() {
			if isTimeout(err) {
				err = fmt.Errorf("the body did not end within %v", ruleTimeout)
			}
			return all, err
		}
	}
	return all, nil
}

func isTimeout(err error) bool {
	var timeout net.Error
	return errors.As(err, &timeout) && timeout.Timeout()
}

// readFailed ends the connection when no request can be read any more: the
// browser left, the target did, or what comes is not HTTP.
func (c *client) readFailed(err error) {
	up := c.up
	switch {
	case up == nil && errors.Is(err, engine.ErrHeadTooLarge):
		c.refuse(431, "Request Header Fields Too Large", "the head of this request is too large to know where it goes")
	case up == nil:
	case up.inTunnel():
		c.tunnel(c.in)
	case errors.Is(err, engine.ErrHeadTooLarge) && !c.tunneled:
		if c.settle() {
			c.readFailed(err)
		}
	case errors.Is(err, engine.ErrHeadTooLarge):
		c.tunnel(c.in) // it passes unread
	case up.interrupts():
		c.finish("", "")
	case errors.Is(err, io.EOF):
		if left := slices.Clone(c.in.Buffered()); len(bytes.TrimLeft(left, "\r\n")) > 0 {
			c.last(left)
		}
		c.leave()
	case errors.Is(err, io.ErrUnexpectedEOF):
		c.leave()
	default:
		c.finish(outcomeClientClosed, err.Error())
	}
}

// last passes on a head that has no end, before the browser is gone.
func (c *client) last(data []byte) {
	req, _ := engine.ParseRequest(data)
	x := &exchange{asked: asked{c.up.to.host, req.Method.String(), pathOf(req)}}
	if !c.tunneled || !c.up.push(x) {
		return // meant for the proxy, or too late
	}
	c.up.record.Request(req, data, nil, nil)
	c.up.conn.Write(data)
	c.up.record.Sent(false)
}

// leave tells the target that the browser has closed its side, and waits for the
// answers that are still due.
func (c *client) leave() {
	if c.up.due() {
		c.up.record.Left() // before the target knows, and answers
		c.up.hurry(leftTimeout)
		c.up.conn.CloseWrite()
		<-c.up.done
		c.finish(outcomeClientClosed, "")
		return
	}
	c.finish(string(engine.OutcomeClosed), "")
}

// finish closes both sides. outcome is that of the exchanges in progress, unless
// something ended them before.
func (c *client) finish(outcome, reason string) {
	up := c.up
	c.up = nil
	up.leave(outcome, reason)
	if up.wasReset() {
		c.reset()
		return
	}
	c.linger()
}

// reset closes the connection of the browser as the target closed its own.
func (c *client) reset() {
	wire := c.wire
	if p, ok := wire.(*peeked); ok {
		wire = p.Conn
	}
	if tcp, ok := wire.(*net.TCPConn); ok {
		tcp.SetLinger(0)
	}
	wire.Close()
}

// tunnel passes on what the browser sends once the connection carries another
// protocol, or what cannot be read as a request.
func (c *client) tunnel(from io.Reader) {
	up := c.up
	c.conn.SetReadDeadline(time.Time{})
	if up.isOver() {
		c.conn.SetReadDeadline(past) // the one just removed
	}
	messages := up.messagesOut()
	err := each(from, func(p []byte) error {
		if messages != nil {
			messages.feed(p)
		} else {
			up.record.Sending(p)
		}
		_, err := up.conn.Write(p)
		if err != nil {
			up.hurry(lingerTimeout)
			<-up.done
		}
		return err
	})
	if messages != nil {
		messages.close() // before the record does
	}
	switch {
	case up.isOver():
		c.finish(outcomeOf(err), "")
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		c.leave()
	default:
		c.finish(outcomeClientClosed, err.Error())
	}
}
