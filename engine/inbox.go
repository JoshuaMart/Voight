package engine

import (
	"errors"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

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

func (in *streamInbox) arrived() arrived {
	in.mu.Lock()
	defer in.mu.Unlock()
	return arrived{responses: in.settled(), ended: in.isOver, outcome: in.outcome, err: in.err, changed: in.changed}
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
