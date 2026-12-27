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
	network   network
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
	// recording is how long a record takes to be written.
	recording atomic.Int64
}

// Each authority costs little, but each test needs only one.
var shared = sync.OnceValues(NewAuthority)

func newLab(t *testing.T) *lab {
	return newLabOn(t, localhost{}, must[*Authority](t)(shared()))
}

// newStillLab is a lab in memory, for a test in a bubble of [synctest].
func newStillLab(t *testing.T) *lab {
	return newLabOn(t, new(memory), must[*Authority](t)(NewAuthority())) // the clock is another one
}

func newLabOn(t *testing.T, on network, authority *Authority) *lab {
	l := &lab{t: t, network: on, names: map[string]string{}, outOfScope: map[string]bool{}, hidden: map[string]bool{}, authority: authority}
	l.ctx, l.cancel = context.WithCancelCause(context.Background())
	l.proxy = New(l, l.authority)
	listener := l.listen()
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

func (l *lab) listen() net.Listener {
	l.t.Helper()
	listener, err := l.network.listen()
	if err != nil {
		l.t.Fatal(err)
	}
	l.t.Cleanup(func() { listener.Close() })
	return listener
}

// target starts a server under a name. Its connections close with the function.
func (l *lab) target(name string, serve func(net.Conn)) {
	listener := l.listen()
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
			r := &record{opened: c, write: func() { time.Sleep(time.Duration(l.recording.Load())) }}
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

func (l *lab) Dial(ctx context.Context, _, address string) (net.Conn, error) {
	l.mu.Lock()
	to, ok := l.names[address]
	l.mu.Unlock()
	if !ok {
		return nil, errors.New("no such host: " + address)
	}
	return l.network.dial(ctx, to)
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
	write  func() // called for all that has bytes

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
	r.write()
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
	r.write()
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
	r.write()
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
	r.write()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.received = append(r.received, data...)
	if complete {
		r.add("received")
	}
}

func (r *record) Message(outgoing bool, opcode int, data []byte, size int64, problem string) {
	r.write()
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
	conn, err := l.network.dial(l.t.Context(), l.address)
	if err != nil {
		l.t.Fatal(err)
	}
	l.t.Cleanup(func() { conn.Close() })
	if l.network == (localhost{}) { // else the test may last for days
		conn.SetDeadline(time.Now().Add(60 * time.Second))
	}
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

// A recordedStream keeps what a stream tells.
type recordedStream struct {
	id    uint32
	write func()

	mu       sync.Mutex
	request  []byte // its listing, without the trailers
	log      []string
	received []byte
	outcome  string
}

func (s *recordedStream) add(format string, args ...any) {
	s.log = append(s.log, fmt.Sprintf(format, args...))
}

func (s *recordedStream) Exchange() int64 { return 1 }

func (s *recordedStream) Sending(data []byte, trailers []engine.Field) {
	s.write()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.request = append(s.request, data...)
	if len(trailers) > 0 {
		s.add("sent trailers %v", trailers)
	}
}

func (s *recordedStream) Sent(complete bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !complete {
		s.add("not sent whole")
	}
}

func (s *recordedStream) Response(head engine.StreamHead, changed []byte, notes []string) {
	s.write()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.add("response %v", head.Fields)
	if len(notes) > 0 {
		s.add("rules %q to %q", notes, changed)
	}
}

func (s *recordedStream) Receiving(data []byte, trailers []engine.Field, end bool) {
	s.write()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.received = append(s.received, data...)
	if len(trailers) > 0 {
		s.add("trailers %v", trailers)
	}
	if end {
		s.add("received")
	}
}

func (s *recordedStream) Close(outcome, reset string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.outcome != "" {
		s.add("closed twice")
	}
	s.outcome = strings.TrimSpace(outcome + " " + reset)
}
