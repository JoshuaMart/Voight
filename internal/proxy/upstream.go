package proxy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// maxWaiting is how many requests may wait for their answer on a connection. The
// next one is read once some are answered.
const maxWaiting = 1000

// An exchange is a request on its way, as the responses need to know it.
type exchange struct {
	asked
	switches bool // the answer may turn the connection into a tunnel
	answered bool
}

// An upstream is the connection to the target of a client. The goroutine of
// responses passes on what comes from it.
type upstream struct {
	proxy   *Proxy
	browser net.Conn
	to      target
	// destination and opened serve to connect again.
	destination engine.Target
	opened      Connection
	route       *Route
	conn        *engine.Conn
	record      Record
	stop        func() bool   // of the watch on the route
	done        chan struct{} // closed when no response will come

	mu        sync.Mutex
	changed   sync.Cond
	waiting   []*exchange   // without their final response
	receiving bool          // one, whose body is on its way
	tunnel    bool          // the connection carries another protocol
	over      bool          // no response will come
	reset     bool          // the target cut an exchange
	grace     time.Duration // how long the target may stay silent, or 0
	outcome   string
	reason    string
	out, in   *messageReader // of a WebSocket
}

// push adds a request to those that wait for an answer. It returns false when none
// will come.
func (u *upstream) push(x *exchange) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	for len(u.waiting) >= maxWaiting && !u.over {
		u.changed.Wait()
	}
	if u.over {
		return false
	}
	u.waiting = append(u.waiting, x)
	return true
}

// idle waits until every request has its answer. It returns false when the
// connection ended before.
func (u *upstream) idle() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	for (len(u.waiting) > 0 || u.receiving) && !u.over {
		u.changed.Wait()
	}
	return !u.over
}

// due reports whether the target still has something to say.
func (u *upstream) due() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return !u.over && (len(u.waiting) > 0 || u.receiving || u.tunnel)
}

// verdict waits for the answer to a request that may switch protocols, and tells
// whether it did.
func (u *upstream) verdict(x *exchange) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	for !x.answered && !u.over {
		u.changed.Wait()
	}
	return u.tunnel
}

// interrupts reports whether the read of the next request was cut: the connection
// is over, or carries another protocol.
func (u *upstream) interrupts() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.over || u.tunnel
}

func (u *upstream) isOver() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.over
}

func (u *upstream) inTunnel() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.tunnel
}

func (u *upstream) wasReset() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.reset
}

func (u *upstream) messagesOut() *messageReader {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.out
}

// hurry gives a time to the silences that follow: nothing more goes to the
// target.
func (u *upstream) hurry(grace time.Duration) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.grace = grace
	u.setDeadlines()
}

func (u *upstream) setDeadlines() {
	var until time.Time
	if u.grace > 0 {
		until = time.Now().Add(u.grace)
		u.browser.SetWriteDeadline(until)
	}
	u.conn.SetReadDeadline(until)
}

// extend puts off the deadlines, if any, each time something happens.
func (u *upstream) extend() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.grace > 0 {
		u.setDeadlines()
	}
}

// end closes the connection to the target, for the first reason given. One that
// Voight cuts comes before what it causes.
func (u *upstream) end(outcome, reason string) {
	u.mu.Lock()
	if u.outcome == "" {
		for _, ctx := range []context.Context{u.route.Context, u.proxy.ctx} {
			if cause := context.Cause(ctx); cause != nil {
				outcome, reason = string(engine.OutcomeCancelled), cause.Error()
			}
		}
		u.outcome, u.reason = outcome, reason
	}
	u.mu.Unlock()
	u.conn.Close()
}

// leave ends the connection, waits for its goroutine, and completes its record.
func (u *upstream) leave(outcome, reason string) {
	u.close(outcome, reason)
	u.route.Release()
}

func (u *upstream) close(outcome, reason string) {
	u.end(outcome, reason)
	<-u.done
	u.stop()
	u.record.Close(u.outcome, u.reason)
}

// tell reports the rules that failed.
func (p *Proxy) tell(host string, notes []string) {
	for _, note := range notes {
		if strings.Contains(note, failedOn) {
			p.backend.Report(ReportRule, host, note)
		}
	}
}

// outcomeOf names the way a connection to a target ended.
func outcomeOf(err error) string {
	switch {
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		return string(engine.OutcomeReset)
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, net.ErrClosed):
		return string(engine.OutcomeClosed)
	}
	return string(engine.OutcomeFailed)
}

// responses passes on what the target says until it ends.
func (u *upstream) responses() {
	defer func() {
		u.mu.Lock()
		u.over = true
		u.changed.Broadcast()
		u.mu.Unlock()
		// The writes and the reads of the client in progress end too.
		u.conn.Close()
		u.browser.SetReadDeadline(past)
		close(u.done)
	}()
	for {
		u.extend()
		resp, err := u.conn.ReadResponse()
		if errors.Is(err, engine.ErrHeadTooLarge) {
			u.relay(nil) // it passes unread
			return
		}
		if err != nil {
			if left := u.conn.Buffered(); len(left) > 0 {
				u.record.Receiving(left, false)
				u.browser.Write(left)
			}
			u.ended(err)
			return
		}
		if !u.respond(resp) {
			return
		}
		if resp.Head.Framing == engine.FramingTunnel {
			u.relay(u.in)
			return
		}
	}
}

// ended notes why the target says nothing more.
func (u *upstream) ended(err error) {
	u.mu.Lock()
	due := len(u.waiting) > 0 || u.receiving
	outcome, reason := outcomeOf(err), ""
	switch {
	case due && u.grace == leftTimeout:
		outcome = outcomeClientClosed // it had left
	case outcome == string(engine.OutcomeReset):
		u.reset = u.outcome == "" && due
	case outcome == string(engine.OutcomeFailed):
		reason = err.Error()
	}
	known := u.outcome != ""
	u.mu.Unlock()
	if due && reason != "" && !known {
		u.proxy.backend.Report(ReportUnreachable, u.to.host, reason)
	}
	u.end(outcome, reason)
}

// write sends bytes to the browser. It returns false when the browser is gone.
func (u *upstream) write(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	u.extend()
	if _, err := u.browser.Write(data); err != nil {
		u.end(outcomeClientClosed, err.Error())
		return false
	}
	return true
}

// respond passes a response on, as it comes. It returns false when nothing can
// follow.
func (u *upstream) respond(resp *engine.ResponseStream) bool {
	head := resp.Head
	if head.Interim() {
		u.record.Response(head, head.Raw, true, nil, nil)
		return u.write(head.Raw)
	}
	u.mu.Lock()
	x := &exchange{asked: asked{host: u.to.host}}
	if len(u.waiting) > 0 {
		x = u.waiting[0]
	}
	u.mu.Unlock()

	first, body := u.route.Rules().matching(onResponse, x.asked, &head.Message, head.Status)
	var changed []byte
	var notes []string
	var failure error
	data := head.Raw
	reserved := 0
	defer func() { u.proxy.held.give(reserved) }()
	if len(body) > 0 && strings.HasPrefix(contentType(&head.Message), "text/event-stream") {
		for i := range body {
			notes = append(notes, body[i].noteFailed(errors.New("a stream of events has no end")))
		}
		body = nil
	}
	if len(body) > 0 && head.Framing != engine.FramingNone && head.Framing != engine.FramingTunnel {
		u.conn.SetReadDeadline(time.Now().Add(ruleTimeout))
		held, problem := hold(resp, resp.Complete, &u.proxy.held)
		reserved = cap(held)
		u.mu.Lock()
		u.setDeadlines()
		u.mu.Unlock()
		data = append(slices.Clip(data), held...)
		if problem == nil {
			after, more := applyBody(body, data, resp.Method(), false)
			if notes = more; !bytes.Equal(after, data) {
				changed = after
			}
		} else {
			for i := range body {
				notes = append(notes, body[i].noteFailed(problem))
			}
		}
	} else {
		for !resp.Complete() && len(u.conn.Buffered()) > 0 && failure == nil {
			part := make([]byte, len(u.conn.Buffered()))
			var n int
			n, failure = resp.Read(part)
			data = append(data[:len(data):len(data)], part[:n]...)
		}
	}
	out, headSize := data, len(head.Raw)
	if changed != nil {
		parsed, _ := engine.ParseResponse(changed, resp.Method())
		out, headSize = changed, len(changed)-len(parsed.Body.Bytes)
	}
	if after, more := applyHead(first, out[:headSize], false); len(more) > 0 {
		notes = append(notes, more...)
		if !bytes.Equal(after, out[:headSize]) {
			out = append(slices.Clip(after), out[headSize:]...)
			if changed != nil {
				changed = out
			} else {
				changed = after
			}
		}
	}
	u.proxy.tell(u.to.host, notes)
	complete := resp.Complete()
	u.record.Response(head, data, complete, changed, notes)
	sent := u.write(out)
	u.answered(x, head, complete)
	if !sent {
		return false
	}
	data, out, changed = nil, nil, nil // the rest may take long
	u.proxy.held.give(reserved)
	reserved = 0

	buf := buffers.Get().(*[32 << 10]byte)
	defer buffers.Put(buf)
	for !complete {
		n := 0
		if failure == nil {
			u.extend()
			n, failure = resp.Read(buf[:])
		}
		complete = resp.Complete()
		if n > 0 || complete {
			u.record.Receiving(buf[:n], complete)
			if !u.write(buf[:n]) {
				return false
			}
		}
		if failure != nil && !complete {
			u.ended(failure)
			return false
		}
	}
	u.mu.Lock()
	u.receiving = false
	u.changed.Broadcast()
	u.mu.Unlock()
	return true
}

// answered notes that an exchange has its response, and what it does to the
// connection.
func (u *upstream) answered(x *exchange, head *engine.Response, complete bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.waiting) > 0 && u.waiting[0] == x {
		u.waiting = u.waiting[1:]
	}
	x.answered, u.receiving = true, !complete
	if head.Framing == engine.FramingTunnel {
		u.tunnel = true
		if isWebSocket(head) {
			u.out, u.in = newMessageReaders(head, &u.proxy.held, u.record.Message)
		}
		u.browser.SetReadDeadline(past) // the client may be waiting for a request
	}
	u.changed.Broadcast()
}

// relay passes on what is not HTTP any more.
func (u *upstream) relay(messages *messageReader) {
	if messages != nil {
		defer messages.close()
	}
	gone := errors.New("the browser is gone")
	err := each(u.conn, func(p []byte) error {
		if messages != nil {
			messages.feed(p)
		} else {
			u.record.Receiving(p, false)
		}
		if !u.write(p) {
			return gone
		}
		u.extend()
		return nil
	})
	if err != gone {
		u.ended(err)
	}
}

// nothing records nothing: the target is out of the scope.
type nothing struct{}

func (nothing) Request(*engine.Request, []byte, []byte, []string)         {}
func (nothing) Exchange() int64                                           { return 0 }
func (nothing) Sending([]byte)                                            {}
func (nothing) Sent(bool)                                                 {}
func (nothing) Response(*engine.Response, []byte, bool, []byte, []string) {}
func (nothing) Receiving([]byte, bool)                                    {}
func (nothing) Message(bool, int, []byte, int64, string)                  {}
func (nothing) Left()                                                     {}
func (nothing) Close(string, string)                                      {}

// Stream is never called: a tunnel out of the scope is not read.
func (nothing) Stream(uint32, []engine.Field, []byte, []string) StreamRecord { return nil }
