package proxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

const (
	// settledTimeout is how long the browser waits for the settings of the target,
	// which it gets as its own. A server sends them first.
	settledTimeout = 5 * time.Second
	// prefaceTimeout is how long a connection without a protocol waits for a client
	// that starts HTTP/2 without a word.
	prefaceTimeout = 2 * time.Second
	// maxStreams bounds the streams of a browser on one connection, when the target
	// takes more.
	maxStreams = 250
)

// The codes that Voight sends on its own.
const (
	codeNone     = 0
	codeInternal = 2
	codeRefused  = 7
	codeCancel   = 8
)

// spoken returns the protocols that Voight speaks among those of a browser, in its
// order.
func spoken(offered []string) (both []string) {
	for _, name := range offered {
		if name == engine.ProtocolHTTP2 || name == engine.ProtocolHTTP1 {
			both = append(both, name)
		}
	}
	return both
}

// startsHTTP2 tells whether what comes is the preface of HTTP/2. It reads no more
// than that, and all of it stays to be read.
func startsHTTP2(conn *peeked) bool {
	for {
		n := min(len(conn.first), len(engine.Preface))
		if string(conn.first[:n]) != engine.Preface[:n] {
			return false
		}
		if n == len(engine.Preface) {
			return true
		}
		buf := make([]byte, 4<<10)
		got, err := conn.Conn.Read(buf)
		conn.first = append(conn.first, buf[:got]...)
		if err != nil {
			return false
		}
	}
}

// startsWithSettings tells whether a server that speaks first does so in HTTP/2: its
// settings do not have to wait for those of the client.
func startsWithSettings(first []byte) bool {
	const head = 9 // of a frame: its length, its type, its flags, its stream
	return len(first) >= head && first[0] == 0 && (int(first[1])<<8+int(first[2]))%6 == 0 && first[3] == 4 && bytes.Equal(first[4:head], make([]byte, 5))
}

// A relayed is a connection in HTTP/2 on both sides. Each has its own numbers,
// windows and tables: a stream of the browser is one of the target, and a message
// passes field by field.
type relayed struct {
	proxy   *Proxy
	to      target
	route   *Route
	record  Record
	browser *engine.Session
	target  *engine.Session

	// opening gives the numbers of the target in the order in which the streams then
	// start.
	opening sync.Mutex
	started chan struct{} // closed once the last one numbered has started

	mu      sync.Mutex
	over    bool // the target is gone
	streams sync.WaitGroup
	numbers map[uint32]uint32 // of the browser, by those of the target
	passed  uint32            // the last one of the browser that is over, and was not refused
}

// relayStreams serves a browser that speaks HTTP/2 with a target that does too,
// until one of them ends.
func (c *client) relayStreams(to target, route *Route, conn *engine.Conn, opened Connection) {
	defer route.Release()
	first := make(chan struct{})
	close(first)
	r := &relayed{proxy: c.proxy, to: to, route: route, started: first, numbers: map[uint32]uint32{}}
	r.target = conn.Session()
	r.record = route.Open(opened)
	wire := c.wire
	stop := context.AfterFunc(route.Context, func() {
		conn.Close()
		wire.Close()
	})
	defer stop()

	most := uint32(maxStreams)
	if r.target.Settled(settledTimeout) == nil {
		if n, limited := r.target.MaxStreams(); limited {
			most = min(most, max(n, 1))
		}
	}
	r.browser = engine.NewSession(c.conn, engine.SessionOptions{MaxStreams: most})
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		r.follow(c)
	}()
	placed := first
	broken := "" // by the browser
	for {
		st, err := r.browser.Accept()
		if err != nil {
			var wrong *engine.LinkError
			if errors.As(err, &wrong) {
				broken = "the browser broke HTTP/2 (" + wrong.Code + "): " + wrong.Reason
				c.proxy.backend.Report(ReportUnreadable, to.host, broken)
			}
			break
		}
		r.mu.Lock()
		if r.over {
			r.mu.Unlock()
			break
		}
		after := placed
		placed = make(chan struct{})
		x := &stream{relayed: r, near: st, before: after, placed: placed}
		r.streams.Go(x.serve)
		r.mu.Unlock()
	}
	r.browser.Close() // the streams of a browser that left are cut
	r.streams.Wait()
	ended := r.target.Err()
	r.target.Close()
	<-gone
	outcome, reason := string(engine.OutcomeClosed), broken
	if ended != nil {
		outcome, reason = endOf(ended)
		if away := r.target.GoAway(); reason == "" && away != nil && away.Number() != codeNone {
			reason = away.Error()
		}
	}
	if cause := r.cancelled(); cause != nil {
		outcome, reason = string(engine.OutcomeCancelled), cause.Error()
	}
	r.record.Close(outcome, reason)
}

// follow tells the browser how the target ends the connection, as it does.
func (r *relayed) follow(c *client) {
	var seen *engine.GoAway
	for {
		away, err := r.target.NextGoAway(seen)
		if err != nil {
			r.targetGone(c, err)
			return
		}
		seen = away
		r.browser.Leave(r.lastFor(away.Last), away.Number(), away.Debug)
	}
}

// lastFor is the number for the browser of the last stream that a target takes.
func (r *relayed) lastFor(last uint32) uint32 {
	if last >= math.MaxInt32 {
		return math.MaxInt32 // it only says that the end is near
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	most := r.passed
	for far, near := range r.numbers {
		if far <= last {
			most = max(most, near)
		}
	}
	return most
}

// targetGone closes the connection of the browser as the target closed its own,
// once what it said has gone through.
func (r *relayed) targetGone(c *client, err error) {
	r.mu.Lock()
	r.over = true
	r.mu.Unlock()
	r.streams.Wait()
	if r.cancelled() != nil || errors.Is(err, net.ErrClosed) {
		return // this side closes it
	}
	outcome, reason := endOf(err)
	switch outcome {
	case string(engine.OutcomeFailed):
		r.proxy.backend.Report(ReportUnreachable, r.to.host, reason)
	case string(engine.OutcomeReset):
		c.reset()
		return
	}
	c.wire.SetDeadline(time.Now().Add(lingerTimeout))
	closeWrite(c.conn)
	closeWrite(c.wire)
}

// cancelled is why Voight cuts the connection, if it does.
func (r *relayed) cancelled() error {
	for _, ctx := range []context.Context{r.route.Context, r.proxy.ctx} {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
	}
	return nil
}

// endOf names the way a connection to a target in HTTP/2 ended.
func endOf(err error) (outcome, reason string) {
	if outcome = outcomeOf(err); outcome == string(engine.OutcomeFailed) {
		reason = why(err)
	}
	return outcome, reason
}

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
	m := message{fields: head.Fields, end: head.End}
	req := engine.ParseListedRequest(engine.List(head.Fields, nil, nil), head.End)
	x.asked = asked{x.to.host, req.Method.String(), pathOf(req)}
	first, body := x.route.Rules().matching(onRequest, x.asked, &req.Message, 0)
	pause := x.route.pause(x.asked)
	var problem error
	give := func() {}
	if (len(body) > 0 || pause != nil) && !m.end {
		place()
		var held int
		held, problem = x.hold(&m, x.near, body, onRequest, "")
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
	x.heads(&m, first, onRequest)
	x.proxy.tell(x.to.host, m.notes)
	told := func(int64, string) {}
	switch {
	case pause != nil && problem != nil:
		m.notes = append(m.notes, noteNotHeld(problem))
	case pause != nil:
		var here bool
		if told, here = x.pause(pause, &m, head.Fields); !here {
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

func (r *relayed) connection() Connection {
	return Connection{Scheme: r.to.scheme, Host: r.to.host, Port: r.to.port, Protocol: engine.ProtocolHTTP2}
}

// open starts the stream of the target, once it is recorded.
func (x *stream) open(m *message, place func()) bool {
	started := make(chan struct{})
	defer close(started)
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
	x.record = x.relayed.record.Stream(far.ID(), m.fields, m.original, m.notes)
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
		case x.cancelled() != nil:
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
	*m = message{fields: head.Fields, end: head.End}
	first, body := x.route.Rules().matching(onResponse, x.asked, &resp.Message, resp.Status)
	if len(body) > 0 && strings.HasPrefix(contentType(&resp.Message), "text/event-stream") {
		for i := range body {
			m.notes = append(m.notes, body[i].noteFailed(errors.New("a stream of events has no end")))
		}
		body = nil
	}
	reserved := 0
	release := func() { x.proxy.held.give(reserved); reserved = 0 }
	defer release()
	var received []byte
	if len(body) > 0 && !m.end {
		reserved, _ = x.hold(m, x.far, body, onResponse, x.asked.method)
		received = m.held
	}
	came := m.trailers
	x.heads(m, first, onResponse)
	x.proxy.tell(x.to.host, m.notes)
	x.record.Response(head, m.original, m.notes)
	ended := m.end
	if len(received) > 0 || ended {
		x.record.Receiving(received, came, ended)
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
	*m, received = message{}, nil // the rest may take long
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

// A message is what the rules see of a request or a response of HTTP/2, and may
// change.
type message struct {
	fields   []engine.Field
	body     []byte // the part to write with the head
	trailers []engine.Field
	end      bool // nothing follows
	// held is the body as it came, when a rule waited for it.
	held []byte
	// original, or what the browser gets for a response, is the other form of the
	// message when a rule changed it: a listing, with its body when that changed.
	original []byte
	notes    []string
}

// hold reads a body whole and applies rules to it, if any. It returns what it takes
// from the budget, and why the body is not whole.
func (x *stream) hold(m *message, from *engine.Stream, rules []compiled, on, method string) (reserved int, problem error) {
	from.SetReadDeadline(time.Now().Add(ruleTimeout))
	held, problem := hold(from, from.Ended, &x.proxy.held)
	from.SetReadDeadline(time.Time{})
	m.body, m.held = held, held
	if m.end = from.Ended(); m.end {
		m.trailers = from.Trailers()
	}
	if problem != nil {
		if errors.Is(problem, os.ErrDeadlineExceeded) {
			problem = fmt.Errorf("the body did not end within %v", ruleTimeout)
		}
		for i := range rules {
			m.notes = append(m.notes, rules[i].noteFailed(problem))
		}
		return cap(held), problem
	}
	if len(rules) == 0 {
		return cap(held), nil
	}
	before := engine.List(m.fields, m.trailers, held)
	changed, notes := applyBody(rules, before, method, true)
	m.notes = append(m.notes, notes...)
	if !bytes.Equal(changed, before) {
		fields, trailers, body, err := engine.ReadListing(changed)
		if err != nil {
			return cap(held), nil // what a listing writes, it reads
		}
		m.fields, m.trailers, m.body = fields, trailers, body
		if m.original = before; on == onResponse {
			m.original = changed
		}
	}
	return cap(held), nil
}

// heads applies the rules on the first line and the headers.
func (x *stream) heads(m *message, rules []compiled, on string) {
	if len(rules) == 0 {
		return
	}
	before := engine.List(m.fields, nil, nil)
	changed, notes := applyHead(rules, before, true)
	m.notes = append(m.notes, notes...)
	if bytes.Equal(changed, before) {
		return
	}
	fields, _, _, err := engine.ReadListing(changed)
	if err != nil {
		return
	}
	bodyChanged := m.original != nil
	m.fields = fields
	switch {
	case on == onRequest && !bodyChanged:
		m.original = before
	case on == onResponse && bodyChanged:
		m.original = engine.List(m.fields, m.trailers, m.body)
	case on == onResponse:
		m.original = slices.Clone(changed)
	}
}
