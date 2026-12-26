package engine

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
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

// A StreamTranscript is what the streams of a connection of HTTP/2 carried, each
// way and in its order. [Run] reads its results from one; a caller that kept the
// parts, through a [StreamObserver] for example, reads them the same way.
type StreamTranscript struct{ Sent, Received []StreamPart }

// Read makes an exchange of each stream, in the order of their first bytes.
func (t *StreamTranscript) Read() Reading {
	type half struct {
		heads      [][]Field
		trailers   []Field
		interim    []StreamPart
		body       []byte
		start, end time.Time
		answers    int // heads that are final
		complete   bool
	}
	type both struct {
		sent, received half
		reset          string
	}
	var order []uint32
	streams := map[uint32]*both{}
	stream := func(id uint32) *both {
		if streams[id] == nil {
			streams[id] = &both{}
			order = append(order, id)
		}
		return streams[id]
	}
	add := func(h *half, p StreamPart, response bool) {
		if p.Kind == PartHead {
			if response && h.answers == 0 && isInterim(p.Fields) && !p.End {
				h.interim = append(h.interim, p)
				return
			}
			if h.answers++; h.answers == 1 {
				h.heads, h.start = append(h.heads, p.Fields), p.Start
			} else {
				h.trailers = append(h.trailers, p.Fields...)
			}
		}
		if h.start.IsZero() {
			h.start = p.Start
		}
		h.body, h.end = append(h.body, p.Data...), p.At
		h.complete = h.complete || p.End
	}
	for _, p := range t.Sent {
		if p.Kind != PartReset {
			add(&stream(p.Stream).sent, p, false)
		}
	}
	for _, p := range t.Received {
		s := stream(p.Stream)
		if p.Kind != PartReset {
			add(&s.received, p, true)
		} else if s.reset == "" {
			s.reset = p.Reason
		}
	}
	var r Reading
	for _, id := range order {
		s := streams[id]
		e := Exchange{Stream: id, Reset: s.reset}
		method := ""
		if q := &s.sent; !q.start.IsZero() || len(q.heads) > 0 || q.body != nil {
			l := newListing(first(q.heads), q.trailers, q.body)
			e.Request = l.request(q.complete)
			e.Request.Start, e.Request.End = q.start, q.end
			method = e.Request.Method.String()
		}
		for _, p := range s.received.interim {
			l := newListing(p.Fields, nil, nil)
			resp := l.response(method, true)
			resp.Start, resp.End = p.Start, p.At
			e.Interim = append(e.Interim, resp)
		}
		if a := &s.received; a.answers > 0 || a.body != nil || a.complete {
			l := newListing(first(a.heads), a.trailers, a.body)
			e.Response = l.response(method, a.complete)
			e.Response.Start, e.Response.End = a.start, a.end
			e.Assumed = e.Request == nil || e.Response.Start.Before(e.Request.Start)
		}
		r.Exchanges = append(r.Exchanges, e)
	}
	return r
}

func first(heads [][]Field) []Field {
	if len(heads) == 0 {
		return nil
	}
	return heads[0]
}

// A StreamObserver is an [Observer] that follows the connections of HTTP/2 too. One
// that is not only gets the writes of these. Those of a [Submit] have its request
// in the form of the wire.
type StreamObserver interface {
	Observer
	// ReceivedPart is called with what came, in its order. The data is valid during the
	// call only.
	ReceivedPart(connection int, part StreamPart)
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
		return nil, &DialError{Address: sequence.Target.Address(), Err: fmt.Errorf("HTTP/2 did not start: %w", err)}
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
	steps := make([]StepResult, len(p.plan.Steps))
	for i, step := range p.plan.Steps {
		r := &steps[i]
		r.Start = time.Now()
		if p.ctx.Err() != nil {
			r.Outcome = OutcomeSkipped
		} else {
			p.run(i, step, r)
		}
		r.End = time.Now()
	}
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
		p.await(step, r)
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
	start := 0
	for cut := 0; cut <= len(step.Split); cut++ {
		if cut > 0 && step.Gap > 0 {
			if outcome := p.wait(nil, step.Gap, true); p.ctx.Err() != nil {
				r.Outcome = outcome
				return
			}
		}
		if p.refused(r) {
			if cut > 0 {
				r.Outcome = p.classify(r.Err)
			}
			return
		}
		end := len(step.Data)
		if cut < len(step.Split) {
			end = step.Split[cut]
		}
		piece := step.Data[start:end]
		if !p.sent(i, p.link.post(true, func(*http2.Framer) []byte { return piece }), r) {
			return
		}
		start = end
	}
	r.Outcome = OutcomeComplete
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

// await waits for responses. A stream that was reset will not have one.
func (p *streamPlayer) await(step Read, r *StepResult) {
	var expired <-chan time.Time
	if step.Timeout > 0 {
		timer := time.NewTimer(step.Timeout)
		defer timer.Stop()
		expired = timer.C
	}
	in := &p.inbox
	for r.Outcome == "" {
		in.mu.Lock()
		settled := in.settled()
		ended, changed, outcome, err := in.isOver, in.changed, in.outcome, in.err
		in.mu.Unlock()
		switch {
		case settled >= step.Responses:
			r.Outcome = OutcomeComplete
		case ended && p.closed && outcome == OutcomeComplete:
			r.Outcome, r.Err = OutcomeClosed, errClosedByStep
		case ended:
			r.Outcome, r.Err = outcome, err
		default:
			select {
			case <-changed:
			case <-expired:
				r.Outcome = OutcomeTimeout
			case <-p.ctx.Done():
				r.Outcome = p.endOf()
			}
		}
	}
	r.Responses = in.take(step.Responses)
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

// A streamInbox keeps what a connection of HTTP/2 sends.
type streamInbox struct {
	player  *streamPlayer
	limit   int64
	closing atomic.Bool // the connection is closed on our side

	owed map[uint32]int // to the windows. It belongs to the goroutine that reads

	mu      sync.Mutex
	changed chan struct{} // closed and replaced when the fields below change
	parts   []StreamPart
	size    int64             // of the parts
	opened  map[uint32]bool   // streams that a step opened
	waiting int               // those that have neither a whole response nor a reset
	unread  [4]int            // the others, until a read takes them: see [streamInbox.end]
	final   map[uint32]bool   // streams whose final head came
	whole   map[uint32]bool   // those whose response came whole
	lost    map[uint32]string // those that will not have one, with the reason
	away    *GoAway
	full    bool
	isOver  bool
	outcome Outcome
	err     error
	endedAt time.Time
}

func (in *streamInbox) update(change func()) {
	in.mu.Lock()
	defer in.mu.Unlock()
	change()
	close(in.changed)
	in.changed = make(chan struct{})
}

// open notes the streams that a step is about to open.
func (in *streamInbox) open(streams ...uint32) {
	in.mu.Lock()
	defer in.mu.Unlock()
	for _, id := range streams {
		if !in.opened[id] && !in.over(id) {
			in.waiting++
		}
		in.opened[id] = true
	}
}

// over tells whether nothing more is to wait for on a stream. The caller holds the
// lock.
func (in *streamInbox) over(stream uint32) bool { return in.whole[stream] || in.lost[stream] != "" }

// The ends that a read takes, in this order.
const (
	ownWhole = iota
	ownLost
	strayWhole // on a stream that no step opened
	strayLost
)

// end notes that a stream has its response, or will not have one. The caller holds
// the lock.
func (in *streamInbox) end(stream uint32, reason string) {
	if in.over(stream) {
		return
	}
	kind := ownWhole
	if in.opened[stream] {
		in.waiting--
	} else {
		kind = strayWhole
	}
	if reason == "" {
		in.whole[stream] = true
	} else {
		in.lost[stream] = reason
		kind++
	}
	in.unread[kind]++
}

// settled is how many ends a read can take. The peer may answer or reset a stream
// that no step opened, such as one that only got a DATA frame: this counts once no
// other is waiting, or a read would end before its response. The caller holds the
// lock.
func (in *streamInbox) settled() int {
	n := in.unread[ownWhole] + in.unread[ownLost]
	if in.waiting == 0 {
		n += in.unread[strayWhole] + in.unread[strayLost]
	}
	return n
}

// take removes the ends that a read gets, and returns how many are responses.
func (in *streamInbox) take(want int) (responses int) {
	in.mu.Lock()
	defer in.mu.Unlock()
	for kind := range in.unread {
		if kind >= strayWhole && in.waiting > 0 {
			break
		}
		n := min(in.unread[kind], want)
		in.unread[kind], want = in.unread[kind]-n, want-n
		if kind == ownWhole || kind == strayWhole {
			responses += n
		}
	}
	return responses
}

// resetBy is why a stream will have no response, or nothing.
func (in *streamInbox) resetBy(stream uint32) string {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.lost[stream]
}

// answered tells whether the final head of a stream came.
func (in *streamInbox) answered(stream uint32) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.final[stream]
}

// partCost is what a part takes beside its bytes.
const partCost = 200

// keep adds a part, unless too much came already.
func (in *streamInbox) keep(p StreamPart, then func()) {
	if in.player.follower != nil {
		in.player.follower.ReceivedPart(in.player.number, p)
	}
	size := int64(len(p.Data)) + partCost
	for _, f := range p.Fields {
		size += int64(len(f.Name) + len(f.Value))
	}
	in.update(func() {
		in.size += size
		if in.full {
			return
		}
		if in.size > in.limit || len(in.whole) >= MaxResponses {
			in.full, in.isOver, in.outcome, in.err, in.endedAt = true, true, OutcomeLimit, errLimit, time.Now()
			return
		}
		p.Data = append([]byte(nil), p.Data...)
		in.parts = append(in.parts, p)
		then()
	})
}

func (in *streamInbox) headers(stream uint32, fields []Field, end, truncated bool, start, at time.Time) {
	if truncated {
		in.update(func() {
			if !in.isOver {
				in.full, in.isOver, in.outcome, in.err, in.endedAt = true, true, OutcomeLimit, ErrHeadTooLarge, time.Now()
			}
		})
		return
	}
	in.keep(StreamPart{Stream: stream, Kind: PartHead, Fields: fields, End: end, Start: start, At: at}, func() {
		in.final[stream] = in.final[stream] || end || !isInterim(fields)
		in.wholeAt(stream, end)
	})
}

// wholeAt notes the end of a response, even of one without a head. The caller holds
// the lock.
func (in *streamInbox) wholeAt(stream uint32, end bool) {
	if end {
		in.end(stream, "")
	}
}

func (in *streamInbox) data(stream uint32, data []byte, size int, end bool, at time.Time) {
	in.keep(StreamPart{Stream: stream, Kind: PartData, Data: data, End: end, Start: at, At: at}, func() { in.wholeAt(stream, end) })
	if in.owed[stream] += size; end {
		delete(in.owed, stream)
	} else if owed := in.owed[stream]; owed >= streamWindow/2 {
		in.player.link.credit(stream, owed)
		in.owed[stream] = 0
	}
}

func (in *streamInbox) goAway(g *GoAway, at time.Time) {
	in.update(func() { in.away = g })
	in.refuse(at)
}

// settle looks at a stream just opened: a GOAWAY may have come before.
func (in *streamInbox) settle() {
	if in.player.link.reason() == nil {
		in.refuse(time.Now())
	}
}

// refuse gives up the streams that a GOAWAY refuses.
func (in *streamInbox) refuse(at time.Time) {
	in.mu.Lock()
	away := in.away
	var refused []uint32
	for id := range in.opened {
		if away != nil && id > away.Last && !in.over(id) {
			refused = append(refused, id)
		}
	}
	in.mu.Unlock()
	slices.Sort(refused)
	for _, id := range refused {
		in.giveUp(id, "GOAWAY "+away.Code, at)
	}
}

func (in *streamInbox) reset(stream uint32, code uint32, at time.Time) {
	in.giveUp(stream, resetReason(code), at)
}

func (in *streamInbox) giveUp(stream uint32, reason string, at time.Time) {
	in.mu.Lock()
	known := in.lost[stream] != ""
	in.mu.Unlock()
	if known {
		return
	}
	in.keep(StreamPart{Stream: stream, Kind: PartReset, Reason: reason, End: true, Start: at, At: at}, func() { in.end(stream, reason) })
}

func (in *streamInbox) ended(err error) {
	outcome := outcomeOf(err)
	p := in.player
	switch {
	case in.closing.Load():
		outcome, err = p.endOf(), nil
	case errors.Is(err, io.EOF):
		outcome, err = OutcomeClosed, nil
	case outcome == OutcomeFailed && p.endOf() != OutcomeComplete:
		outcome, err = p.endOf(), nil
	}
	in.update(func() {
		if !in.isOver {
			in.isOver, in.outcome, in.err, in.endedAt = true, outcome, err, time.Now()
		}
	})
}
