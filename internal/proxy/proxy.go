// Package proxy stands between a browser and its targets: it reads the traffic,
// decrypted, hands it over to be recorded, and applies rules to it.
//
// The bytes of the browser reach the target as they are, except for what a proxy
// must change in a request that names it, and for the rules. It never retries a
// request nor answers in the place of a target that it could reach.
package proxy

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

const (
	// maxConnections bounds the connections of the browser. The next ones wait for
	// one to end.
	maxConnections = 8000
	// maxHeld is what the connections may keep in memory together, see budget.
	maxHeld = 256 << 20
	// openTimeout bounds each opening: of a connection, and of TLS on each side.
	openTimeout = 30 * time.Second
	// firstTimeout is how long a connection may stay without its first request.
	firstTimeout = 5 * time.Minute
	// lingerTimeout is how long a browser has to read the last bytes, before its
	// connection closes.
	lingerTimeout = 2 * time.Second
	// leftTimeout is how long a target may stay silent once the browser has closed
	// its side.
	leftTimeout = time.Minute
	// ruleTimeout is how long a body may take to come whole for a rule. The page
	// waits meanwhile.
	ruleTimeout = 10 * time.Second
)

// A Backend is the rest of Voight, as the proxy sees it. The service implements
// it.
type Backend interface {
	// Route tells what to do with a connection to a host. The error is for the
	// browser: no connection can open.
	Route(host string) (*Route, error)
	// Dial opens a connection. It refuses the addresses of Voight.
	Dial(ctx context.Context, network, address string) (net.Conn, error)
	// Report tells the owner of something that is not in the history.
	Report(kind ReportKind, host, detail string)
}

// A Route is what to do with a connection to a target.
type Route struct {
	// Context cuts the connection when it ends. Its cause says why.
	Context context.Context
	// Release is called once the connection is closed, and recorded.
	Release func()
	// OutOfScope lets the traffic through without reading what is encrypted, nor
	// recording anything. Hidden does so for a tunnel only.
	OutOfScope, Hidden bool
	// Rules returns those in force. It is asked for each message.
	Rules func() *Ruleset
	// Break returns what holds a request, or nil when none has to wait. It may be nil.
	Break func(method, path string) Pause
	// Open starts the record of a connection.
	Open func(Connection) Record
	// Unsent records a request that could not go to its target.
	Unsent func(c Connection, request []byte, reason string)
}

// A Connection is one that the proxy opened, or could not.
type Connection struct {
	Scheme string
	Host   string
	Port   int
	// Protocol is [engine.ProtocolHTTP2] when both sides speak it, else empty.
	Protocol string
	Info     engine.ConnInfo
	// Client is the TLS state on the browser's side, and Offered the protocols that
	// the browser proposed.
	Client  *tls.ConnectionState
	Offered []string
	// Certificate is what is wrong with the certificate of the target, empty when
	// it is valid and nil when nothing says.
	Certificate *string
}

// A Record receives what happens on a connection. The methods with bytes return
// when these may go on. The slices are valid during the call only.
type Record interface {
	// Request starts an exchange with the first bytes about to leave. original is
	// what the browser sent when a rule changed it: the head, and the body when that
	// changed. notes says what the rules did.
	Request(r *engine.Request, data, original []byte, notes []string)
	// Exchange is the number of the last request started, 0 when it is not recorded.
	Exchange() int64
	// Sending is the next bytes about to leave, of this request or of a tunnel.
	Sending(data []byte)
	// Sent ends the request.
	Sent(complete bool)
	// Response has the first bytes received, before they go to the browser. changed
	// is what goes instead when a rule changed them, as for a request.
	Response(r *engine.Response, data []byte, complete bool, changed []byte, notes []string)
	// Receiving is the next bytes received, of this response or of a tunnel.
	Receiving(data []byte, complete bool)
	// Stream starts an exchange of HTTP/2, on a stream of the target. original is the
	// listing of what the browser sent when a rule changed it. On such a connection,
	// only this method and Close are called.
	Stream(id uint32, fields []engine.Field, original []byte, notes []string) StreamRecord
	// Message is a WebSocket message, before its last byte goes on.
	Message(outgoing bool, opcode int, data []byte, size int64, problem string)
	// Left tells that the browser has closed its side: what the target still says may
	// reach nobody.
	Left()
	// Close ends the connection. outcome is that of the exchanges in progress.
	Close(outcome, reason string)
}

// A ReportKind is a thing to tell to the owner about a host.
type ReportKind string

const (
	// ReportOutOfScope is a connection that went through unread and unrecorded.
	ReportOutOfScope ReportKind = "out-of-scope"
	// ReportHidden is a tunnel to a host that is never decrypted.
	ReportHidden ReportKind = "hidden"
	// ReportUnreadable is a tunnel that Voight cannot read: another protocol.
	ReportUnreadable ReportKind = "unreadable"
	// ReportUnreachable is a target that could not be reached.
	ReportUnreachable ReportKind = "unreachable"
	// ReportRefused is a browser that refused the certificate of Voight.
	ReportRefused ReportKind = "certificate-refused"
	// ReportRule is a rule that failed.
	ReportRule ReportKind = "rule-failed"
)

// The outcomes that the proxy gives to a record, beside those of the engine.
const outcomeClientClosed = "client-closed"

// A Proxy serves browsers.
type Proxy struct {
	backend   Backend
	authority *Authority
	held      budget
	verifier  verifier

	ctx    context.Context // ends when the proxy closes
	cancel context.CancelCauseFunc
	slots  chan struct{}
	open   atomic.Int64
	wg     sync.WaitGroup
}

// New prepares a proxy.
func New(backend Backend, authority *Authority) *Proxy {
	p := &Proxy{backend: backend, authority: authority, slots: make(chan struct{}, maxConnections)}
	p.held.left.Store(maxHeld)
	p.ctx, p.cancel = context.WithCancelCause(context.Background())
	return p
}

// Open returns the number of connections of the browser.
func (p *Proxy) Open() int { return int(p.open.Load()) }

// Serve accepts browsers until the listener closes or the proxy does.
func (p *Proxy) Serve(listener net.Listener) error {
	defer context.AfterFunc(p.ctx, func() { listener.Close() })()
	for delay := time.Millisecond; ; {
		select {
		case p.slots <- struct{}{}:
		case <-p.ctx.Done():
			return nil
		}
		conn, err := listener.Accept()
		if err != nil {
			<-p.slots
			if p.ctx.Err() != nil {
				return nil
			}
			if temporary := net.Error(nil); !errors.As(err, &temporary) || !temporary.Temporary() {
				return err
			}
			time.Sleep(delay) // no descriptor is left: some connections will end
			delay = min(2*delay, time.Second)
			continue
		}
		delay = time.Millisecond
		p.open.Add(1)
		p.wg.Go(func() {
			defer func() { p.open.Add(-1); <-p.slots }()
			c := &client{proxy: p, wire: conn, conn: conn, in: engine.NewRequestReader(conn)}
			defer conn.Close()
			defer context.AfterFunc(p.ctx, func() { conn.Close() })()
			c.serve()
		})
	}
}

// Close cuts the connections, and returns once they are recorded.
func (p *Proxy) Close(cause error) {
	p.cancel(cause)
	p.wg.Wait()
}

// buffers holds what the bodies go through.
var buffers = sync.Pool{New: func() any { return new([32 << 10]byte) }}
