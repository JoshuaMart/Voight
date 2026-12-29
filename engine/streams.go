package engine

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"golang.org/x/net/http2"
)

// Streams returns the number of the stream that each step opens, and 0 for those
// that open none by themselves. The first one is 1, and each is above those that
// raw frames before it use.
func (c *Connection) Streams() []uint32 {
	all := make([]uint32, len(c.Steps))
	next := uint32(1)
	used := func(stream uint32) {
		if stream%2 == 1 && stream >= next {
			next = stream + 2
		}
	}
	var raw rawReader
	for i, step := range c.Steps {
		if _, ok := step.(Submit); ok {
			all[i] = next
			next += 2
		}
		for _, stream := range raw.streams(step) {
			used(stream)
		}
	}
	return all
}

// A rawReader finds the streams that raw frames open.
type rawReader struct {
	rest []byte // the start of a frame, which the next bytes complete
}

// streams returns those that a step opens. The steps are given in their order.
func (r *rawReader) streams(step Step) (all []uint32) {
	switch step := step.(type) {
	case Submit:
		r.rest = nil
	case Frames:
		r.rest = nil
		for _, f := range step.Frames {
			if f.Type == FrameHeaders {
				all = append(all, f.Stream)
			}
		}
	case Send:
		var parts []StreamPart
		parts, r.rest = ReadStreams(slices.Concat(r.rest, step.Data))
		for _, p := range parts {
			if p.Kind == PartHead {
				all = append(all, p.Stream)
			}
		}
	}
	return all
}

// A StreamLimitError is a sequence that holds more requests than the peer accepts
// at once on a connection. No step ran.
type StreamLimitError struct {
	// Connection is the ID of the connection.
	Connection string
	// Limit is what the peer accepts, and Held what the sequence asks for.
	Limit uint32
	Held  int
}

// Error implements error.
func (e *StreamLimitError) Error() string {
	return fmt.Sprintf("engine: connection %q holds %d requests at once, and the target accepts %d streams (SETTINGS_MAX_CONCURRENT_STREAMS)", e.Connection, e.Held, e.Limit)
}

// A streamPlayer runs the steps of one connection of HTTP/2.
type streamPlayer struct {
	pace
	conn     *Conn
	link     *link
	plan     Connection
	streams  []uint32 // of the steps
	opens    rawReader
	inbox    streamInbox
	number   int
	observer Observer
	follower StreamObserver // the same, or nil

	held   []ending
	closed bool
}

// An ending is what a stream lacks to be whole.
type ending struct {
	stream   uint32
	data     []byte
	trailers []Field
}

// pingTimeout bounds the wait for the answer to a ping.
const pingTimeout = time.Second

// maxSegment is what a TCP segment holds on most paths, some room left.
const maxSegment = 1300

// newStreamPlayer starts HTTP/2 on a connection, and waits for the settings of the
// peer.
func newStreamPlayer(own pace, conn *Conn, sequence *Sequence, i int, limit int64) (runner, error) {
	plan := sequence.Connections[i]
	p := &streamPlayer{
		pace: own, conn: conn, plan: plan, streams: plan.Streams(), number: i, observer: sequence.Observer,
		link: newLink(conn.stream, true),
	}
	p.follower, _ = sequence.Observer.(StreamObserver)
	p.inbox = streamInbox{player: p, limit: limit, changed: make(chan struct{}), opened: map[uint32]bool{}, final: map[uint32]bool{}, lost: map[uint32]string{}, whole: map[uint32]bool{}, owed: map[uint32]int{}}
	p.link.handler, p.link.keep = &p.inbox, true
	p.link.start(conn.stream, http2.Setting{ID: http2.SettingEnablePush, Val: 0})
	select {
	case <-p.link.settled:
	case <-p.link.over:
		conn.abort()
		p.link.wait()
		err := p.link.reason()
		if own.ctx.Err() != nil {
			err = own.ctx.Err()
		}
		return nil, &DialError{Address: sequence.Target.Address(), After: lasted(err, conn.info.DialStart), Err: fmt.Errorf("HTTP/2 did not start: %w", err)}
	}
	held, most := 0, 0
	for _, step := range plan.Steps {
		switch step := step.(type) {
		case Submit:
			if step.Hold {
				held++
				most = max(most, held)
			}
		case Release:
			held = 0
		}
	}
	p.link.mu.Lock()
	accepted, limited := p.link.maxStreams, p.link.limited
	p.link.mu.Unlock()
	if limited && uint32(most) > accepted {
		conn.abort()
		p.link.wait()
		return nil, &StreamLimitError{Connection: plan.ID, Limit: accepted, Held: most}
	}
	return p, nil
}

func (p *streamPlayer) transport() *Conn { return p.conn }

func (p *streamPlayer) play() ConnectionResult {
	steps := p.steps(p.plan.Steps, p.run)
	p.close()
	p.link.wait()
	return p.result(steps)
}

func (p *streamPlayer) run(i int, step Step, r *StepResult) {
	if streams := p.opens.streams(step); len(streams) > 0 && !p.closed {
		p.inbox.open(streams...)
		defer p.inbox.settle()
	}
	switch step := step.(type) {
	case Submit:
		p.submit(i, step, r)
	case Release:
		p.release(i, step, r)
	case Frames:
		var data []byte
		for _, f := range step.Frames {
			data = f.Append(data)
		}
		p.raw(i, Send{Data: data}, r)
	case Send:
		p.raw(i, step, r)
	case Read:
		p.read(step, r)
	case Close:
		p.close()
		r.Outcome = OutcomeComplete
	default:
		r.Outcome = p.pause(step)
	}
}

func (p *streamPlayer) close() {
	if !p.closed {
		p.closed = true
		p.inbox.closing.Store(true)
		p.conn.Close()
	}
}

// sendable tells whether a write may still reach the peer.
func (p *streamPlayer) sendable() (Outcome, error) {
	if p.closed {
		return OutcomeSkipped, errClosedByStep
	}
	if err := p.link.reason(); err != nil {
		return p.classify(err), err
	}
	return OutcomeComplete, nil
}

// refused fills the result of a step that sends nothing, and reports whether it
// does.
func (p *streamPlayer) refused(r *StepResult) bool {
	outcome, err := p.sendable()
	if outcome == OutcomeComplete {
		return false
	}
	r.Outcome, r.Err = OutcomeSkipped, err
	return true
}

// sent waits for a packet and notes its write. It returns false when it failed.
func (p *streamPlayer) sent(i int, packet *packet, r *StepResult) bool {
	<-packet.done
	if packet.write.Len > 0 {
		r.Writes = append(r.Writes, packet.write)
		if p.observer != nil {
			p.observer.Wrote(p.number, i, packet.write)
		}
	}
	if packet.err != nil {
		r.Outcome, r.Err = p.classify(packet.err), packet.err
		return false
	}
	return true
}

// raw writes bytes as they are, cut where the step says.
func (p *streamPlayer) raw(i int, step Send, r *StepResult) {
	p.pieces(step, r, p.sendable, func(piece []byte) bool {
		return p.sent(i, p.link.post(true, func(*http2.Framer) []byte { return piece }), r)
	})
}

func (p *streamPlayer) submit(i int, step Submit, r *StepResult) {
	id, body := p.streams[i], step.Body
	r.Unsent = len(body)
	if p.refused(r) {
		return
	}
	r.Stream = id
	last := ending{stream: id, trailers: step.Trailers}
	if step.Hold && len(step.Trailers) == 0 && len(body) > 0 {
		last.data, body = body[len(body)-1:], body[:len(body)-1]
	}
	r.Unsent = len(body)
	ends := !step.Hold && len(body) == 0 && len(step.Trailers) == 0
	p.link.open(id)
	p.inbox.open(id)
	defer p.inbox.settle()
	head := p.link.post(false, func(f *http2.Framer) []byte {
		p.link.writeHead(f, id, step.Fields, ends)
		return nil
	})
	for len(body) > 0 {
		n := min(len(body), p.link.frameSize(), maxTogether)
		if !step.IgnoreWindow {
			var outcome Outcome
			var err error
			if n, outcome, err = p.reserve(id, len(body)); outcome != OutcomeComplete {
				if head == nil || p.sent(i, head, r) {
					r.Outcome, r.Err = outcome, err
				}
				return
			}
		}
		piece := body[:n]
		ends = n == len(body) && !step.Hold && len(step.Trailers) == 0
		packet := p.link.post(false, func(f *http2.Framer) []byte {
			f.WriteData(id, ends, piece)
			return nil
		})
		// The head and the start of the body leave together.
		if head != nil {
			if !p.sent(i, head, r) {
				return
			}
			head = nil
		}
		if !p.sent(i, packet, r) {
			return
		}
		body = body[n:]
		r.Unsent = len(body)
	}
	if head != nil && !p.sent(i, head, r) {
		return
	}
	switch {
	case step.Hold:
		p.held = append(p.held, last)
	case len(step.Trailers) > 0:
		packet := p.link.post(false, func(f *http2.Framer) []byte { return p.endings(f, []ending{last}) })
		if !p.sent(i, packet, r) {
			return
		}
	}
	r.Outcome = OutcomeComplete
}

// errWindow is a body that the peer does not let come.
var errWindow = errors.New("engine: the peer lets no more of the body come: its window is closed")

// reserve waits until the peer lets some bytes come.
func (p *streamPlayer) reserve(id uint32, want int) (int, Outcome, error) {
	for {
		p.inbox.mu.Lock()
		news, reason, answered := p.inbox.changed, p.inbox.lost[id], p.inbox.whole[id]
		p.inbox.mu.Unlock()
		if reason != "" {
			return 0, OutcomeReset, errors.New("engine: the peer ended the stream with " + reason)
		}
		n, room := p.link.reserve(id, want)
		if n > 0 {
			return n, OutcomeComplete, nil
		}
		if answered {
			return 0, OutcomeClosed, errors.New("engine: the peer answered before the end of the body, and lets no more of it come")
		}
		select {
		case <-room:
		case <-news:
		case <-p.link.over:
			err := p.link.reason()
			return 0, p.classify(err), err
		case <-p.ctx.Done():
			return 0, p.endOf(), errWindow
		}
	}
}

// endings writes the ends of streams.
func (p *streamPlayer) endings(f *http2.Framer, all []ending) []byte {
	for _, e := range all {
		if len(e.trailers) > 0 {
			p.link.writeHead(f, e.stream, e.trailers, true)
		} else {
			f.WriteData(e.stream, true, e.data)
		}
	}
	return nil
}

func (p *streamPlayer) release(i int, step Release, r *StepResult) {
	if p.refused(r) {
		return
	}
	settle := step.Settle
	if settle == 0 {
		settle = DefaultSettle
	}
	if settle > 0 {
		if outcome := p.wait(nil, settle, true); p.ctx.Err() != nil {
			r.Outcome = outcome
			return
		}
	}
	// The peer reads in order: once it answers, all that was sent before is there.
	timer := time.NewTimer(pingTimeout)
	defer timer.Stop()
	select {
	case <-p.link.askPing():
	case <-timer.C:
		r.Err = errors.New("engine: the peer did not answer a ping: nothing tells that the requests were there before their ends")
	case <-p.link.over:
	case <-p.ctx.Done():
	}
	if err := r.Err; p.refused(r) {
		return
	} else {
		r.Err = err
	}
	var ends []ending
	gone := 0
	for _, e := range p.held {
		if len(e.data) > 0 {
			_, outcome, err := p.reserve(e.stream, len(e.data))
			if outcome != OutcomeComplete && outcome != OutcomeReset && outcome != OutcomeClosed {
				r.Outcome, r.Err = outcome, err
				return
			}
			if outcome == OutcomeReset {
				gone++
				continue
			}
		} else if p.inbox.resetBy(e.stream) != "" {
			gone++
			continue
		}
		ends = append(ends, e)
		if p.inbox.answered(e.stream) {
			r.Early++
		}
	}
	p.held = nil
	if gone > 0 {
		r.Err = fmt.Errorf("engine: the peer had reset %d of the streams before their end", gone)
	}
	if len(ends) == 0 {
		r.Outcome = OutcomeReset
		return
	}
	packet := p.link.post(true, func(f *http2.Framer) []byte { return p.endings(f, ends) })
	if !p.sent(i, packet, r) {
		return
	}
	size := packet.write.Len
	if p.conn.info.TLS != nil {
		const record = 29 // what TLS adds to one, at most with the usual ciphers
		size += record * (1 + size/(16<<10))
	}
	r.Released, r.Packets = len(ends), (size+maxSegment-1)/maxSegment
	r.Outcome = OutcomeComplete
}

// read waits for responses. A stream that was reset will not have one.
func (p *streamPlayer) read(step Read, r *StepResult) {
	p.await(step.Responses, step.Timeout, p.closed, p.inbox.arrived, r)
	r.Responses = p.inbox.take(step.Responses)
	if r.Outcome == OutcomeComplete && r.Responses < step.Responses {
		r.Outcome = OutcomeReset
		r.Err = fmt.Errorf("engine: %d streams were reset by the peer", step.Responses-r.Responses)
	}
}

func (p *streamPlayer) result(steps []StepResult) ConnectionResult {
	in, l := &p.inbox, p.link
	written := Transcript{Sent: l.sent, Writes: l.writes}
	parts, places, read := readStreams(l.sent)
	for i := range parts {
		parts[i].Start, parts[i].At = written.write(places[i][0]).Start, written.write(places[i][1]-1).End
	}
	transcript := StreamTranscript{Sent: parts, Received: in.parts}
	r := ConnectionResult{
		ID: p.plan.ID, Info: p.conn.Info(), Steps: steps, Sent: l.sent, Reading: transcript.Read(),
		Outcome: in.outcome, EndedAt: in.endedAt, Err: in.err, GoAway: in.away,
	}
	r.Unparsed = l.sent[read:]
	if r.Err == nil && in.away != nil && in.away.code != 0 {
		r.Err = in.away
	}
	return r
}
