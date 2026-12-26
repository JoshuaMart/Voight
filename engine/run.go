package engine

import (
	"context"
	"errors"
	"io"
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
	if err := sequence.Check(); err != nil {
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

	gates := newGates(sequence.Connections)
	players, err := openAll(running, dial, &sequence, func(i int, conn *Conn) (runner, error) {
		own := pace{ctx: running, caller: ctx, gates: gates}
		if sequence.Connections[i].Protocol == ProtocolHTTP2 {
			return newStreamPlayer(own, conn, &sequence, i, limit)
		}
		p := &player{
			pace: own, conn: conn, plan: sequence.Connections[i],
			number: i, observer: sequence.Observer,
			inbox: inbox{limit: limit, changed: make(chan struct{})},
		}
		conn.in.received, conn.in.eager = p.received, true
		return p, nil
	})
	if err != nil {
		return nil, err
	}
	if sequence.Observer != nil {
		for i, p := range players {
			sequence.Observer.Opened(i, p.transport().Info())
		}
	}
	// Whatever blocks, a write included, ends with the sequence.
	stop := context.AfterFunc(running, func() {
		for _, p := range players {
			p.transport().abort()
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

// A runner plays the steps of one connection that is open.
type runner interface {
	play() ConnectionResult
	transport() *Conn
}

// openAll opens every connection, or none. begin prepares one just opened.
func openAll(ctx context.Context, dial DialFunc, sequence *Sequence, begin func(i int, conn *Conn) (runner, error)) ([]runner, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	players := make([]runner, len(sequence.Connections))
	var first error
	var once sync.Once
	var wg sync.WaitGroup
	for i, c := range sequence.Connections {
		wg.Go(func() {
			conn, err := dialFor(ctx, dial, sequence.Target, c.Protocol)
			if err == nil {
				// What waits for the peer ends with the others.
				stop := context.AfterFunc(ctx, conn.abort)
				players[i], err = begin(i, conn)
				stop()
			}
			if err == nil {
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
		return players, nil
	}
	for _, p := range players {
		if p != nil {
			p.transport().abort()
		}
	}
	return nil, first
}

// dialFor opens a connection for a protocol.
func dialFor(ctx context.Context, dial DialFunc, target Target, protocol string) (*Conn, error) {
	if protocol != ProtocolHTTP2 || target.Scheme != SchemeHTTPS || target.TLS != nil {
		return Dial(ctx, dial, target)
	}
	target.TLS = TLSConfig(target.Host)
	target.TLS.NextProtos = []string{ProtocolHTTP2}
	conn, err := Dial(ctx, dial, target)
	if err == nil && conn.info.TLS.NegotiatedProtocol != ProtocolHTTP2 {
		conn.abort()
		err = &DialError{Address: target.Address(), Handshake: true, Err: errNoHTTP2}
	}
	return conn, err
}

var errNoHTTP2 = errors.New("the target does not speak HTTP/2")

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

// A pace is what makes the steps of a connection wait.
type pace struct {
	ctx    context.Context // ends with the sequence
	caller context.Context // the caller's, which may end first
	gates  gates
}

// A player runs the steps of one connection.
type player struct {
	pace
	conn  *Conn
	plan  Connection
	inbox inbox

	number   int // in the sequence
	observer Observer

	sent     []byte
	writes   []Write
	taken    int   // final responses that the reads got
	missing  int   // final responses that the last read did not get
	writeErr error // why nothing more can be sent
	closed   bool  // by a step
}

func (p *player) transport() *Conn { return p.conn }

func (p *player) play() ConnectionResult {
	reader := make(chan struct{})
	go func() {
		defer close(reader)
		p.inbox.receive(p.conn, p.endOf)
	}()
	steps := p.steps(p.plan.Steps, p.run)
	p.close()
	<-reader
	return p.result(steps)
}

// received keeps the bytes that came, before anything reads them.
func (p *player) received(data []byte, at time.Time) {
	if p.observer != nil {
		p.observer.Received(p.number, data, at)
	}
	p.inbox.append(data, at)
}

func (p *player) run(i int, step Step, r *StepResult) {
	switch step := step.(type) {
	case Send:
		p.send(i, step, r)
	case Read:
		p.read(step, r)
	case Close:
		p.close()
		r.Outcome = OutcomeComplete
	default:
		r.Outcome = p.pause(step)
	}
}

// steps runs all of them in their order. Those left when the sequence ends are skipped.
func (p *pace) steps(all []Step, run func(i int, step Step, r *StepResult)) []StepResult {
	results := make([]StepResult, len(all))
	for i, step := range all {
		r := &results[i]
		r.Start = time.Now()
		if p.ctx.Err() != nil {
			r.Outcome = OutcomeSkipped
		} else {
			run(i, step, r)
		}
		r.End = time.Now()
	}
	return results
}

// pause runs a step that does nothing on the connection.
func (p *pace) pause(step Step) Outcome {
	switch step := step.(type) {
	case Sleep:
		if outcome := p.wait(nil, step.Duration, true); p.ctx.Err() != nil {
			return outcome
		}
	case Signal:
		p.gates.signals[step.Name].arrive()
	case Wait:
		return p.wait(p.gates.signals[step.Name].open, step.Timeout, step.Timeout > 0)
	case Barrier:
		barrier := p.gates.barriers[step.Name]
		barrier.arrive()
		return p.wait(barrier.open, step.Timeout, step.Timeout > 0)
	}
	return OutcomeComplete
}

// wait blocks until done, the end of the sequence, or the timeout when bounded.
func (p *pace) wait(done <-chan struct{}, timeout time.Duration, bounded bool) Outcome {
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
func (p *pace) endOf() Outcome {
	switch {
	case p.ctx.Err() == nil:
		return OutcomeComplete
	case p.caller.Err() != nil:
		return OutcomeCancelled
	}
	return OutcomeTimeout
}

// pieces writes the bytes of a step, cut where it says. sendable tells whether a write
// may still reach the peer, and write fills the result when it fails.
func (p *pace) pieces(step Send, r *StepResult, sendable func() (Outcome, error), write func(piece []byte) bool) {
	start := 0
	for i := 0; i <= len(step.Split); i++ {
		if i > 0 && step.Gap > 0 {
			if outcome := p.wait(nil, step.Gap, true); p.ctx.Err() != nil {
				r.Outcome = outcome
				return
			}
		}
		if outcome, err := sendable(); outcome != OutcomeComplete {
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
		if !write(step.Data[start:end]) {
			return
		}
		start = end
	}
	r.Outcome = OutcomeComplete
}

func (p *player) send(number int, step Send, r *StepResult) {
	p.pieces(step, r, p.sendable, func(piece []byte) bool {
		w := Write{Offset: len(p.sent), Start: time.Now()}
		n, err := p.conn.Write(piece)
		w.Len, w.End = n, time.Now()
		p.sent = append(p.sent, piece[:n]...)
		p.writes = append(p.writes, w)
		r.Writes = append(r.Writes, w)
		if p.observer != nil {
			p.observer.Wrote(p.number, number, w)
		}
		if err != nil {
			p.writeErr = err
			r.Outcome, r.Err = p.classify(err), err
			return false
		}
		return true
	})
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
func (p *pace) classify(err error) Outcome {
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

// An arrived is what came on a connection, as a read sees it.
type arrived struct {
	responses int
	ended     bool // nothing more will come, for the reason below
	outcome   Outcome
	err       error
	changed   <-chan struct{} // closed when the rest is out of date
}

// await waits for a number of responses. It returns those that were there when it
// ended, for the reason in r. closed is a connection that a step closed.
func (p *pace) await(goal int, timeout time.Duration, closed bool, look func() arrived, r *StepResult) int {
	var expired <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		expired = timer.C
	}
	for {
		now := look()
		switch {
		case now.responses >= goal:
			r.Outcome = OutcomeComplete
		case now.ended && closed && now.outcome == OutcomeComplete:
			r.Outcome, r.Err = OutcomeClosed, errClosedByStep
		case now.ended:
			r.Outcome, r.Err = now.outcome, now.err
		default:
			select {
			case <-now.changed:
				continue
			case <-expired:
				r.Outcome = OutcomeTimeout
			case <-p.ctx.Done():
				r.Outcome = p.endOf()
			}
		}
		return now.responses
	}
}

func (p *player) read(step Read, r *StepResult) {
	goal := p.taken + step.Responses
	complete := p.await(goal, step.Timeout, p.closed, p.inbox.arrived, r)
	r.Responses = min(complete, goal) - p.taken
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

// maxArrivals bounds the dates kept for a peer that sends byte by byte. The
// bytes after are given the date of the last one.
const maxArrivals = 1 << 16

// An inbox keeps what a connection sends, from its opening to its end.
type inbox struct {
	limit   int64
	closing atomic.Bool // the connection is closed on our side

	// data and arrivals belong to the goroutine that reads.
	data     []byte
	arrivals []Arrival
	full     bool // the peer sent more than the limit
	// peerEnded is an end that came before we closed, seen with a last response.
	peerEnded bool

	mu       sync.Mutex
	changed  chan struct{} // closed and replaced when the fields below change
	complete int           // final responses received whole
	ended    bool
	outcome  Outcome
	err      error
	endedAt  time.Time
}

func (in *inbox) arrived() arrived {
	in.mu.Lock()
	defer in.mu.Unlock()
	return arrived{responses: in.complete, ended: in.ended, outcome: in.outcome, err: in.err, changed: in.changed}
}

func (in *inbox) append(data []byte, at time.Time) {
	if room := in.limit - int64(len(in.data)); int64(len(data)) > room {
		data, in.full = data[:room], true
	}
	in.data = append(in.data, data...)
	if n := len(in.arrivals); n == maxArrivals {
		in.arrivals[n-1].End = len(in.data)
	} else {
		in.arrivals = append(in.arrivals, Arrival{End: len(in.data), At: at})
	}
}

// receive reads the connection until its end. endOf tells whether the sequence
// itself ended.
func (in *inbox) receive(conn *Conn, endOf func() Outcome) {
	err := in.readAll(conn)
	outcome := outcomeOf(err)
	switch {
	case errors.Is(err, errLimit) || errors.Is(err, ErrHeadTooLarge):
		outcome = OutcomeLimit
	case in.closing.Load() && !in.peerEnded:
		// Whatever the error: with TLS, the peer may close in answer to us.
		outcome, err = endOf(), nil
	case errors.Is(err, io.EOF):
		outcome, err = OutcomeClosed, nil
	case outcome == OutcomeFailed && endOf() != OutcomeComplete:
		outcome, err = endOf(), nil
	}
	in.update(func() {
		in.ended, in.outcome, in.err, in.endedAt = true, outcome, err, time.Now()
	})
}

var errLimit = errors.New("engine: the peer sent more than what the sequence keeps")

// readAll counts the responses until the end of the connection, which it
// returns.
func (in *inbox) readAll(conn *Conn) error {
	buf := make([]byte, readSize)
	for range MaxResponses {
		stream, err := conn.ReadResponse()
		for err == nil && !stream.Complete() && !in.full {
			if _, err = stream.Read(buf); err == io.EOF {
				err = nil // the end of the body, not of the connection
			} else if err != nil && conn.in.readErr != nil {
				err = conn.in.readErr
			}
		}
		switch {
		case in.full:
			return errLimit
		case err != nil:
			return err
		case !stream.Head.Interim():
			// The sequence may close as soon as it knows of this response.
			in.peerEnded = in.peerEnded || conn.in.readErr != nil && !in.closing.Load()
			in.update(func() { in.complete++ })
		}
	}
	return errLimit
}

func (in *inbox) update(change func()) {
	in.mu.Lock()
	defer in.mu.Unlock()
	change()
	close(in.changed)
	in.changed = make(chan struct{})
}

// result reads what was sent and received. Both the steps and the reader are
// over.
func (p *player) result(steps []StepResult) ConnectionResult {
	in := &p.inbox
	transcript := Transcript{
		Sent: p.sent, Received: in.data, Writes: p.writes, Arrivals: in.arrivals,
		Expected: p.taken + p.missing, Closed: in.outcome == OutcomeClosed,
	}
	return ConnectionResult{
		ID: p.plan.ID, Info: p.conn.Info(), Steps: steps, Sent: p.sent, Reading: transcript.Read(),
		Outcome: in.outcome, EndedAt: in.endedAt, Err: in.err,
	}
}
