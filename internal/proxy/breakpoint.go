package proxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// A Pause holds a request until someone decides what leaves. It returns at once when
// the context ends: the browser is gone.
type Pause func(context.Context, Paused) Released

// A Paused is a request that waits, whole, as it would leave.
type Paused struct {
	Scheme string
	Host   string
	Port   int
	// Protocol is that of the target. The request is a listing in HTTP/2.
	Protocol string
	Request  []byte
}

// Released is what a [Pause] decided.
type Released struct {
	// Request is what leaves instead, which [CheckRequest] accepts. It is nil for a
	// request that leaves as it was.
	Request []byte
	// Done is called once: with the number of the exchange once it is recorded, 0 when
	// it is not, or with the reason why nothing leaves.
	Done func(exchange int64, problem string)
}

// Check returns a condition in its usual form.
func (w When) Check() (When, error) {
	c, err := Rule{On: onRequest, Part: partHeader, Name: "x", Action: actionAdd, If: w}.compile()
	return c.If, err
}

// Accepts reports whether a condition without a type accepts a request.
func (w When) Accepts(host, method, path string) bool {
	return w.accepts(asked{host, method, path}, nil, 0)
}

// CheckRequest tells whether bytes are one whole request. What the browser waits for is
// one answer: with less or more, it would get that of another request.
func CheckRequest(request []byte, protocol string) error {
	if protocol == engine.ProtocolHTTP2 {
		_, _, _, err := engine.ReadListing(request)
		return err
	}
	in := engine.NewRequestReader(bytes.NewReader(request))
	req, err := in.ReadRequest()
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return errors.New("the head has no end: a blank line is missing")
	case err != nil:
		return errors.New(why(err))
	}
	if _, err := io.Copy(io.Discard, req); err != nil || !req.Complete() {
		return errors.New("the body is shorter than its head says")
	}
	if left, _ := io.Copy(io.Discard, in); left > 0 {
		return fmt.Errorf("%d bytes follow the end that its head gives", left)
	}
	return nil
}

func (r *Route) pause(to asked) Pause {
	if r.Break == nil || r.OutOfScope {
		return nil
	}
	return r.Break(to.method, to.path)
}

var errBrowserLeft = errors.New("the browser left while a breakpoint held the request")

// noteHeld is what the history keeps of a breakpoint.
func noteHeld(since time.Time, changed bool) string {
	note := fmt.Sprintf("a breakpoint held the request for %.1f s", time.Since(since).Seconds())
	if changed {
		note += " and changed it"
	}
	return note
}

func noteNotHeld(err error) string { return "a breakpoint did not hold the request: " + err.Error() }

// pause holds a request, and returns early when the browser leaves.
func (c *client) pause(hold Pause, request Paused) (released Released, left bool) {
	ctx, cancel := context.WithCancel(c.up.route.Context)
	defer cancel()
	defer context.AfterFunc(c.proxy.ctx, cancel)()
	var mu sync.Mutex
	over := false
	watching := make(chan struct{})
	go func() {
		defer close(watching)
		for {
			err := c.in.Wait()
			mu.Lock()
			if err == nil || over {
				mu.Unlock()
				return // the next request is there, or this one goes on
			}
			if !isTimeout(err) {
				mu.Unlock()
				cancel()
				return
			}
			c.conn.SetReadDeadline(time.Time{}) // the target ended, which does not matter yet
			mu.Unlock()
		}
	}()
	released = hold(ctx, request)
	mu.Lock()
	over = true
	c.conn.SetReadDeadline(past)
	mu.Unlock()
	<-watching
	left = ctx.Err() != nil
	c.conn.SetReadDeadline(time.Time{})
	if c.up.interrupts() {
		c.conn.SetReadDeadline(past)
	}
	return released, left
}

// spent reports whether the target ended the connection with nothing left to say.
func (u *upstream) spent() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.over && len(u.waiting) == 0 && !u.receiving && !u.tunnel
}

// reopen connects again to a target that closed while a request was held: many do so
// after a few seconds, and nothing of the request had left.
func (c *client) reopen(request []byte) error {
	old := c.up
	c.up = nil
	old.close(string(engine.OutcomeClosed), "")
	c.conn.SetReadDeadline(time.Time{})
	ctx, cancel := context.WithTimeout(old.route.Context, openTimeout)
	defer cancel()
	conn, err := engine.Dial(ctx, c.proxy.backend.Dial, old.destination)
	if err != nil {
		c.unreachable(old.route, old.opened, request, err)
		old.route.Release()
		c.refuse(502, "Bad Gateway", why(err))
		return err
	}
	opened := old.opened
	opened.Info = conn.Info()
	c.start(old.to, old.destination, old.route, conn, opened)
	return nil
}

// again is a destination for another connection that speaks the same version: the
// browser has its own already.
func again(to engine.Target) engine.Target {
	if to.TLS != nil {
		to.TLS = to.TLS.Clone()
		to.TLS.NextProtos = slices.DeleteFunc(slices.Clone(to.TLS.NextProtos), func(p string) bool { return p == engine.ProtocolHTTP2 })
	}
	return to
}

// pause holds a request on a stream. It returns false when the browser left.
func (x *stream) pause(hold Pause, m *message, came []engine.Field) (done func(int64, string), ok bool) {
	ctx, cancel := context.WithCancel(x.route.Context)
	defer cancel()
	defer context.AfterFunc(x.proxy.ctx, cancel)()
	over := make(chan struct{})
	defer close(over)
	go func() {
		select {
		case <-x.near.Cut():
			cancel()
		case <-over:
		}
	}()
	var trailers []engine.Field // as they came
	if x.near.Ended() {
		trailers = x.near.Trailers()
	}
	since, request := time.Now(), engine.List(m.fields, m.trailers, m.body)
	released := hold(ctx, Paused{Scheme: x.to.scheme, Host: x.to.host, Port: x.to.port, Protocol: engine.ProtocolHTTP2, Request: request})
	if ctx.Err() != nil {
		released.Done(0, errBrowserLeft.Error())
		if x.cancelled() == nil {
			x.route.Unsent(x.connection(), request, errBrowserLeft.Error())
		}
		return nil, false
	}
	changed := released.Request != nil && !bytes.Equal(released.Request, request)
	if changed {
		if fields, after, body, err := engine.ReadListing(released.Request); err == nil {
			m.fields, m.trailers, m.body = fields, after, body
			if bytes.Equal(body, m.held) && slices.Equal(after, trailers) {
				m.original = engine.List(came, nil, nil)
			} else {
				m.original = engine.List(came, trailers, m.held)
			}
		}
	}
	m.notes = append(m.notes, noteHeld(since, changed))
	return released.Done, true
}
