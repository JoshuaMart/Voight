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
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// A lab is a proxy with what is around it: names that lead to local servers, and
// a record of all that it tells.
type lab struct {
	t         *testing.T
	proxy     *Proxy
	address   string
	authority *Authority
	ctx       context.Context
	cancel    context.CancelCauseFunc

	mu         sync.Mutex
	names      map[string]string // "host:port" to an address
	outOfScope map[string]bool
	hidden     map[string]bool
	rules      *Ruleset
	pause      Pause
	records    []*record
	unsent     []string
	reports    []string
	routed     int
	released   int
}

// Each authority costs little, but each test needs only one.
var shared = sync.OnceValues(NewAuthority)

func newLab(t *testing.T) *lab {
	l := &lab{t: t, names: map[string]string{}, outOfScope: map[string]bool{}, hidden: map[string]bool{}, authority: must[*Authority](t)(shared())}
	l.ctx, l.cancel = context.WithCancelCause(context.Background())
	l.proxy = New(l, l.authority)
	listener := listen(t)
	l.address = listener.Addr().String()
	served := make(chan error, 1)
	go func() { served <- l.proxy.Serve(listener) }()
	t.Cleanup(func() {
		l.proxy.Close(errors.New("the test ends"))
		if err := <-served; err != nil {
			t.Errorf("serve: %v", err)
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.routed != l.released {
			t.Errorf("%d routes, %d released", l.routed, l.released)
		}
		for i, r := range l.records {
			if r.outcome == "" {
				t.Errorf("connection %d has no end", i+1)
			}
		}
		if held := l.proxy.held.left.Load(); held != maxHeld {
			t.Errorf("%d bytes are still held", maxHeld-held)
		}
		if n := l.proxy.Open(); n != 0 {
			t.Errorf("%d connections are counted", n)
		}
	})
	return l
}

func listen(t testing.TB) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	return listener
}

// target starts a server under a name. Its connections close with the function.
func (l *lab) target(name string, serve func(net.Conn)) {
	listener := listen(l.t)
	l.mu.Lock()
	l.names[name] = listener.Addr().String()
	l.mu.Unlock()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				serve(conn)
			}()
		}
	}()
}

func (l *lab) secure(name string, config *tls.Config, serve func(net.Conn)) {
	if config == nil {
		config = &tls.Config{}
	}
	other := must[*Authority](l.t)(NewAuthority())
	config.GetCertificate = func(h *tls.ClientHelloInfo) (*tls.Certificate, error) { return other.Leaf("target.test") }
	l.target(name, func(conn net.Conn) { serve(tls.Server(conn, config)) })
}

func (l *lab) Route(host string) (*Route, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if host == "closed.test" {
		return nil, errors.New("no project is open")
	}
	l.routed++
	return &Route{
		Context: l.ctx, Release: func() { l.mu.Lock(); l.released++; l.mu.Unlock() },
		OutOfScope: l.outOfScope[host], Hidden: l.hidden[host],
		Rules: func() *Ruleset { l.mu.Lock(); defer l.mu.Unlock(); return l.rules },
		Break: func(method, path string) Pause {
			l.mu.Lock()
			defer l.mu.Unlock()
			if !strings.Contains(path, "held") {
				return nil
			}
			return l.pause
		},
		Open: func(c Connection) Record {
			l.mu.Lock()
			defer l.mu.Unlock()
			r := &record{opened: c}
			l.records = append(l.records, r)
			return r
		},
		Unsent: func(c Connection, request []byte, reason string) {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.unsent = append(l.unsent, fmt.Sprintf("%s://%s:%d %q %s", c.Scheme, c.Host, c.Port, request, reason))
		},
	}, nil
}

func (l *lab) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	l.mu.Lock()
	to, ok := l.names[address]
	l.mu.Unlock()
	if !ok {
		return nil, errors.New("no such host: " + address)
	}
	return new(net.Dialer).DialContext(ctx, network, to)
}

func (l *lab) Report(kind ReportKind, host, detail string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reports = append(l.reports, strings.TrimSpace(fmt.Sprintf("%s %s %s", kind, host, detail)))
}

func (l *lab) reported() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.reports, "\n")
}

// record waits for a connection to be recorded, and for a condition on it.
func (l *lab) record(n int, ready func(*record) bool) *record {
	l.t.Helper()
	var r *record
	l.wait(func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		if len(l.records) < n {
			return false
		}
		r = l.records[n-1]
		r.mu.Lock()
		defer r.mu.Unlock()
		return ready(r)
	})
	return r
}

func (l *lab) ended(n int) *record {
	l.t.Helper()
	return l.record(n, func(r *record) bool { return r.outcome != "" })
}

func (l *lab) wait(ready func() bool) {
	l.t.Helper()
	for end := time.Now().Add(20 * time.Second); !ready(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			l.t.Fatalf("nothing came\n%s", l.reported())
		}
	}
}

// A record keeps what a connection tells, as text.
type record struct {
	opened Connection

	mu       sync.Mutex
	log      []string
	sent     []byte
	received []byte
	outcome  string
	reason   string
	streams  []*recordedStream
}

func (r *record) add(format string, args ...any) { r.log = append(r.log, fmt.Sprintf(format, args...)) }

func (r *record) all() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.log, "\n")
}

func (r *record) Request(q *engine.Request, data, original []byte, notes []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.add("request %s %s", q.Method, q.Target)
	if len(notes) > 0 {
		r.add("rules %q from %q", notes, original)
	}
	r.sent = append(r.sent, data...)
}

func (r *record) Exchange() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := int64(0)
	for _, line := range r.log {
		if strings.HasPrefix(line, "request ") {
			n++
		}
	}
	return n
}

func (r *record) Sending(data []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, data...)
}

// Sent is noted beside its request: the answer may come before, or after.
func (r *record) Sent(complete bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at := len(r.log)
	for at > 0 && !strings.HasPrefix(r.log[at-1], "request ") {
		at--
	}
	r.log = slices.Insert(r.log, at, fmt.Sprintf("sent %v", complete))
}

func (r *record) Response(p *engine.Response, data []byte, complete bool, changed []byte, notes []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.add("response %d", p.Status)
	if len(notes) > 0 {
		r.add("rules %q to %q", notes, changed)
	}
	r.received = append(r.received, data...)
	if complete {
		r.add("received")
	}
}

func (r *record) Receiving(data []byte, complete bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.received = append(r.received, data...)
	if complete {
		r.add("received")
	}
}

func (r *record) Message(outgoing bool, opcode int, data []byte, size int64, problem string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.add("message %v %d %q %s", outgoing, opcode, data, problem)
}

func (r *record) Left() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.add("left")
}

func (r *record) Close(outcome, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.outcome != "" {
		r.add("closed twice")
	}
	r.outcome, r.reason = outcome, reason
	r.add("closed %s", outcome)
}

func (r *record) hasSent(p string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return bytes.Contains(r.sent, []byte(p))
}

func (r *record) hasReceived(p string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return bytes.Contains(r.received, []byte(p))
}

// A browser is a client of the proxy that says exactly what it is told to.
type browser struct {
	net.Conn
	t   *testing.T
	raw net.Conn
	r   *bufio.Reader
}

func (l *lab) browser() *browser {
	l.t.Helper()
	conn, err := net.Dial("tcp", l.address)
	if err != nil {
		l.t.Fatal(err)
	}
	l.t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(60 * time.Second))
	return &browser{Conn: conn, t: l.t, raw: conn, r: bufio.NewReader(conn)}
}

// tunnel asks for a tunnel, and starts nothing in it.
func (l *lab) tunnel(address string) *browser {
	l.t.Helper()
	b := l.browser()
	b.say("CONNECT " + address + " HTTP/1.1\r\nHost: " + address + "\r\n\r\n")
	b.expect("HTTP/1.1 200 Connection established\r\n\r\n")
	return b
}

// secured opens a tunnel, and TLS in it.
func (l *lab) secured(address, name string, protocols ...string) *browser {
	l.t.Helper()
	b := l.tunnel(address)
	conn := tls.Client(b.raw, &tls.Config{ServerName: name, RootCAs: roots(l.authority), NextProtos: protocols})
	if err := conn.Handshake(); err != nil {
		l.t.Fatalf("handshake: %v\n%s", err, l.reported())
	}
	b.Conn, b.r = conn, bufio.NewReader(conn)
	return b
}

func (b *browser) say(s string) {
	b.t.Helper()
	if _, err := io.WriteString(b.Conn, s); err != nil {
		b.t.Fatal(err)
	}
}

func (b *browser) expect(want string) {
	b.t.Helper()
	got := make([]byte, len(want))
	n, err := io.ReadFull(b.r, got)
	if string(got[:n]) != want {
		b.t.Fatalf("got %q, %v, want %q", got[:n], err, want)
	}
}

func (b *browser) end() error {
	b.t.Helper()
	rest, err := io.ReadAll(b.r)
	if len(rest) > 0 {
		b.t.Errorf("%q is left", rest)
	}
	return err
}

// hear reads up to a text, and returns all that came.
func hear(r *bufio.Reader, until string) string {
	var b strings.Builder
	for !strings.HasSuffix(b.String(), until) {
		c, err := r.ReadByte()
		if err != nil {
			break
		}
		b.WriteByte(c)
	}
	return b.String()
}

const okay = "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"

// echo answers each request without a body with its head.
func echo(conn net.Conn) {
	r := bufio.NewReader(conn)
	for {
		head := hear(r, "\r\n\r\n")
		if !strings.HasSuffix(head, "\r\n\r\n") {
			return
		}
		fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(head), head)
	}
}

func (b *browser) expectEcho(head string) {
	b.t.Helper()
	b.expect(fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(head), head))
}

func TestPlainRequests(t *testing.T) {
	l := newLab(t)
	l.target("a.test:80", echo)
	l.target("b.test:8000", echo)
	l.target("[::1]:81", echo)
	b := l.browser()
	for _, test := range [][2]string{
		{"GET http://a.test/x?y#z HTTP/1.1\r\nhOsT:  a.test\r\nProxy-Connection: keep-alive\r\nX: \x00\xff\r\nproxy-authorization: Basic x\r\n\r\n", "GET /x?y#z HTTP/1.1\r\nhOsT:  a.test\r\nX: \x00\xff\r\n\r\n"},
		{"get HTTP://a.test HTTP/1.1\r\n\r\n", "get / HTTP/1.1\r\n\r\n"},
		{"GET http://user@a.test:80?q HTTP/1.1\r\n\r\n", "GET /?q HTTP/1.1\r\n\r\n"},
		{"OPTIONS http://a.test HTTP/1.1\r\nHost: a.test\r\n\r\n", "OPTIONS * HTTP/1.1\r\nHost: a.test\r\n\r\n"},
		{"GET http://b.test:8000/ HTTP/1.1\r\nHost: other\r\n\r\n", "GET / HTTP/1.1\r\nHost: other\r\n\r\n"},
		{"GET http://[::1]:81/v6 HTTP/1.1\r\n\r\n", "GET /v6 HTTP/1.1\r\n\r\n"},
		{"GET http://a.test/back HTTP/1.1\r\n\r\n", "GET /back HTTP/1.1\r\n\r\n"},
	} {
		b.say(test[0])
		b.expectEcho(test[1])
	}
	b.Close()
	if r := l.ended(4); r.opened.Host != "a.test" || r.opened.Scheme != "http" || r.outcome != "closed" || !r.hasSent("GET /back") {
		t.Errorf("got %+v\n%s", r.opened, r.all())
	}
	if first := l.ended(1); !first.hasSent("GET /x?y#z HTTP/1.1\r\nhOsT:  a.test\r\nX: \x00\xff\r\n\r\nget / HTTP/1.1") {
		t.Errorf("got %q", first.sent)
	}
}

// One connection to a target for each of the browser, and all its requests there
// in their order.
func TestPipelining(t *testing.T) {
	l := newLab(t)
	l.target("a.test:80", echo)
	l.target("b.test:80", echo)
	b := l.browser()
	b.say("GET http://a.test/1 HTTP/1.1\r\n\r\nGET http://a.test/2 HTTP/1.1\r\n\r\nGET http://b.test/3 HTTP/1.1\r\n\r\nGET http://a.test/4 HTTP/1.1\r\n\r\n")
	for i := range 4 {
		b.expectEcho(fmt.Sprintf("GET /%d HTTP/1.1\r\n\r\n", i+1))
	}
	b.Close()
	l.ended(3)
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.records) != 3 {
		t.Errorf("%d connections", len(l.records))
	}
}

func TestRefusals(t *testing.T) {
	l := newLab(t)
	l.target("a.test:80", echo)
	for say, want := range map[string]string{
		"GET / HTTP/1.1\r\nHost: a\r\n\r\n":                                                 "400 Bad Request",
		"GET http:/// HTTP/1.1\r\n\r\n":                                                     "400 Bad Request",
		"GET http://a:99999/ HTTP/1.1\r\n\r\n":                                              "400 Bad Request",
		"CONNECT a:0 HTTP/1.1\r\n\r\n":                                                      "400 Bad Request",
		"GET https://a.test/ HTTP/1.1\r\n\r\n":                                              "400 Bad Request",
		"GET http://nowhere.test/ HTTP/1.1\r\n\r\n":                                         "502 Bad Gateway",
		"CONNECT nowhere.test:443 HTTP/1.1\r\n\r\n":                                         "502 Bad Gateway",
		"GET http://closed.test/ HTTP/1.1\r\n\r\n":                                          "503 Service Unavailable",
		"CONNECT closed.test:443 HTTP/1.1\r\n\r\n":                                          "503 Service Unavailable",
		"GET / HTTP/1.1\r\nX: " + strings.Repeat("a", engine.MaxHead) + "\r\n\r\n":          "431 Request Header",
		"GET http://a.test/ HTTP/1.1\r\nX: " + strings.Repeat("a", engine.MaxHead) + "\r\n": "431 Request Header",
	} {
		b := l.browser()
		b.say(say)
		answer, err := io.ReadAll(b.r)
		if err != nil || !strings.HasPrefix(string(answer), "HTTP/1.1 "+want) || !strings.Contains(string(answer), "Voight: ") {
			t.Errorf("%.60q: got %q, %v", say, answer, err)
		}
	}
	// The same after a request: nothing tells where this one goes.
	l.target("b.test:80", echo)
	b := l.browser()
	b.say("GET http://b.test/ HTTP/1.1\r\n\r\n")
	b.expectEcho("GET / HTTP/1.1\r\n\r\n")
	b.say("GET http://a.test/ HTTP/1.1\r\nX: " + strings.Repeat("a", engine.MaxHead) + "\r\n")
	b.expect("HTTP/1.1 431 ")
	if r := l.ended(1); r.hasSent("aaa") {
		t.Error("a request went to the target of another")
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.unsent) != 2 || !strings.Contains(strings.Join(l.unsent, "\n"), `http://nowhere.test:80 "GET http://nowhere.test/ HTTP/1.1\r\n\r\n" `) || len(l.records) != 1 {
		t.Errorf("got %q", l.unsent)
	}
	if n := strings.Count(strings.Join(l.reports, "\n"), "unreachable nowhere.test"); n != 2 {
		t.Errorf("got %q", l.reports)
	}
}

func TestSecured(t *testing.T) {
	l := newLab(t)
	var hello atomic.Pointer[tls.ClientHelloInfo]
	config := &tls.Config{NextProtos: []string{"http/1.1"}, GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) { hello.Store(h); return nil, nil }}
	l.secure("a.test:443", config, echo)
	b := l.secured("a.test:443", "www.a.test", "h2", "http/1.1")
	const request = "GeT /%zz?\xff HTTP/1.1\r\nx-B : 1\r\nX-a:2\r\n\r\n"
	b.say(request)
	b.expectEcho(request)
	if state := b.Conn.(*tls.Conn).ConnectionState(); state.NegotiatedProtocol != "http/1.1" {
		t.Errorf("got %q", state.NegotiatedProtocol)
	}
	if h := hello.Load(); h.ServerName != "www.a.test" || strings.Join(h.SupportedProtos, ",") != "h2,http/1.1" {
		t.Errorf("the target saw %q, %q", h.ServerName, h.SupportedProtos)
	}
	b.Close()
	r := l.ended(1)
	if o := r.opened; o.Scheme != "https" || o.Host != "a.test" || o.Port != 443 || o.Client == nil || o.Info.TLS == nil || strings.Join(o.Offered, ",") != "h2,http/1.1" || o.Certificate == nil || *o.Certificate == "" || o.Info.Connected.Before(o.Info.DialStart) {
		t.Errorf("got %+v", o)
	}
	if string(r.sent) != request {
		t.Errorf("got %q", r.sent)
	}

	// An address has no name to give, and an old client no protocol.
	l.secure("127.0.0.1:443", config, echo)
	conn := tls.Client(l.tunnel("127.0.0.1:443").raw, &tls.Config{ServerName: "127.0.0.1", RootCAs: roots(l.authority)})
	if err := conn.Handshake(); err != nil {
		t.Fatal(err)
	}
	if h := hello.Load(); h.ServerName != "" || len(h.SupportedProtos) != 0 {
		t.Errorf("the target saw %q, %q", h.ServerName, h.SupportedProtos)
	}
}

func TestCertificateRefused(t *testing.T) {
	l := newLab(t)
	l.secure("a.test:443", nil, echo)
	conn := tls.Client(l.tunnel("a.test:443").raw, &tls.Config{ServerName: "a.test"})
	if err := conn.Handshake(); err == nil {
		t.Fatal("the certificate is accepted")
	}
	l.wait(func() bool {
		return strings.Contains(l.reported(), "certificate-refused a.test it refused the certificate of Voight")
	})
}

// A target that fails its side of TLS is recorded as a request that never left.
func TestSecuredTargetFails(t *testing.T) {
	l := newLab(t)
	l.target("a.test:443", func(conn net.Conn) { conn.Read(make([]byte, 100)); io.WriteString(conn, "HTTP/1.1 400 Bad\r\n\r\n") })
	conn := tls.Client(l.tunnel("a.test:443").raw, &tls.Config{ServerName: "a.test", RootCAs: roots(l.authority)})
	if err := conn.Handshake(); err == nil {
		t.Fatal("the browser is not told")
	}
	l.wait(func() bool { return strings.Contains(l.reported(), "unreachable a.test") })
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.unsent) != 1 || !strings.HasPrefix(l.unsent[0], `https://a.test:443 "CONNECT a.test:443`) {
		t.Errorf("got %q", l.unsent)
	}
}

// What is out of the scope goes through as it is, and nothing is known of it.
func TestOutOfScope(t *testing.T) {
	l := newLab(t)
	l.outOfScope["out.test"], l.hidden["bank.test"] = true, true
	l.rules = compileRules(t, Rule{On: "request", Part: "line", Action: "replace", Find: "GET", With: "PUT"})
	seen := make(chan string, 10)
	serve := func(conn net.Conn) {
		conn.(*tls.Conn).Handshake()
		text, _ := io.ReadAll(conn)
		seen <- string(text)
		io.WriteString(conn, "after the end")
	}
	l.secure("out.test:443", nil, serve)
	l.secure("bank.test:443", nil, serve)
	l.target("out.test:80", echo)
	for _, host := range []string{"out.test", "bank.test"} {
		conn := tls.Client(l.tunnel(host+":443").raw, &tls.Config{InsecureSkipVerify: true})
		if err := conn.Handshake(); err != nil {
			t.Fatal(err)
		}
		if issuer := conn.ConnectionState().PeerCertificates[0].Issuer.CommonName; issuer == l.authority.Name() {
			t.Errorf("%s: the traffic is decrypted", host)
		}
		io.WriteString(conn, "not HTTP")
		conn.CloseWrite()
		if rest, err := io.ReadAll(conn); string(rest) != "after the end" || err != nil {
			t.Errorf("%s: got %q, %v", host, rest, err)
		}
		if got := <-seen; got != "not HTTP" {
			t.Errorf("%s: got %q", host, got)
		}
	}
	b := l.browser()
	b.say("GET http://out.test/ HTTP/1.1\r\n\r\n")
	b.expectEcho("GET / HTTP/1.1\r\n\r\n")
	if got := l.reported(); got != "out-of-scope out.test\nhidden bank.test\nout-of-scope out.test" {
		t.Errorf("got %q", got)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.records)+len(l.unsent) != 0 {
		t.Errorf("something is recorded: %d, %q", len(l.records), l.unsent)
	}
}

// Another protocol goes through, and the owner knows that it was not read.
func TestUnreadable(t *testing.T) {
	l := newLab(t)
	l.target("ssh.test:22", func(conn net.Conn) {
		io.WriteString(conn, "SSH-2.0-x\r\n")
		text := hear(bufio.NewReader(conn), "\n")
		io.WriteString(conn, text)
	})
	b := l.tunnel("ssh.test:22")
	b.expect("SSH-2.0-x\r\n")
	b.say("hello\n")
	b.expect("hello\n")

	relayed := func(conn net.Conn) {
		p := make([]byte, 100)
		n, _ := conn.Read(p)
		conn.Write(p[:n])
	}
	l.target("bin.test:1", relayed)
	for _, first := range []string{"\x00\x01", "SSH-2.0-first\r\n", "\x16not tls at all"} {
		b = l.tunnel("bin.test:1")
		b.say(first)
		b.expect(first)
	}
	l.secure("other.test:443", &tls.Config{NextProtos: []string{"other"}}, func(conn net.Conn) { relayed(conn) })
	conn := tls.Client(l.tunnel("other.test:443").raw, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"other"}})
	io.WriteString(conn, "PRI")
	if err := conn.Handshake(); err != nil || conn.ConnectionState().NegotiatedProtocol != "other" {
		t.Errorf("got %v", err)
	}
	got := l.reported()
	if strings.Count(got, "unreadable") != 5 || !strings.Contains(got, "ssh.test the server speaks first") || !strings.Contains(got, "other.test it only speaks other") {
		t.Errorf("got %q", got)
	}
}

// HTTP without TLS in a tunnel, as browsers do for ws://.
func TestPlainTunnel(t *testing.T) {
	l := newLab(t)
	l.target("a.test:80", echo)
	b := l.tunnel("a.test:80")
	b.say("GET http://kept/ HTTP/1.1\r\nProxy-Connection: x\r\n\r\n")
	b.expectEcho("GET http://kept/ HTTP/1.1\r\nProxy-Connection: x\r\n\r\n")
	if r := l.record(1, func(*record) bool { return true }); r.opened.Scheme != "http" || r.opened.Port != 80 {
		t.Errorf("got %+v", r.opened)
	}
}

// Each piece goes on when it comes, once it is recorded.
func TestStreams(t *testing.T) {
	l := newLab(t)
	step := make(chan string)
	l.secure("a.test:443", nil, func(conn net.Conn) {
		r := bufio.NewReader(conn)
		hear(r, "\r\n\r\n")
		for s := range step {
			io.WriteString(conn, s)
		}
	})
	b := l.secured("a.test:443", "a.test")
	b.say("GET /events HTTP/1.1\r\n\r\n")
	for _, s := range []string{"HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n", "data: 1\n\n", "data: 2\n\n"} {
		step <- s
		b.expect(s)
		if r := l.records[0]; !r.hasReceived(s) {
			t.Errorf("%q came before it was recorded", s)
		}
	}
	close(step)
	b.end()
	if r := l.ended(1); !strings.Contains(r.all(), "response 200\nreceived\n") {
		t.Errorf("got\n%s", r.all())
	}
}

func TestExpectContinue(t *testing.T) {
	l := newLab(t)
	l.target("a.test:80", func(conn net.Conn) {
		r := bufio.NewReader(conn)
		hear(r, "\r\n\r\n")
		io.WriteString(conn, "HTTP/1.1 100 Continue\r\n\r\n")
		hear(r, "12345")
		io.WriteString(conn, okay)
	})
	b := l.browser()
	b.say("POST http://a.test/ HTTP/1.1\r\nExpect: 100-continue\r\nContent-Length: 5\r\n\r\n")
	b.expect("HTTP/1.1 100 Continue\r\n\r\n")
	b.say("12345")
	b.expect(okay)
	b.Close()
	if r := l.ended(1); !strings.Contains(r.all(), "sent true\nresponse 100\nreceived\nresponse 200\nreceived\n") {
		t.Errorf("got\n%s", r.all())
	}
}

// An answer may come before the end of the request, which goes on.
func TestEarlyAnswer(t *testing.T) {
	l := newLab(t)
	l.target("a.test:80", func(conn net.Conn) {
		r := bufio.NewReader(conn)
		hear(r, "\r\n\r\n")
		io.WriteString(conn, okay)
		hear(r, "67890")
		hear(r, "\r\n\r\n")
		io.WriteString(conn, okay)
	})
	b := l.browser()
	b.say("POST http://a.test/ HTTP/1.1\r\nContent-Length: 10\r\n\r\n12345")
	b.expect(okay)
	b.say("67890GET http://a.test/ HTTP/1.1\r\n\r\n")
	b.expect(okay)

	// The target closes after it: the browser still reads what it said.
	l.target("b.test:80", func(conn net.Conn) {
		hear(bufio.NewReader(conn), "\r\n\r\n")
		io.WriteString(conn, "HTTP/1.1 413 Too Large\r\nContent-Length: 0\r\n\r\n")
		conn.(*net.TCPConn).CloseWrite()
		io.Copy(io.Discard, conn)
	})
	b = l.browser()
	b.say("POST http://b.test/ HTTP/1.1\r\nContent-Length: 100\r\n\r\n12345")
	b.expect("HTTP/1.1 413 Too Large\r\nContent-Length: 0\r\n\r\n")
}

func TestTargetCloses(t *testing.T) {
	l := newLab(t)
	l.target("a.test:80", func(conn net.Conn) { hear(bufio.NewReader(conn), "\r\n\r\n"); io.WriteString(conn, okay) })
	b := l.browser()
	b.say("GET http://a.test/ HTTP/1.1\r\n\r\n")
	b.expect(okay)
	if err := b.end(); err != nil {
		t.Error(err)
	}
	if r := l.ended(1); r.outcome != "closed" {
		t.Errorf("got %s", r.outcome)
	}

	l.target("cut.test:80", func(conn net.Conn) {
		hear(bufio.NewReader(conn), "\r\n\r\n")
		conn.(*net.TCPConn).SetLinger(0)
	})
	b = l.browser()
	b.say("GET http://cut.test/ HTTP/1.1\r\n\r\n")
	if err := b.end(); err == nil {
		t.Error("the browser does not know that the target cut")
	}
	if r := l.ended(2); r.outcome != "reset" {
		t.Errorf("got %s", r.outcome)
	}

	// Without an answer: the browser sees the same, and nothing made up.
	l.target("mute.test:80", func(conn net.Conn) { hear(bufio.NewReader(conn), "\r\n\r\n") })
	b = l.browser()
	b.say("GET http://mute.test/ HTTP/1.1\r\n\r\n")
	b.end()
	if r := l.ended(3); r.outcome != "closed" || strings.Contains(r.all(), "response") {
		t.Errorf("got\n%s", r.all())
	}

	l.target("half.test:80", func(conn net.Conn) {
		hear(bufio.NewReader(conn), "\r\n\r\n")
		io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nhalf")
	})
	b = l.browser()
	b.say("GET http://half.test/ HTTP/1.1\r\n\r\n")
	b.expect("HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nhalf")
	b.end()
	if r := l.ended(4); r.outcome != "closed" || strings.Contains(r.all(), "received") {
		t.Errorf("got\n%s", r.all())
	}
}

func TestBrowserLeaves(t *testing.T) {
	l := newLab(t)
	gone := make(chan string, 1)
	l.target("a.test:80", func(conn net.Conn) {
		r := bufio.NewReader(conn)
		hear(r, "\r\n\r\n")
		io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\nstart")
		rest, _ := io.ReadAll(r)
		gone <- string(rest)
		io.WriteString(conn, "end")
	})
	// It closes its side only, and reads the rest.
	b := l.browser()
	b.say("GET http://a.test/ HTTP/1.1\r\n\r\n")
	b.expect("HTTP/1.1 200 OK\r\n\r\nstart")
	b.raw.(*net.TCPConn).CloseWrite()
	<-gone
	b.expect("end")
	b.end()
	if r := l.ended(1); !strings.Contains(r.all(), "\nreceived\n") {
		t.Errorf("got\n%s", r.all())
	}
	// It closes its side, and nothing comes: it is the one that ended the exchange.
	l.target("mute.test:80", func(conn net.Conn) { io.Copy(io.Discard, conn) })
	b = l.browser()
	b.say("GET http://mute.test/ HTTP/1.1\r\n\r\n")
	b.raw.(*net.TCPConn).CloseWrite()
	b.end()
	if r := l.ended(2); r.outcome != "client-closed" {
		t.Errorf("got %s, %s", r.outcome, r.reason)
	}
	// It is gone: so is the connection to the target.
	b = l.browser()
	b.say("GET http://a.test/ HTTP/1.1\r\n\r\n")
	b.expect("HTTP/1.1 200 OK\r\n\r\nstart")
	b.raw.(*net.TCPConn).SetLinger(0)
	b.Close()
	<-gone
	if r := l.ended(3); r.outcome != "client-closed" {
		t.Errorf("got %s, %s", r.outcome, r.reason)
	}
	// It is gone, and the target answers all the same, as some servers do.
	l.target("late.test:80", func(conn net.Conn) {
		io.ReadAll(conn)
		io.WriteString(conn, "HTTP/1.1 499 Gone\r\nContent-Length: 0\r\n\r\n")
	})
	b = l.browser()
	b.say("GET http://late.test/ HTTP/1.1\r\n\r\n")
	l.record(4, func(r *record) bool { return bytes.Contains(r.sent, []byte("GET / ")) })
	b.Close()
	if r := l.ended(4); !strings.Contains(r.all(), "left\nresponse 499\nreceived") {
		t.Errorf("got\n%s", r.all())
	}
	// In the middle of a request.
	b = l.browser()
	b.say("POST http://a.test/ HTTP/1.1\r\nContent-Length: 10\r\n\r\n123")
	l.record(5, func(r *record) bool { return bytes.HasSuffix(r.sent, []byte("123")) })
	b.Close()
	if r := l.ended(5); !strings.Contains(r.all(), "sent false") || r.outcome != "client-closed" && r.outcome != "closed" {
		t.Errorf("got\n%s", r.all())
	}
}

func upgrade(accept string, then func(net.Conn, *bufio.Reader)) func(net.Conn) {
	return func(conn net.Conn) {
		r := bufio.NewReader(conn)
		hear(r, "\r\n\r\n")
		io.WriteString(conn, accept)
		then(conn, r)
	}
}

const (
	askWebSocket    = "GET /ws HTTP/1.1\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n"
	acceptWebSocket = "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n"
)

func TestWebSocket(t *testing.T) {
	l := newLab(t)
	l.secure("a.test:443", nil, upgrade(acceptWebSocket+string(frame(0x81, false, "welcome")), func(conn net.Conn, r *bufio.Reader) {
		p := make([]byte, 11)
		io.ReadFull(r, p)
		conn.Write(p)
		conn.Write(frame(0x01, false, "cut here"))
		io.ReadAll(r)
	}))
	b := l.secured("a.test:443", "a.test", "http/1.1")
	b.say(askWebSocket)
	b.expect(acceptWebSocket + string(frame(0x81, false, "welcome")))
	hello := string(frame(0x81, true, "hello"))
	for i := range len(hello) { // slowly
		b.say(hello[i : i+1])
	}
	b.expect(hello + string(frame(0x01, false, "cut here")))
	r := l.records[0]
	if got := r.all(); !strings.Contains(got, `message false 1 "welcome" `) || !strings.Contains(got, `message true 1 "hello" `) || !strings.Contains(got, `message false 1 "hello" `) {
		t.Errorf("got\n%s", got)
	}
	b.say(string(frame(0x01, true, "never ended")))
	b.Close()
	if r := l.ended(1); !strings.Contains(r.all(), `message true 1 "never ended" the connection ended`) || !strings.Contains(r.all(), `message false 1 "cut here" the connection ended`) || strings.HasSuffix(r.all(), "ended before its end") {
		t.Errorf("got\n%s", r.all())
	}
	if string(r.sent) != askWebSocket || string(r.received) != acceptWebSocket {
		t.Errorf("got %q, %q", r.sent, r.received)
	}
}

func TestUpgrades(t *testing.T) {
	l := newLab(t)
	const accept = "HTTP/1.1 101 Switching Protocols\r\nUpgrade: other\r\n\r\n"
	back := func(conn net.Conn, r *bufio.Reader) {
		text := hear(r, "\n")
		io.WriteString(conn, "got "+text)
	}
	l.target("a.test:80", upgrade(accept+"banner", back))
	b := l.tunnel("a.test:80")
	b.say("GET / HTTP/1.1\r\nUpgrade: other\r\n\r\n")
	b.expect(accept + "banner")
	b.say("raw\n")
	b.expect("got raw\n")
	b.end()
	if r := l.ended(1); !r.hasSent("\r\n\r\nraw\n") || !r.hasReceived("bannergot raw\n") {
		t.Errorf("got %q, %q", r.sent, r.received)
	}

	// Nobody asked for this one: the wait for a request ends.
	b = l.tunnel("a.test:80")
	b.say("GET / HTTP/1.1\r\n\r\n")
	b.expect(accept + "banner")
	b.say("raw\n")
	b.expect("got raw\n")
	b.end()

	// The first words come before the answer, and look like a request.
	early := make(chan struct{})
	l.target("early.test:80", func(conn net.Conn) {
		r := bufio.NewReader(conn)
		hear(r, "\r\n\r\n")
		<-early
		io.WriteString(conn, accept)
		back(conn, r)
	})
	b = l.tunnel("early.test:80")
	b.say("GET / HTTP/1.1\r\nUpgrade: other\r\n\r\nPOST / HTTP/1.1\r\nContent-Length: 9\r\n\r\nraw")
	close(early)
	b.expect(accept + "got POST / HTTP/1.1\r\n")
	b.end()

	// The target refuses, and the connection goes on.
	l.target("no.test:80", echo)
	b = l.tunnel("no.test:80")
	for range 2 {
		b.say("GET / HTTP/1.1\r\nUpgrade: other\r\n\r\n")
		b.expectEcho("GET / HTTP/1.1\r\nUpgrade: other\r\n\r\n")
	}
}

func TestRulesInTheProxy(t *testing.T) {
	l := newLab(t)
	l.rules = compileRules(t,
		Rule{On: "request", Part: "header", Name: "X", Action: "replace", With: "new"},
		Rule{On: "request", Part: "body", Action: "replace", Find: "user", With: "administrator"},
		Rule{On: "response", Part: "header", Name: "Server", Action: "remove"},
		Rule{On: "response", Part: "body", Action: "replace", Find: "no", With: "yes", If: When{Path: "/check"}})
	seen := make(chan string, 1)
	l.target("a.test:80", func(conn net.Conn) {
		r := bufio.NewReader(conn)
		text := hear(r, "\r\n\r\n")
		text += hear(r, "administrator")
		seen <- text
		io.WriteString(conn, "HTTP/1.1 200 OK\r\nServer: s\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nno\r\n0\r\n\r\n")
	})
	b := l.browser()
	const post = "POST http://a.test/check HTTP/1.1\r\nX: old\r\nContent-Length: 4\r\n\r\nuser"
	b.say(post)
	const left = "POST /check HTTP/1.1\r\nX: new\r\nContent-Length: 13\r\n\r\nadministrator"
	if got := <-seen; got != left {
		t.Errorf("the target got %q", got)
	}
	b.expect("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nyes\r\n0\r\n\r\n")
	b.end()
	r := l.ended(1)
	for _, part := range []string{fmt.Sprintf("from %q", post), `to "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nyes\r\n0\r\n\r\n"`, `["r2 changed the request" "r1 changed the request"]`} {
		if !strings.Contains(r.all(), part) {
			t.Errorf("%s is not in\n%s", part, r.all())
		}
	}
	if string(r.sent) != left || !r.hasReceived("Server: s\r\n") {
		t.Errorf("got %q, %q", r.sent, r.received)
	}
}

// When only a head changes, the start of the body that came with it still follows, and
// the other form is the head alone.
func TestRulesOnHeadsAlone(t *testing.T) {
	l := newLab(t)
	l.rules = compileRules(t,
		Rule{On: "request", Part: "header", Name: "X", Action: "replace", With: "newer"},
		Rule{On: "response", Part: "line", Action: "replace", Find: "403 Forbidden", With: "200 OK"},
		Rule{On: "response", Part: "header", Name: "Server", Action: "remove"})
	const asked = "POST /check HTTP/1.1\r\nX: newer\r\nContent-Length: 4\r\n\r\nuser"
	got := make(chan string, 1)
	rest := make(chan struct{})
	l.target("a.test:80", func(conn net.Conn) {
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		got <- hear(bufio.NewReader(conn), "user")
		io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nServer: s\r\nContent-Length: 8\r\n\r\nhalf")
		<-rest
		io.WriteString(conn, "more")
	})
	b := l.browser()
	b.SetDeadline(time.Now().Add(5 * time.Second)) // a body that is lost must not hang
	b.say("POST http://a.test/check HTTP/1.1\r\nX: old\r\nContent-Length: 4\r\n\r\nuser")
	if text := <-got; text != asked {
		t.Errorf("the target got %q", text)
	}
	const head = "HTTP/1.1 200 OK\r\nContent-Length: 8\r\n\r\n"
	b.expect(head + "half")
	close(rest)
	b.expect("more")
	b.end()
	r := l.ended(1)
	for _, part := range []string{
		fmt.Sprintf("rules %q from %q\n", []string{"r1 changed the request"}, "POST http://a.test/check HTTP/1.1\r\nX: old\r\nContent-Length: 4\r\n\r\n"),
		fmt.Sprintf("rules %q to %q\n", []string{"r2 changed the response", "r3 changed the response"}, head),
	} {
		if !strings.Contains(r.all(), part) {
			t.Errorf("%s is not in\n%s", part, r.all())
		}
	}
	if string(r.sent) != asked || string(r.received) != "HTTP/1.1 403 Forbidden\r\nServer: s\r\nContent-Length: 8\r\n\r\nhalfmore" {
		t.Errorf("got %q, %q", r.sent, r.received)
	}
}

// A rule that cannot apply lets the message through as it is, and says so.
func TestRuleFails(t *testing.T) {
	l := newLab(t)
	l.rules = compileRules(t, Rule{On: "response", Part: "body", Action: "replace", Find: "a", With: "b"})
	large := strings.Repeat("a", maxRuleBody+100_000)
	last := make(chan struct{})
	head := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n", len(large))
	l.target("large.test:80", func(conn net.Conn) {
		hear(bufio.NewReader(conn), "\r\n\r\n")
		io.WriteString(conn, head+large[1:])
		<-last
		io.WriteString(conn, "a")
	})
	b := l.browser()
	b.say("GET http://large.test/ HTTP/1.1\r\n\r\n")
	b.expect(head + large[1:])
	// The rest may take hours: what the rule held is free.
	l.wait(func() bool { return l.proxy.held.left.Load() == maxHeld })
	close(last)
	b.expect("a")
	b.end()
	// So is it for an upload.
	l.rules = compileRules(t, Rule{On: "request", Part: "body", Action: "replace", Find: "a", With: "b"})
	uploaded := make(chan struct{})
	l.target("upload.test:80", func(conn net.Conn) {
		io.CopyN(io.Discard, conn, int64(len(large)))
		close(uploaded)
		io.Copy(io.Discard, conn)
	})
	b = l.browser()
	b.say(fmt.Sprintf("POST http://upload.test/ HTTP/1.1\r\nContent-Length: %d\r\n\r\n%s", 2*len(large), large))
	<-uploaded
	l.wait(func() bool { return l.proxy.held.left.Load() == maxHeld })
	b.Close()
	l.rules = compileRules(t, Rule{On: "response", Part: "body", Action: "replace", Find: "a", With: "b"})
	const events = "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\ndata: a\n\n"
	l.target("events.test:80", func(conn net.Conn) {
		hear(bufio.NewReader(conn), "\r\n\r\n")
		io.WriteString(conn, events)
		io.ReadAll(conn)
	})
	b = l.browser()
	b.say("GET http://events.test/ HTTP/1.1\r\n\r\n")
	b.expect(events)
	// Too many wait already.
	l.proxy.held.left.Add(-maxHeld)
	l.target("full.test:80", func(conn net.Conn) {
		hear(bufio.NewReader(conn), "\r\n\r\n")
		io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\naaa")
	})
	b = l.browser()
	b.say("GET http://full.test/ HTTP/1.1\r\n\r\n")
	b.expect("HTTP/1.1 200 OK\r\n\r\naaa")
	b.end()
	l.proxy.held.left.Add(maxHeld)
	got := l.reported()
	for _, part := range []string{"rule-failed large.test r1 failed on the response, which passed without it: the body is larger than 10 MB", "rule-failed events.test r1 failed", "rule-failed full.test r1 failed on the response, which passed without it: too many"} {
		if !strings.Contains(got, part) {
			t.Errorf("%q is not in\n%s", part, got)
		}
	}
}

// Closing the project cuts all that is open, at once, and says so.
func TestCancel(t *testing.T) {
	for _, whole := range []bool{false, true} {
		l := newLab(t)
		l.outOfScope["out.test"] = true
		silent := func(conn net.Conn) { io.Copy(io.Discard, conn) }
		l.target("silent.test:80", silent)
		l.target("out.test:443", silent)
		l.target("idle.test:80", echo)
		l.target("ws.test:80", upgrade(acceptWebSocket, func(conn net.Conn, r *bufio.Reader) { io.ReadAll(r) }))
		l.target("down.test:80", upgrade("HTTP/1.1 200 OK\r\n\r\n", func(conn net.Conn, r *bufio.Reader) { // to a browser that reads nothing
			for p := make([]byte, 1<<20); ; {
				if _, err := conn.Write(p); err != nil {
					return
				}
			}
		}))
		b := l.browser()
		b.say("GET http://silent.test/ HTTP/1.1\r\n\r\n")
		l.record(1, func(r *record) bool { return len(r.sent) > 0 })
		b = l.browser()
		b.say("GET http://idle.test/ HTTP/1.1\r\n\r\n")
		b.expectEcho("GET / HTTP/1.1\r\n\r\n")
		l.tunnel("out.test:443").say("anything")
		l.tunnel("silent.test:80") // before its first byte
		ws := l.tunnel("ws.test:80")
		ws.say(askWebSocket)
		ws.expect(acceptWebSocket)
		l.browser().say("GET http://down.test/ HTTP/1.1\r\n\r\n")
		l.record(4, func(r *record) bool { return len(r.received) > 100<<10 })
		cause := errors.New("the project closes")
		if whole {
			l.proxy.Close(cause)
		} else {
			l.cancel(cause)
		}
		for i := range 4 {
			if r := l.ended(i + 1); r.outcome != "cancelled" || r.reason != cause.Error() {
				t.Errorf("connection %d: got %s, %s", i+1, r.outcome, r.reason)
			}
		}
		if err := ws.end(); errors.Is(err, context.DeadlineExceeded) {
			t.Error(err)
		}
		l.wait(func() bool { return l.proxy.Open() == 0 })
	}
}

// Large bodies go through whole, in a memory that does not depend on their size.
func TestLargeBodies(t *testing.T) {
	const size = 200 << 20
	l := newLab(t)
	block := bytes.Repeat([]byte("0123456789abcdef"), 1<<12)
	l.outOfScope["a.test"] = true // the record of this test keeps all
	l.target("a.test:80", func(conn net.Conn) {
		r := bufio.NewReader(conn)
		hear(r, "\r\n\r\n")
		n, _ := io.CopyN(io.Discard, r, size)
		fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nX: %d\r\nContent-Length: %d\r\n\r\n", n, size)
		for range size / len(block) {
			conn.Write(block)
		}
	})
	b := l.browser()
	b.say(fmt.Sprintf("POST http://a.test/ HTTP/1.1\r\nContent-Length: %d\r\n\r\n", size))
	for range size / len(block) {
		b.Write(block)
	}
	b.expect(fmt.Sprintf("HTTP/1.1 200 OK\r\nX: %d\r\nContent-Length: %d\r\n\r\n", size, size))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if n, err := io.CopyN(io.Discard, b.r, size); err != nil {
		t.Fatalf("got %d bytes, %v", n, err)
	}
	runtime.ReadMemStats(&after)
	if used := after.TotalAlloc - before.TotalAlloc; used > size/10 {
		t.Errorf("%d MB were taken", used>>20)
	}
}

// Thousands of requests and connections leave nothing behind.
func TestNothingLeaks(t *testing.T) {
	l := newLab(t)
	l.target("a.test:80", echo)
	l.secure("a.test:443", nil, echo)
	l.serveStreams(0, func(_ *engine.Session, st *engine.Stream, _ engine.StreamHead) {
		st.WriteHead(fields(":status", "200"), false)
		io.Copy(st, st)
		st.End(nil)
	})
	l.target("ws.test:80", upgrade(acceptWebSocket, func(conn net.Conn, r *bufio.Reader) { r.ReadByte() }))
	before := runtime.NumGoroutine()
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			for j := range 15 {
				var b *browser
				ask := "GET / HTTP/1.1\r\n\r\n"
				say := ask
				switch (i + j) % 4 {
				case 0:
					b = l.browser()
					say = "GET http://a.test/ HTTP/1.1\r\n\r\n"
				case 1:
					b = l.secured("a.test:443", "a.test")
				case 2:
					b = l.tunnel("ws.test:80")
					b.say(askWebSocket)
					b.expect(acceptWebSocket)
					b.say(string(frame(0x81, true, "a")))
					b.Close()
					continue
				case 3:
					b = l.secured("target.test:443", "target.test", "h2")
					s := engine.NewSession(b.Conn, engine.SessionOptions{Client: true})
					for k := range 10 {
						st, err := s.Open(nil, asking("POST", "/"), false)
						if err != nil {
							t.Error(err)
							break
						}
						st.Write([]byte("hello"))
						if k < 7 { // the others are still open at the end
							st.End(nil)
							if got := answerOf(st); got != "HTTP/2\n:status: 200\n\nhello" {
								t.Errorf("got %s", got)
							}
						}
					}
					s.Close()
					continue
				}
				for range 10 {
					b.say(say)
					b.expectEcho(ask)
				}
				b.Close()
			}
		})
	}
	wg.Wait()
	l.wait(func() bool { return l.proxy.Open() == 0 })
	l.wait(func() bool { return runtime.NumGoroutine() <= before+2 })
}

// A browser that never says anything, or never ends its first request, does not
// stay for ever, and those that wait hold little.
func TestIdleConnections(t *testing.T) {
	l := newLab(t)
	l.target("a.test:80", echo)
	const connections = 200
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for range connections {
		b := l.browser()
		b.say("GET http://a.test/ HTTP/1.1\r\n\r\n")
		b.expectEcho("GET / HTTP/1.1\r\n\r\n")
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	// The browsers and the targets of the test are in it.
	if each := int64(after.HeapAlloc-before.HeapAlloc) / connections; each > 60<<10 {
		t.Errorf("%d bytes for each connection", each)
	}
}

// A tunnel that ends as soon as it opens does not leave the browser waiting,
// whichever of the two is seen first.
func TestTunnelThatEndsAtOnce(t *testing.T) {
	l := newLab(t)
	const accept = "HTTP/1.1 101 Switching Protocols\r\nUpgrade: other\r\n\r\n"
	l.target("a.test:80", upgrade(accept, func(net.Conn, *bufio.Reader) {}))
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 25 {
				b := l.tunnel("a.test:80")
				b.SetDeadline(time.Now().Add(10 * time.Second))
				b.say("GET / HTTP/1.1\r\nUpgrade: other\r\n\r\n")
				b.expect(accept)
				if err := b.end(); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
}
