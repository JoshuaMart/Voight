package engine

import (
	"bytes"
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
	// [MaxResponses].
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
	// lines, or what went in a tunnel without a response.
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
		req.Start, req.End = t.sentAt(int(req.Offset)), t.sentAt(int(req.Offset)+len(req.Raw)-1)
		r.Exchanges = append(r.Exchanges, Exchange{Request: req})
	}
	final, at := 0, 0
	tunnel, doubt := false, false
	for read := 0; read < MaxResponses && (t.Expected < 0 || final < t.Expected); read++ {
		if len(bytes.Trim(t.Received[at:], "\r\n")) == 0 {
			break
		}
		method := ""
		if final < len(requests) {
			method = requests[final].Method.String()
		}
		resp, _ := ParseResponse(t.Received[at:], method)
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
	}
	if at < len(t.Received) {
		r.Leftover, r.LeftoverAt = t.Received[at:], t.receivedAt(at)
	}
	if tunnel && len(requests) >= final {
		// What was sent after the last request answered went in the tunnel. Read
		// alone, that request is not judged on the bytes that follow.
		request := r.Exchanges[final-1].Request
		end := int(request.Offset) + len(request.Raw)
		alone, _ := ParseRequest(request.Raw)
		request.Notices = alone.Notices
		r.Exchanges, requests, r.Unparsed = r.Exchanges[:final], requests[:final], t.Sent[end:]
	}
	doubt = doubt || len(requests) != final || len(r.Leftover) > 0 && !tunnel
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

// sentAt returns when the byte at offset was written.
func (t *Transcript) sentAt(offset int) time.Time {
	for _, w := range t.Writes {
		if offset < w.Offset+w.Len {
			return w.Start
		}
	}
	return time.Time{}
}

// receivedAt returns when the byte at offset came.
func (t *Transcript) receivedAt(offset int) time.Time {
	low, high := 0, len(t.Arrivals)
	for low < high {
		if middle := (low + high) / 2; t.Arrivals[middle].End > offset {
			high = middle
		} else {
			low = middle + 1
		}
	}
	if low == len(t.Arrivals) {
		return time.Time{}
	}
	return t.Arrivals[low].At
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
