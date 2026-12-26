package engine

import (
	"sort"
	"time"
)

// A Transcript is what one connection carried in both directions. [Run] reads
// its results from one; a caller that kept the bytes, through an [Observer] for
// example, reads them the same way.
type Transcript struct {
	Sent, Received []byte
	// Writes and Arrivals date the bytes, in their order. Without them the
	// messages have no times.
	Writes   []Write
	Arrivals []Arrival
	// Expected is how many responses were asked for, interim ones not counted.
	// What comes after them is left over. A negative number stands for all, up to
	// [MaxResponses] or to a 101.
	Expected int
	// Closed is true when the peer closed the connection, which ends a body
	// without a length.
	Closed bool
}

// An Arrival dates bytes received.
type Arrival struct {
	// End is the offset just after the bytes in [Transcript.Received]. They start
	// at the end of the arrival before.
	End int
	At  time.Time
}

// A Reading is what a [Transcript] says.
type Reading struct {
	// Exchanges pairs the nth request with the nth response.
	Exchanges []Exchange
	// Unparsed is the end of the bytes sent that belongs to no request: blank
	// lines, what went in a tunnel without a response, or what follows
	// [MaxRequests] requests.
	Unparsed []byte
	// Leftover is what came after the last response expected, and LeftoverAt when
	// it started to come.
	Leftover   []byte
	LeftoverAt time.Time
}

// Read finds the requests and the responses, and pairs them.
func (t *Transcript) Read() Reading {
	var r Reading
	requests, rest := ParseRequests(t.Sent)
	r.Unparsed = rest
	for _, req := range requests {
		req.Start, req.End = t.write(int(req.Offset)).Start, t.write(int(req.Offset)+len(req.Raw)-1).End
		r.Exchanges = append(r.Exchanges, Exchange{Request: req})
	}
	final, at := 0, 0
	tunnel, doubt := false, false
	room := maxListed
	for read := 0; read < MaxResponses && (t.Expected < 0 || final < t.Expected); read++ {
		if isBlankLines(t.Received[at:]) {
			break
		}
		method := ""
		if final < len(requests) {
			method = requests[final].Method.String()
		}
		resp, _ := parseResponse(t.Received[at:], method, &room)
		resp.Offset = int64(at)
		resp.Start, resp.End = t.receivedAt(at), t.receivedAt(at+len(resp.Raw)-1)
		if resp.Framing == FramingClose {
			resp.Complete = t.Closed
		}
		at += len(resp.Raw)
		doubt = doubt || resp.AmbiguousFraming()
		if final == len(r.Exchanges) {
			r.Exchanges = append(r.Exchanges, Exchange{})
		}
		if resp.Interim() {
			r.Exchanges[final].Interim = append(r.Exchanges[final].Interim, resp)
			continue
		}
		r.Exchanges[final].Response = resp
		tunnel = resp.Framing == FramingTunnel
		final++
		if t.Expected < 0 && resp.Status == 101 {
			break // what follows is in another protocol
		}
	}
	if at < len(t.Received) {
		r.Leftover, r.LeftoverAt = t.Received[at:], t.receivedAt(at)
	}
	// An interim response that came in the tunnel shows that it carries HTTP.
	carriesHTTP := len(r.Exchanges) > final && len(r.Exchanges[final].Interim) > 0
	if tunnel && len(requests) >= final && !carriesHTTP {
		// What was sent after the last request answered went in the tunnel. Read
		// alone, that request is not judged on the bytes that follow.
		request := r.Exchanges[final-1].Request
		end := int(request.Offset) + len(request.Raw)
		alone, _ := ParseRequest(request.Raw)
		request.Notices = alone.Notices
		r.Exchanges, requests, r.Unparsed = r.Exchanges[:final], requests[:final], t.Sent[end:]
	}
	doubt = doubt || len(requests) != final || !tunnel && !isBlankLines(r.Unparsed) || len(r.Leftover) > 0 && !tunnel
	for _, req := range requests {
		doubt = doubt || req.AmbiguousFraming()
	}
	for i := range r.Exchanges {
		e := &r.Exchanges[i]
		if e.Response != nil {
			e.Assumed = doubt || e.Request == nil || e.Response.Start.Before(e.Request.Start)
		}
	}
	return r
}

// write returns the write that sent the byte at offset, the zero one when it is
// unknown.
func (t *Transcript) write(offset int) Write {
	i := sort.Search(len(t.Writes), func(i int) bool { return t.Writes[i].Offset+t.Writes[i].Len > offset })
	if i == len(t.Writes) {
		return Write{}
	}
	return t.Writes[i]
}

// receivedAt returns when the byte at offset came.
func (t *Transcript) receivedAt(offset int) time.Time {
	i := sort.Search(len(t.Arrivals), func(i int) bool { return t.Arrivals[i].End > offset })
	if i == len(t.Arrivals) {
		return time.Time{}
	}
	return t.Arrivals[i].At
}

// An Observer follows a [Sequence] while it runs, for a caller that must not
// lose what already happened if its process dies. Its methods are called from
// several goroutines, on the path of the sends and the reads: they must return at
// once. The number is the index of the connection in the sequence.
type Observer interface {
	// Opened is called for each connection before the first step of any.
	Opened(connection int, info ConnInfo)
	// Wrote is called after each write, with the index of its step.
	Wrote(connection, step int, write Write)
	// Received is called with the bytes that came, in their order. data is valid
	// during the call only.
	Received(connection int, data []byte, at time.Time)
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
