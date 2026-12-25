package engine

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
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
	Err       error
}

// Error implements error.
func (e *DialError) Error() string {
	what := "connect to"
	if e.Handshake {
		what = "TLS handshake with"
	}
	if e.Connection != "" {
		return fmt.Sprintf("engine: connection %q: %s %s: %v", e.Connection, what, e.Address, e.Err)
	}
	return fmt.Sprintf("engine: %s %s: %v", what, e.Address, e.Err)
}

// Unwrap returns the cause.
func (e *DialError) Unwrap() error { return e.Err }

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
	// ErrHeadTooLarge is returned by [Conn.ReadResponse] when a head exceeds
	// [MaxHead]. The bytes are still in [Conn.Buffered].
	ErrHeadTooLarge = errors.New("engine: response head too large")
	// ErrUnreadBody is returned when a read is asked for while the body of the
	// last response is not read to its end.
	ErrUnreadBody = errors.New("engine: the body of the last response is not read")
)

// readSize is how much is asked of the connection at once.
const readSize = 32 << 10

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
	received  func(data []byte, at time.Time) // called with the bytes that come, if set

	// The fields below belong to the reading side.
	storage  []byte    // backs buf
	buf      []byte    // received and not consumed yet
	consumed int64     // bytes consumed since the start
	arrivals []arrival // when the bytes in buf came
	last     time.Time // when the last bytes came
	readErr  error     // why nothing more will come
	head     headScanner
	current  *ResponseStream
}

type arrival struct {
	end int64 // offset in the stream just after the bytes
	at  time.Time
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
		return nil, &DialError{Address: address, Err: err}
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
			return nil, &DialError{Address: address, Handshake: true, Err: err}
		}
		info.Ready = time.Now()
		state := secured.ConnectionState()
		info.TLS, stream = &state, secured
	}
	info.LocalAddr, info.RemoteAddr = transport.LocalAddr(), transport.RemoteAddr()
	return &Conn{transport: transport, stream: stream, info: info}, nil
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
	if c.current != nil && !c.current.done {
		return nil, ErrUnreadBody
	}
	for {
		size := c.head.scan(c.buf)
		if size > MaxHead || size == 0 && len(c.buf) > MaxHead {
			return nil, ErrHeadTooLarge
		}
		if size > 0 {
			return c.startResponse(size), nil
		}
		if err := c.fill(); err != nil {
			return nil, err
		}
	}
}

func (c *Conn) startResponse(size int) *ResponseStream {
	head := make([]byte, size)
	copy(head, c.buf)
	method := c.requests.method()
	resp, body := parseResponseHead(head, method, true, new(maxListed))
	resp.Offset = c.consumed
	resp.Start, resp.End = c.arrivedAt(c.consumed), c.arrivedAt(c.consumed+int64(size)-1)
	s := &ResponseStream{Head: resp, conn: c, method: method, body: body, done: body.done, notes: resp.Notices}
	resp.Notices = resp.Notices[:len(resp.Notices):len(resp.Notices)]
	s.end = resp.End
	c.consume(size)
	c.head = headScanner{}
	c.current = s
	if !resp.Interim() {
		c.requests.answered()
	}
	return s
}

// Read reads the bytes that belong to no response, such as those of a tunnel
// after a 101 or a CONNECT.
func (c *Conn) Read(p []byte) (int, error) {
	if c.current != nil && !c.current.done {
		return 0, ErrUnreadBody
	}
	if len(p) == 0 {
		return 0, nil
	}
	if len(c.buf) == 0 {
		if err := c.fill(); err != nil {
			return 0, err
		}
	}
	n := copy(p, c.buf)
	c.consume(n)
	c.head = headScanner{}
	return n, nil
}

// Buffered returns the bytes received that belong to no response read so far.
// They are valid until the next read.
func (c *Conn) Buffered() []byte { return c.buf }

// SetReadDeadline bounds the reads, those in progress included. A read past it
// fails with [os.ErrDeadlineExceeded] and loses nothing.
func (c *Conn) SetReadDeadline(t time.Time) error { return c.stream.SetReadDeadline(t) }

// SetWriteDeadline bounds the writes. With TLS, no write works after one that
// was cut.
func (c *Conn) SetWriteDeadline(t time.Time) error { return c.stream.SetWriteDeadline(t) }

// Close closes the connection and unblocks the calls in progress. With TLS, it
// first says so to the peer.
func (c *Conn) Close() error { return c.stream.Close() }

// abort closes the connection at once, without a word to the peer that could
// block.
func (c *Conn) abort() { c.transport.Close() }

// fill waits for more bytes. It returns an error only when none came.
func (c *Conn) fill() error {
	if c.readErr != nil {
		return c.readErr
	}
	if len(c.buf) == 0 {
		c.buf = c.storage[:0]
	}
	if cap(c.buf)-len(c.buf) < readSize/2 {
		c.storage = make([]byte, len(c.buf), 2*len(c.buf)+readSize)
		copy(c.storage, c.buf)
		c.buf = c.storage
	}
	for {
		n, err := c.stream.Read(c.buf[len(c.buf):cap(c.buf)])
		if n > 0 {
			c.last = time.Now()
			if c.received != nil {
				c.received(c.buf[len(c.buf):len(c.buf)+n], c.last)
			}
			c.buf = c.buf[:len(c.buf)+n]
			c.arrivals = append(c.arrivals, arrival{end: c.consumed + int64(len(c.buf)), at: c.last})
		}
		if err != nil && !isTimeout(err) {
			c.readErr = err
		}
		if n > 0 {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (c *Conn) consume(n int) {
	c.consumed += int64(n)
	c.buf = c.buf[n:]
	drop := 0
	for drop < len(c.arrivals) && c.arrivals[drop].end <= c.consumed {
		drop++
	}
	c.arrivals = c.arrivals[drop:]
}

// arrivedAt returns when a byte still in the buffer came.
func (c *Conn) arrivedAt(offset int64) time.Time {
	for _, a := range c.arrivals {
		if a.end > offset {
			return a.at
		}
	}
	return c.last
}

func isTimeout(err error) bool {
	var timeout net.Error
	return errors.As(err, &timeout) && timeout.Timeout()
}

// A ResponseStream is a response whose body is read as it arrives.
type ResponseStream struct {
	// Head is the response without its body: Raw stops at the blank line.
	Head *Response

	conn   *Conn
	method string
	body   bodyScanner
	done   bool
	end    time.Time
	notes  notices
}

// Read reads the body as on the wire, chunk sizes included. It returns [io.EOF]
// at the end of the body and [io.ErrUnexpectedEOF] when the connection was
// closed before.
func (s *ResponseStream) Read(p []byte) (int, error) {
	if s.done {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	c := s.conn
	if len(c.buf) == 0 {
		err := c.fill()
		closed := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
		switch {
		case closed && s.body.framing == FramingClose:
			s.done = true
			return 0, io.EOF
		case closed:
			return 0, io.ErrUnexpectedEOF
		case err != nil:
			return 0, err
		}
	}
	s.body.notices = &s.notes
	n, limit := 0, min(len(p), len(c.buf))
	for n < limit && !s.body.done {
		size, _ := s.body.next(c.buf[n:limit])
		n += size
	}
	copy(p, c.buf[:n])
	s.end = c.arrivedAt(c.consumed + int64(n) - 1)
	c.consume(n)
	s.done = s.body.done
	return n, nil
}

// Method is the method of the request this response was taken to answer, empty
// when no request was found for it.
func (s *ResponseStream) Method() string { return s.method }

// Complete reports whether the body was read to its end.
func (s *ResponseStream) Complete() bool { return s.done }

// End is when the last byte read so far came.
func (s *ResponseStream) End() time.Time { return s.end }

// Notices returns the anomalies found so far, those of the head included.
func (s *ResponseStream) Notices() []Notice {
	return append([]Notice(nil), s.notes...)
}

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
