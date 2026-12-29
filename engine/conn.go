package engine

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

// A DialFunc opens the transport connections of the engine, always with the
// network "tcp". It must return when ctx ends. The DialContext method of a
// [net.Dialer] is one.
type DialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// The schemes of a [Target].
const (
	SchemeHTTP  = "http"
	SchemeHTTPS = "https"
)

// A Target is where a connection goes. The bytes sent may name any other host.
type Target struct {
	// Scheme is [SchemeHTTP] for TCP alone or [SchemeHTTPS] for TLS.
	Scheme string
	// Host is a name or an IP address, without brackets. A name that is not ASCII
	// is resolved, and sent as SNI, in Punycode. No other name is changed.
	Host string
	// Port is the TCP port. Zero stands for the default of the scheme.
	Port int
	// TLS is the configuration used with [SchemeHTTPS], exactly as given: an empty
	// ServerName is not filled in. Nil stands for [TLSConfig] of Host.
	TLS *tls.Config
}

// Address returns the address given to the [DialFunc].
func (t Target) Address() string {
	port := t.Port
	if port == 0 {
		port = 80
		if t.Scheme == SchemeHTTPS {
			port = 443
		}
	}
	return net.JoinHostPort(asciiHost(t.Host), strconv.Itoa(port))
}

// asciiHost writes a name as DNS and TLS do.
func asciiHost(host string) string {
	if strings.IndexFunc(host, func(r rune) bool { return r >= utf8.RuneSelf }) < 0 {
		return host
	}
	if ascii, err := idna.Punycode.ToASCII(strings.ToLower(host)); err == nil {
		return ascii
	}
	return host
}

// problem says why no connection can go to the target, or nothing.
func (t Target) problem() string {
	switch {
	case t.Scheme != SchemeHTTP && t.Scheme != SchemeHTTPS:
		return fmt.Sprintf("unknown scheme %q", t.Scheme)
	case t.Host == "":
		return "target without a host"
	case t.Port < 0 || t.Port > 65535:
		return fmt.Sprintf("port %d out of range", t.Port)
	}
	return ""
}

// TLSConfig returns the TLS configuration used when a [Target] has none. It
// accepts any certificate, from TLS 1.0 on and with any cipher suite, since
// targets are often labs or old servers: [ConnInfo] holds the certificates for a
// caller that wants to check them. The standard library still refuses a few
// unless the program that imports the engine says otherwise, with these lines in
// its main package:
//
//	//go:debug x509negativeserial=1
//	//go:debug rsa1024min=0
//	//go:debug tlssha1=1
//
// One write makes one record, up to the size
// limit of a record and except with TLS 1.0, which splits it.
func TLSConfig(host string) *tls.Config {
	var suites []uint16
	for _, s := range append(tls.CipherSuites(), tls.InsecureCipherSuites()...) {
		suites = append(suites, s.ID)
	}
	return &tls.Config{
		ServerName:                  asciiHost(host),
		NextProtos:                  []string{"http/1.1"},
		InsecureSkipVerify:          true,
		MinVersion:                  tls.VersionTLS10,
		CipherSuites:                suites,
		DynamicRecordSizingDisabled: true,
	}
}

// A DialError is a connection that could not be opened.
type DialError struct {
	// Connection is the ID of the connection in its sequence, if any.
	Connection string
	// Address is the address asked for.
	Address string
	// Handshake is true when TLS failed, false when the connection did.
	Handshake bool
	// After is how long the opening lasted, for one that ended by timeout.
	After time.Duration
	Err   error
}

// Error implements error.
func (e *DialError) Error() string {
	what := "connect to"
	if e.Handshake {
		what = "TLS handshake with"
	}
	after := ""
	if e.After > 0 {
		after = fmt.Sprintf(", after %d ms", e.After.Milliseconds())
	}
	if e.Connection != "" {
		return fmt.Sprintf("engine: connection %q: %s %s: %v%s", e.Connection, what, e.Address, e.Err, after)
	}
	return fmt.Sprintf("engine: %s %s: %v%s", what, e.Address, e.Err, after)
}

// Unwrap returns the cause.
func (e *DialError) Unwrap() error { return e.Err }

// lasted is the time since start for an error that is a timeout, else zero.
func lasted(err error, start time.Time) time.Duration {
	if !isTimeout(err) {
		return 0
	}
	return time.Since(start)
}

// ConnInfo describes how a connection was opened.
type ConnInfo struct {
	// LocalAddr and RemoteAddr are the addresses in use.
	LocalAddr, RemoteAddr net.Addr
	// DialStart is when the connection was asked for, Connected when it was open,
	// and Ready when the TLS handshake was over. Without TLS, Ready is Connected.
	DialStart, Connected, Ready time.Time
	// TLS is the state after the handshake, nil without TLS.
	TLS *tls.ConnectionState
}

var (
	// ErrHeadTooLarge is returned by [Conn.ReadResponse] and
	// [RequestReader.ReadRequest] when a head exceeds [MaxHead]. The bytes are
	// still buffered.
	ErrHeadTooLarge = errors.New("engine: message head too large")
	// ErrUnreadBody is returned when a read is asked for while the body of the
	// last message is not read to its end.
	ErrUnreadBody = errors.New("engine: the body of the last message is not read")
)

// A Conn is one connection to a target. It writes the bytes given as they come
// and reads responses as a stream. It never closes on its own.
//
// One goroutine may write while another reads. Two may not write, nor read, at
// the same time.
type Conn struct {
	transport net.Conn // what the caller's dialer returned
	stream    net.Conn // the same, or TLS over it
	info      ConnInfo
	requests  requestTracker
	in        intake
}

// Dial opens a connection to the target with the caller's dialer, TLS included.
// ctx bounds the opening only. An opening that fails is a [*DialError].
func Dial(ctx context.Context, dial DialFunc, target Target) (*Conn, error) {
	if dial == nil {
		return nil, errors.New("engine: no dialer")
	}
	if problem := target.problem(); problem != "" {
		return nil, errors.New("engine: " + problem)
	}
	address := target.Address()
	info := ConnInfo{DialStart: time.Now()}
	transport, err := dial(ctx, "tcp", address)
	if err != nil {
		return nil, &DialError{Address: address, After: lasted(err, info.DialStart), Err: err}
	}
	info.Connected = time.Now()
	info.Ready = info.Connected
	stream := transport
	if target.Scheme == SchemeHTTPS {
		config := target.TLS
		if config == nil {
			config = TLSConfig(target.Host)
		}
		secured := tls.Client(transport, config)
		if err := secured.HandshakeContext(ctx); err != nil {
			transport.Close()
			return nil, &DialError{Address: address, Handshake: true, After: lasted(err, info.DialStart), Err: err}
		}
		info.Ready = time.Now()
		state := secured.ConnectionState()
		info.TLS, stream = &state, secured
	}
	info.LocalAddr, info.RemoteAddr = transport.LocalAddr(), transport.RemoteAddr()
	return &Conn{transport: transport, stream: stream, info: info, in: intake{source: stream}}, nil
}

// Info describes how the connection was opened.
func (c *Conn) Info() ConnInfo { return c.info }

// Write sends p as given, in one write to the connection.
func (c *Conn) Write(p []byte) (int, error) {
	c.requests.write(p)
	return c.stream.Write(p)
}

// ReadResponse waits for the head of the next response, interim ones included.
// The body is then read from the stream returned, to its end, before the next
// call.
//
// The framing of a response depends on its request, which is found by counting
// those in the bytes written so far. After an error, the bytes that do not make
// a head are in [Conn.Buffered]; after a timeout, a new call goes on from them.
// The error is [io.EOF] when the peer closed the connection.
func (c *Conn) ReadResponse() (*ResponseStream, error) {
	head, at, err := c.in.readHead()
	if err != nil {
		return nil, err
	}
	s := &ResponseStream{method: c.requests.method()}
	var body bodyScanner
	s.Head, body = parseResponseHead(head, s.method, true, new(maxListed))
	s.bodyStream = c.in.startBody(&s.Head.Message, at, body)
	if !s.Head.Interim() {
		c.requests.answered()
	}
	return s, nil
}

// Read reads the bytes that belong to no response, such as those of a tunnel
// after a 101 or a CONNECT.
func (c *Conn) Read(p []byte) (int, error) { return c.in.read(p) }

// Buffered returns the bytes received that belong to no response read so far.
// They are valid until the next read.
func (c *Conn) Buffered() []byte { return c.in.buf }

// SetReadDeadline bounds the reads, those in progress included. A read past it
// fails with [os.ErrDeadlineExceeded] and loses nothing.
func (c *Conn) SetReadDeadline(t time.Time) error { return c.stream.SetReadDeadline(t) }

// SetWriteDeadline bounds the writes. With TLS, no write works after one that
// was cut.
func (c *Conn) SetWriteDeadline(t time.Time) error { return c.stream.SetWriteDeadline(t) }

// CloseWrite tells the peer that nothing more will come, as a client that closes
// does. The answers in progress can still be read.
func (c *Conn) CloseWrite() error {
	var err error
	if c.stream != c.transport {
		err = c.stream.(*tls.Conn).CloseWrite()
	}
	if half, ok := c.transport.(interface{ CloseWrite() error }); ok {
		err = errors.Join(err, half.CloseWrite())
	}
	return err
}

// Close closes the connection and unblocks the calls in progress. With TLS, it
// first says so to the peer.
func (c *Conn) Close() error { return c.stream.Close() }

// abort closes the connection at once, without a word to the peer that could
// block.
func (c *Conn) abort() { c.transport.Close() }

// A ResponseStream is a response whose body is read as it arrives.
type ResponseStream struct {
	// Head is the response without its body: Raw stops at the blank line.
	Head *Response
	*bodyStream

	method string
}

// Method is the method of the request this response was taken to answer, empty
// when no request was found for it.
func (s *ResponseStream) Method() string { return s.method }

// A requestTracker follows the requests in the bytes written, to know which one
// a response answers. It keeps their methods only.
type requestTracker struct {
	mu      sync.Mutex
	methods []string // of the requests not answered yet, once their head is over
	early   int      // responses that came before the head of their request ended
	head    []byte   // head in progress
	scanner headScanner
	body    bodyScanner
	inBody  bool
	lost    bool // the head in progress is too large to be followed
}

func (t *requestTracker) write(p []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for len(p) > 0 && !t.lost {
		if t.inBody {
			n, _ := t.body.next(p)
			p = p[n:]
			t.inBody = !t.body.done
			continue
		}
		before, message := len(t.head), p
		if before > 0 {
			t.head = append(t.head, p...)
			message = t.head
		}
		size := t.scanner.scan(message)
		if size == 0 {
			if before == 0 {
				t.head = append(t.head, p...)
			}
			t.lost = len(t.head) > MaxHead
			return
		}
		req, body := parseRequestHead(message[:size], true, new(maxListed))
		if t.early > 0 {
			t.early--
		} else {
			t.methods = append(t.methods, req.Method.String())
		}
		p = p[size-before:]
		t.head, t.scanner = nil, headScanner{}
		t.body, t.inBody = body, !body.done
	}
}

// method returns the method of the oldest request without an answer, or what is
// written of it.
func (t *requestTracker) method() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.methods) > 0 {
		return t.methods[0]
	}
	if len(t.head) == 0 || t.early > 0 {
		return ""
	}
	// The request line is enough, and the peer may ask often.
	at := skipBlankLines(t.head, nil)
	end, _ := lineEnd(t.head, at)
	var req Request
	req.Raw = t.head
	req.parseRequestLine(req.part(at, end), nil)
	return req.Method.String()
}

func (t *requestTracker) answered() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.methods) > 0 {
		t.methods = t.methods[1:]
	} else {
		t.early++
	}
}
