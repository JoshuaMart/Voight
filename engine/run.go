package engine

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Run plays a sequence over connections opened with the caller's dialer, and
// returns once all of them are closed.
//
// A timeout, a connection cut, or a send that failed is a result, not an error.
// The error is a [*SequenceError] or a [*DialError], in which case the result is
// nil and no step ran, or the cause of ctx when it ended first, in which case the
// result holds what was done until then.
func Run(ctx context.Context, dial DialFunc, sequence Sequence) (*Result, error) {
	if dial == nil {
		return nil, errors.New("engine: no dialer")
	}
	if err := sequence.check(); err != nil {
		return nil, err
	}
	timeout := sequence.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	limit := sequence.MaxReceived
	if limit == 0 {
		limit = DefaultMaxReceived
	}
	running, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	conns, err := dialAll(running, dial, &sequence)
	if err != nil {
		return nil, err
	}
	gates := newGates(sequence.Connections)
	players := make([]*player, len(conns))
	for i, conn := range conns {
		players[i] = &player{
			ctx: running, caller: ctx, conn: conn, plan: sequence.Connections[i], gates: gates,
			inbox: inbox{limit: limit, changed: make(chan struct{})},
		}
	}
	// Whatever blocks, a write included, ends with the sequence.
	stop := context.AfterFunc(running, func() {
		for _, conn := range conns {
			conn.abort()
		}
	})
	defer stop()

	result := &Result{Start: time.Now(), Connections: make([]ConnectionResult, len(players))}
	var wg sync.WaitGroup
	for i, p := range players {
		wg.Go(func() { result.Connections[i] = p.play() })
	}
	wg.Wait()
	result.End = time.Now()
	if ctx.Err() != nil {
		return result, context.Cause(ctx)
	}
	return result, nil
}

// dialAll opens every connection, or none.
func dialAll(ctx context.Context, dial DialFunc, sequence *Sequence) ([]*Conn, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	conns := make([]*Conn, len(sequence.Connections))
	var first error
	var once sync.Once
	var wg sync.WaitGroup
	for i, c := range sequence.Connections {
		wg.Go(func() {
			conn, err := Dial(ctx, dial, sequence.Target)
			if err == nil {
				conns[i] = conn
				return
			}
			once.Do(func() {
				var failed *DialError
				if errors.As(err, &failed) {
					failed.Connection = c.ID
				}
				first = err
				cancel()
			})
		})
	}
	wg.Wait()
	if first == nil {
		return conns, nil
	}
	for _, conn := range conns {
		if conn != nil {
			conn.abort()
		}
	}
	return nil, first
}

// A gate opens once, after a number of arrivals.
type gate struct {
	open    chan struct{}
	missing atomic.Int32
}

func (g *gate) arrive() {
	if g.missing.Add(-1) == 0 {
		close(g.open)
	}
}

// gates holds the signals and barriers of a sequence. The maps do not change
// while it runs.
type gates struct{ signals, barriers map[string]*gate }

func newGates(connections []Connection) gates {
	g := gates{signals: map[string]*gate{}, barriers: map[string]*gate{}}
	for _, c := range connections {
		for _, step := range c.Steps {
			switch step := step.(type) {
			case Signal:
				if g.signals[step.Name] == nil {
					signal := &gate{open: make(chan struct{})}
					signal.missing.Store(1) // later ones go below zero
					g.signals[step.Name] = signal
				}
			case Barrier:
				if g.barriers[step.Name] == nil {
					g.barriers[step.Name] = &gate{open: make(chan struct{})}
				}
				g.barriers[step.Name].missing.Add(1)
			}
		}
	}
	return g
}

// A player runs the steps of one connection.
type player struct {
	ctx    context.Context // ends with the sequence
	caller context.Context // the caller's, which may end first
	conn   *Conn
	plan   Connection
	gates  gates
	inbox  inbox

	sent     []byte
	writes   []Write
	taken    int   // final responses that the reads got
	missing  int   // final responses that the last read did not get
	writeErr error // why nothing more can be sent
	closed   bool  // by a step
}

func (p *player) play() ConnectionResult {
	reader := make(chan struct{})
	go func() {
		defer close(reader)
		p.inbox.receive(p.conn, p.endOf)
	}()
	steps := make([]StepResult, len(p.plan.Steps))
	for i, step := range p.plan.Steps {
		r := &steps[i]
		r.Start = time.Now()
		if p.ctx.Err() != nil {
			r.Outcome = OutcomeSkipped
		} else {
			p.run(step, r)
		}
		r.End = time.Now()
	}
	p.close()
	<-reader
	return p.result(steps)
}

func (p *player) run(step Step, r *StepResult) {
	switch step := step.(type) {
	case Send:
		p.send(step, r)
	case Read:
		p.read(step, r)
	case Sleep:
		if r.Outcome = p.wait(nil, step.Duration, true); r.Outcome == OutcomeTimeout && p.ctx.Err() == nil {
			r.Outcome = OutcomeComplete
		}
	case Signal:
		p.gates.signals[step.Name].arrive()
		r.Outcome = OutcomeComplete
	case Wait:
		r.Outcome = p.wait(p.gates.signals[step.Name].open, step.Timeout, step.Timeout > 0)
	case Barrier:
		barrier := p.gates.barriers[step.Name]
		barrier.arrive()
		r.Outcome = p.wait(barrier.open, step.Timeout, step.Timeout > 0)
	case Close:
		p.close()
		r.Outcome = OutcomeComplete
	}
}

// wait blocks until done, the end of the sequence, or the timeout when bounded.
func (p *player) wait(done <-chan struct{}, timeout time.Duration, bounded bool) Outcome {
	var expired <-chan time.Time
	if bounded {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		expired = timer.C
	}
	select {
	case <-done:
		return OutcomeComplete
	case <-expired:
		return OutcomeTimeout
	case <-p.ctx.Done():
		return p.endOf()
	}
}

// endOf is the outcome of what the end of the sequence interrupts, or complete
// while it runs.
func (p *player) endOf() Outcome {
	switch {
	case p.ctx.Err() == nil:
		return OutcomeComplete
	case p.caller.Err() != nil:
		return OutcomeCancelled
	}
	return OutcomeTimeout
}

func (p *player) send(step Send, r *StepResult) {
	start := 0
	for i := 0; i <= len(step.Split); i++ {
		if i > 0 && step.Gap > 0 {
			if outcome := p.wait(nil, step.Gap, true); p.ctx.Err() != nil {
				r.Outcome = outcome
				return
			}
		}
		if outcome, err := p.sendable(); outcome != OutcomeComplete {
			r.Outcome, r.Err = outcome, err
			if i == 0 {
				r.Outcome = OutcomeSkipped
			}
			return
		}
		end := len(step.Data)
		if i < len(step.Split) {
			end = step.Split[i]
		}
		w := Write{Offset: len(p.sent), Start: time.Now()}
		n, err := p.conn.Write(step.Data[start:end])
		w.Len, w.End = n, time.Now()
		p.sent = append(p.sent, step.Data[start:start+n]...)
		p.writes = append(p.writes, w)
		r.Writes = append(r.Writes, w)
		if err != nil {
			p.writeErr = err
			r.Outcome, r.Err = p.classify(err), err
			return
		}
		start = end
	}
	r.Outcome = OutcomeComplete
}

// errClosedByStep is why a send after a [Close] is skipped.
var errClosedByStep = errors.New("engine: the connection was closed by a step")

// sendable tells whether a write may still reach the peer.
func (p *player) sendable() (Outcome, error) {
	if p.closed {
		return OutcomeSkipped, errClosedByStep
	}
	if p.writeErr != nil {
		return p.classify(p.writeErr), p.writeErr
	}
	p.inbox.mu.Lock()
	defer p.inbox.mu.Unlock()
	if p.inbox.ended && p.inbox.outcome != OutcomeLimit {
		return p.inbox.outcome, p.inbox.err
	}
	return OutcomeComplete, nil
}

// classify is the outcome of a connection that failed with err.
func (p *player) classify(err error) Outcome {
	if end := p.endOf(); end != OutcomeComplete {
		return end
	}
	return outcomeOf(err)
}

func outcomeOf(err error) Outcome {
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return OutcomeClosed
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE), errors.Is(err, syscall.ECONNABORTED):
		return OutcomeReset
	}
	return OutcomeFailed
}

func (p *player) read(step Read, r *StepResult) {
	goal := p.taken + step.Responses
	var expired <-chan time.Time
	if step.Timeout > 0 {
		timer := time.NewTimer(step.Timeout)
		defer timer.Stop()
		expired = timer.C
	}
	for r.Outcome == "" {
		p.inbox.mu.Lock()
		complete, ended, changed := p.inbox.complete, p.inbox.ended, p.inbox.changed
		outcome, err := p.inbox.outcome, p.inbox.err
		p.inbox.mu.Unlock()
		switch {
		case complete >= goal:
			r.Outcome = OutcomeComplete
		case ended && p.closed && outcome == OutcomeComplete:
			r.Outcome, r.Err = OutcomeClosed, errClosedByStep
		case ended:
			r.Outcome, r.Err = outcome, err
		default:
			select {
			case <-changed:
				continue
			case <-expired:
				r.Outcome = OutcomeTimeout
			case <-p.ctx.Done():
				r.Outcome = p.endOf()
			}
		}
		r.Responses = min(complete, goal) - p.taken
	}
	p.taken += r.Responses
	p.missing = step.Responses - r.Responses
}

func (p *player) close() {
	if !p.closed {
		p.closed = true
		p.inbox.closing.Store(true)
		p.conn.Close()
	}
}

// An inbox receives what a connection sends, from its opening to its end, and
// records when each response came.
type inbox struct {
	limit   int64
	closing atomic.Bool // the connection is closed on our side

	mu       sync.Mutex
	changed  chan struct{} // closed and replaced when the fields below change
	data     []byte        // everything received
	segments []segment
	complete int // final responses received whole
	ended    bool
	outcome  Outcome
	err      error
	endedAt  time.Time
}

// A segment is the place of one response in the bytes received.
type segment struct {
	start, end int
	from, to   time.Time
	method     string // of the request it was read as an answer to
	interim    bool
	tunnel     bool
	complete   bool
}

// receive reads the connection until its end. endOf tells whether the sequence
// itself ended.
func (in *inbox) receive(conn *Conn, endOf func() Outcome) {
	err := in.readAll(conn)
	outcome := outcomeOf(err)
	switch {
	case errors.Is(err, errLimit) || errors.Is(err, ErrHeadTooLarge):
		outcome = OutcomeLimit
	case errors.Is(err, io.EOF):
		outcome, err = OutcomeClosed, nil
	case outcome == OutcomeFailed && endOf() != OutcomeComplete:
		outcome, err = endOf(), nil
	case outcome == OutcomeFailed && in.closing.Load():
		outcome, err = OutcomeComplete, nil
	}
	in.update(func() {
		in.ended, in.outcome, in.err, in.endedAt = true, outcome, err, time.Now()
	})
}

var errLimit = errors.New("engine: the peer sent more than what the sequence keeps")

func (in *inbox) readAll(conn *Conn) error {
	buf := make([]byte, readSize)
	for {
		stream, err := conn.ReadResponse()
		if err != nil {
			// What came of a head stays in the results.
			if rest := conn.Buffered(); len(rest) > 0 {
				s := segment{start: len(in.data), from: conn.arrivedAt(conn.consumed), to: conn.last, method: conn.requests.method()}
				if e := in.add(s, rest); e != nil {
					return e
				}
			}
			return err
		}
		head := stream.Head
		s := segment{
			start: len(in.data), from: head.Start, to: head.End, method: stream.Method(),
			interim: head.Interim(), tunnel: head.Framing == FramingTunnel, complete: stream.Complete(),
		}
		if err := in.add(s, head.Raw); err != nil {
			return err
		}
		for !stream.Complete() {
			n, err := stream.Read(buf)
			if e := in.extend(buf[:n], stream); e != nil {
				return e
			}
			if err != nil && err != io.EOF {
				if conn.readErr != nil {
					return conn.readErr
				}
				return err
			}
		}
	}
}

// add records a response with its first bytes.
func (in *inbox) add(s segment, data []byte) error {
	if len(in.segments) >= MaxResponses {
		return errLimit
	}
	var err error
	in.update(func() {
		err = in.append(data)
		s.end = len(in.data)
		s.complete = s.complete && err == nil
		in.segments = append(in.segments, s)
		in.count(s)
	})
	return err
}

// extend records more bytes of the last response.
func (in *inbox) extend(data []byte, stream *ResponseStream) error {
	var err error
	in.update(func() {
		err = in.append(data)
		s := &in.segments[len(in.segments)-1]
		s.end, s.to = len(in.data), stream.End()
		s.complete = stream.Complete() && err == nil
		in.count(*s)
	})
	return err
}

func (in *inbox) count(s segment) {
	if s.complete && !s.interim {
		in.complete++
	}
}

func (in *inbox) append(data []byte) error {
	if room := in.limit - int64(len(in.data)); int64(len(data)) > room {
		in.data = append(in.data, data[:room]...)
		return errLimit
	}
	in.data = append(in.data, data...)
	return nil
}

func (in *inbox) update(change func()) {
	in.mu.Lock()
	defer in.mu.Unlock()
	complete := in.complete
	change()
	if in.complete != complete || in.ended {
		close(in.changed)
		in.changed = make(chan struct{})
	}
}

// result builds the overlay of what was sent and received. Both the steps and
// the reader are over.
func (p *player) result(steps []StepResult) ConnectionResult {
	in := &p.inbox
	r := ConnectionResult{
		ID: p.plan.ID, Info: p.conn.Info(), Steps: steps, Sent: p.sent,
		Outcome: in.outcome, EndedAt: in.endedAt, Err: in.err,
	}
	expected := p.taken + p.missing
	requests, rest := p.requests(expected)
	r.Unparsed = rest
	for _, req := range requests {
		req.Start, req.End = p.sentAt(int(req.Offset)), p.sentAt(int(req.Offset)+len(req.Raw)-1)
		r.Exchanges = append(r.Exchanges, Exchange{Request: req})
	}
	// The responses asked for are read, and what comes after them is left over.
	final, taken := 0, 0
	tunnel, responsesInDoubt := false, false
	for _, s := range in.segments {
		if final >= expected {
			break
		}
		resp, _ := ParseResponse(slices.Clip(in.data[s.start:s.end]), s.method)
		resp.Offset, resp.Start, resp.End, resp.Complete = int64(s.start), s.from, s.to, s.complete
		responsesInDoubt = responsesInDoubt || resp.AmbiguousFraming()
		if final == len(r.Exchanges) {
			r.Exchanges = append(r.Exchanges, Exchange{})
		}
		exchange := &r.Exchanges[final]
		if s.interim {
			exchange.Interim = append(exchange.Interim, resp)
		} else {
			exchange.Response = resp
			tunnel = resp.Framing == FramingTunnel
			final++
		}
		taken = s.end
	}
	if taken < len(in.data) {
		r.Leftover = in.data[taken:]
		for _, s := range in.segments {
			if s.start == taken {
				r.LeftoverAt = s.from
			}
		}
	}
	doubt := responsesInDoubt || len(requests) != final || len(r.Leftover) > 0 && !tunnel
	for _, req := range requests {
		doubt = doubt || req.AmbiguousFraming()
	}
	for i := range r.Exchanges {
		e := &r.Exchanges[i]
		if e.Response != nil {
			early := e.Request == nil || e.Response.Start.Before(e.Request.Start)
			e.Assumed = doubt || early
		}
	}
	return r
}

// requests reads the requests in the bytes sent. When the last response opened a
// tunnel, what was sent after its request went in the tunnel.
func (p *player) requests(expected int) (requests []*Request, rest []byte) {
	requests, rest = ParseRequests(p.sent)
	final, tunnel := 0, false
	for _, s := range p.inbox.segments {
		if final < expected && !s.interim {
			final++
			tunnel = s.tunnel
		}
	}
	if !tunnel || len(requests) < final {
		return requests, rest
	}
	// Read alone, the last request is not judged on the bytes of the tunnel.
	offset := requests[final-1].Offset
	last, _ := ParseRequest(requests[final-1].Raw)
	last.Offset = offset
	requests[final-1] = last
	return requests[:final], p.sent[int(offset)+len(last.Raw):]
}

// sentAt returns when the byte at offset was written.
func (p *player) sentAt(offset int) time.Time {
	for _, w := range p.writes {
		if offset < w.Offset+w.Len {
			return w.Start
		}
	}
	return time.Time{}
}
