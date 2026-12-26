package proxy

import (
	"errors"
	"fmt"
	"io"
	"net"
	"sync"

	"github.com/JoshuaMart/voight/engine"
)

// A stream is one of the browser, and that of the target which answers it.
type stream struct {
	*relayed
	near, far *engine.Stream
	record    StreamRecord
	asked     asked
	// placed tells that the next stream of the browser may take its number, and before
	// that the last one did: the target gets them in the order of the browser. A
	// request that waits for its body lets the others pass.
	before, placed chan struct{}

	once    sync.Once
	outcome string // why it was cut
	reason  string
}

// A StreamRecord receives what happens on a stream, as a [Record] does. One
// goroutine may report the request while another reports the response.
type StreamRecord interface {
	// Sending is a piece of the body about to leave, or the trailers.
	Sending(data []byte, trailers []engine.Field)
	// Exchange is its number, 0 when it is not recorded.
	Exchange() int64
	Sent(complete bool)
	// Response is a head received, interim or not. changed is the listing of what the
	// browser gets instead.
	Response(head engine.StreamHead, changed []byte, notes []string)
	// Receiving is a piece of the body received, or its end with the trailers.
	Receiving(data []byte, trailers []engine.Field, end bool)
	// Close ends the record. reset is why a side ended the stream, if one did.
	Close(outcome, reset string)
}

// serve passes a request and its answer on.
func (x *stream) serve() {
	place := sync.OnceFunc(func() { close(x.placed) })
	defer place()
	head, err := x.near.ReadHead()
	if err != nil {
		return // it was cut before anything came
	}
	if head.Truncated {
		x.refuse(head, fmt.Sprintf("the head of a request is larger than %d KB: HTTP/2 cannot pass it unread", engine.MaxHead>>10))
		return
	}
	m := newMessage(head)
	req := engine.ParseListedRequest(engine.List(head.Fields, nil, nil), head.End)
	x.asked = asked{x.to.host, req.Method.String(), pathOf(req)}
	first, body := x.route.Rules().matching(onRequest, x.asked, &req.Message, 0)
	pause := x.route.pause(x.asked)
	var problem error
	give := func() {}
	if (len(body) > 0 || pause != nil) && !m.end {
		place()
		var held int
		held, problem = x.hold(&m, x.near, body, "")
		give = sync.OnceFunc(func() { x.proxy.held.give(held) })
		defer give()
		if x.near.Err() != nil {
			return
		}
	} else if pause != nil {
		place()
	} else {
		select {
		case <-x.before:
		case <-x.near.Cut():
			return
		}
	}
	m.heads(first)
	x.proxy.tell(x.to.host, m.notes)
	told := func(int64, string) {}
	switch {
	case pause != nil && problem != nil:
		m.notes = append(m.notes, noteNotHeld(problem))
	case pause != nil:
		var here bool
		if told, here = x.pause(pause, &m); !here {
			return
		}
	}
	if !x.open(&m, place) {
		problem := "the target takes no more requests on this connection"
		if x.record != nil {
			problem = "the request could not start: " + x.outcome
		}
		told(0, problem)
		return
	}
	told(x.record.Exchange(), "")
	defer x.forget()

	done := make(chan struct{})
	watching := make(chan struct{})
	go func() {
		defer close(watching)
		x.watch(done)
	}()
	uploaded := make(chan struct{})
	go func() {
		defer close(uploaded)
		x.request(&m)
		m = message{} // the answer may last for hours
		give()
	}()
	answered := x.answer()
	if answered {
		// A target may answer before the end of a request, and ends the stream when it
		// wants no more of it.
		<-uploaded
		var reset *engine.StreamError
		if errors.As(x.far.Err(), &reset) {
			x.once.Do(func() {
				x.reason = reset.Reason
				x.near.Reset(reset.Code)
			})
		}
	}
	close(done)
	<-watching
	<-uploaded
	if x.outcome == "" {
		x.outcome = string(engine.OutcomeComplete)
	}
	x.record.Close(x.outcome, x.reason)
}

// refuse ends a stream that cannot go to its target.
func (x *stream) refuse(head engine.StreamHead, reason string) {
	x.near.Reset(codeInternal)
	x.route.Unsent(x.connection(), engine.List(head.Fields, nil, nil), reason)
	x.proxy.backend.Report(ReportUnreadable, x.to.host, reason)
}

// open starts the stream of the target, once it is recorded.
func (x *stream) open(m *message, place func()) bool {
	started := make(chan struct{})
	defer close(started)
	original := m.other(onRequest) // a large one must not make the next streams wait
	x.opening.Lock()
	far, err := x.target.Reserve(x.near.Cut())
	if err != nil {
		x.opening.Unlock()
		if errors.Is(err, engine.ErrNoStream) {
			x.near.Reset(codeRefused) // nothing left: the browser may ask elsewhere
		}
		return false
	}
	before := x.started
	x.started = started
	x.mu.Lock()
	x.numbers[far.ID()] = x.near.ID()
	x.mu.Unlock()
	x.opening.Unlock()
	place()

	x.far = far
	x.record = x.relayed.record.Stream(far.ID(), m.fields, original, m.notes)
	<-before
	end := m.end && len(m.body) == 0 && len(m.trailers) == 0
	if err := far.Start(m.fields, end); err != nil {
		x.cut(err, true)
		x.record.Close(x.outcome, x.reason)
		x.forget()
		return false
	}
	return true
}

func (x *stream) forget() {
	away := x.target.GoAway()
	x.mu.Lock()
	defer x.mu.Unlock()
	delete(x.numbers, x.far.ID())
	if away == nil || x.far.ID() <= away.Last {
		x.passed = max(x.passed, x.near.ID())
	}
}

// watch cuts a side when the other one is.
func (x *stream) watch(done chan struct{}) {
	near, far := x.near.Cut(), x.far.Cut()
	for {
		select {
		case <-near:
			x.cut(x.near.Err(), false)
			return
		case <-far:
			// The end of the request is of no use. What the target said before still goes
			// to the browser.
			x.near.SetReadDeadline(past)
			far = nil
		case <-done:
			return
		}
	}
}

// cut ends a stream that a side has cut, and tells the other one. The first call
// says why.
func (x *stream) cut(err error, target bool) {
	x.once.Do(func() {
		var reset *engine.StreamError
		isReset := errors.As(err, &reset)
		if isReset {
			x.reason = reset.Reason
		}
		switch {
		case x.proxy.cancelled(x.route) != nil:
			x.outcome = string(engine.OutcomeCancelled)
		case !target:
			x.outcome = outcomeClientClosed
		case isReset && reset.Local:
			x.outcome = string(engine.OutcomeFailed) // it broke the rules
		case isReset:
			x.outcome = string(engine.OutcomeReset)
		default:
			x.outcome, _ = endOf(err)
		}
		code := uint32(codeCancel)
		if isReset {
			code = reset.Code
		}
		switch {
		case !target:
			x.far.Reset(code)
		case isReset:
			x.near.Reset(code)
		}
		// Else the connection of the browser ends as that of the target did.
	})
}

// request passes the rest of a request on.
func (x *stream) request(m *message) {
	send := func(data []byte, trailers []engine.Field) bool {
		x.record.Sending(data, trailers)
		_, err := x.far.Write(data)
		return err == nil
	}
	complete := false
	defer func() { x.record.Sent(complete) }()
	if len(m.body) > 0 && !send(m.body, nil) {
		return
	}
	if m.end {
		complete = true
		if len(m.body)+len(m.trailers) > 0 {
			if len(m.trailers) > 0 {
				x.record.Sending(nil, m.trailers)
			}
			complete = x.far.End(m.trailers) == nil
		}
		return
	}
	buf := buffers.Get().(*[32 << 10]byte)
	defer buffers.Put(buf)
	for {
		n, err := x.near.Read(buf[:])
		switch {
		case n > 0:
			if !send(buf[:n], nil) {
				return
			}
		case errors.Is(err, io.EOF):
			trailers := x.near.Trailers()
			if len(trailers) > 0 {
				x.record.Sending(nil, trailers)
			}
			complete = x.far.End(trailers) == nil
			return
		case err != nil:
			return // the watch knows why
		}
	}
}

// answer passes the responses on. It returns whether the last one went whole.
func (x *stream) answer() bool {
	var m message
	for {
		head, err := x.far.ReadHead()
		if err != nil {
			x.cut(err, true)
			return false
		}
		if head.Truncated {
			x.record.Response(head, nil, nil)
			x.far.Reset(codeInternal)
			x.cut(x.far.Err(), true)
			x.proxy.backend.Report(ReportUnreadable, x.to.host, fmt.Sprintf("the head of a response is larger than %d KB: HTTP/2 cannot pass it unread", engine.MaxHead>>10))
			return false
		}
		resp := engine.ParseListedResponse(engine.List(head.Fields, nil, nil), x.asked.method, head.End)
		if resp.Interim() && !head.End {
			x.record.Response(head, nil, nil)
			if x.near.WriteHead(head.Fields, false) != nil {
				x.cut(x.nearErr(), false)
				return false
			}
			continue
		}
		return x.respond(&m, head, resp)
	}
}

// nearErr is why the browser takes nothing more.
func (x *stream) nearErr() error {
	if err := x.near.Err(); err != nil {
		return err
	}
	return net.ErrClosed
}

func (x *stream) respond(m *message, head engine.StreamHead, resp *engine.Response) bool {
	*m = newMessage(head)
	first, body := x.route.Rules().matching(onResponse, x.asked, &resp.Message, resp.Status)
	if problem := endless(&resp.Message); problem != nil {
		m.notes, body = allFailed(body, problem), nil
	}
	reserved := 0
	release := func() { x.proxy.held.give(reserved); reserved = 0 }
	defer release()
	if len(body) > 0 && !m.end {
		reserved, _ = x.hold(m, x.far, body, x.asked.method)
	}
	m.heads(first)
	x.proxy.tell(x.to.host, m.notes)
	x.record.Response(head, m.other(onResponse), m.notes)
	ended := m.end
	if len(m.came.body) > 0 || ended {
		x.record.Receiving(m.came.body, m.came.trailers, ended)
	}
	end := ended && len(m.body)+len(m.trailers) == 0
	err := x.near.WriteHead(m.fields, end)
	if err == nil && len(m.body) > 0 {
		_, err = x.near.Write(m.body)
	}
	if err == nil && ended && !end {
		err = x.near.End(m.trailers)
	}
	if err != nil {
		x.cut(x.nearErr(), false)
		return false
	}
	if ended {
		return true
	}
	*m = message{} // the rest may take long
	release()

	buf := buffers.Get().(*[32 << 10]byte)
	defer buffers.Put(buf)
	for {
		n, err := x.far.Read(buf[:])
		switch {
		case n > 0:
			x.record.Receiving(buf[:n], nil, false)
			_, err = x.near.Write(buf[:n])
		case errors.Is(err, io.EOF):
			trailers := x.far.Trailers()
			x.record.Receiving(nil, trailers, true)
			if x.near.End(trailers) != nil {
				x.cut(x.nearErr(), false)
				return false
			}
			return true
		default:
			x.cut(err, true)
			return false
		}
		if err != nil {
			x.cut(x.nearErr(), false)
			return false
		}
	}
}
