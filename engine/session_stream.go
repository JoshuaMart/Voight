package engine

import (
	"io"
	"os"
	"sync"
	"time"

	"golang.org/x/net/http2"
)

// Start sends the head of the request of a stream that was reserved, as
// [Session.Open] does.
func (st *Stream) Start(fields []Field, end bool) error {
	st.mu.Lock()
	if st.err != nil {
		defer st.mu.Unlock()
		return st.err
	}
	st.idle = false
	p := st.start(fields, end)
	st.mu.Unlock()
	<-p.done
	return p.err
}

func (st *Stream) start(fields []Field, end bool) *packet {
	link := st.session.link
	st.closed = end
	return link.post(false, func(f *http2.Framer) []byte {
		link.windows[st.id] = link.initial
		link.writeHead(f, st.id, fields, end)
		return nil
	})
}

// A StreamHead is a block of headers that came on a stream.
type StreamHead struct {
	Fields []Field
	// End is true when no body follows.
	End bool
	// Truncated is true when the block was larger than [MaxHead]: Fields has its
	// beginning only.
	Truncated bool
	// Start and At are when the first and last bytes came.
	Start, At time.Time
}

// A Stream is a request and its answer on a [Session]. One goroutine may read it
// while another writes.
type Stream struct {
	session *Session
	id      uint32

	mu       sync.Mutex
	changed  chan struct{}
	heads    []StreamHead
	final    bool // a head came that has a body
	buf      []byte
	last     time.Time // when the last bytes of the body came
	window   int       // what the peer may still send
	owed     int       // read, and not given back to the peer
	trailers []Field
	ended    bool  // the peer has nothing more to say
	closed   bool  // nor do we
	idle     bool  // nothing was sent: the peer does not know it
	err      error // why it was cut
	cut      chan struct{}
	deadline time.Time
}

// ID is the number of the stream.
func (st *Stream) ID() uint32 { return st.id }

func (st *Stream) update(change func()) {
	st.mu.Lock()
	defer st.mu.Unlock()
	change()
	close(st.changed)
	st.changed = make(chan struct{})
}

func (st *Stream) stop(err error) {
	st.update(func() {
		if st.err == nil {
			st.err = err
			close(st.cut)
		}
	})
}

// Cut is closed when a side ends the stream before its end, or the connection does.
// Err says why.
func (st *Stream) Cut() <-chan struct{} { return st.cut }

// Err is why the stream was cut, or nil.
func (st *Stream) Err() error { return st.writable() }

// SetReadDeadline bounds the reads, those in progress included. One past it fails
// with [os.ErrDeadlineExceeded] and loses nothing.
func (st *Stream) SetReadDeadline(t time.Time) { st.update(func() { st.deadline = t }) }

// await returns once ready says so. It holds the lock then, whatever the error.
func (st *Stream) await(ready func() bool) error {
	for {
		st.mu.Lock()
		switch {
		case ready():
			return nil
		case st.err != nil:
			return st.err
		}
		changed, left := st.changed, time.Duration(-1)
		if !st.deadline.IsZero() {
			if left = time.Until(st.deadline); left <= 0 {
				return os.ErrDeadlineExceeded
			}
		}
		st.mu.Unlock()
		if left < 0 {
			<-changed
			continue
		}
		timer := time.NewTimer(left)
		select {
		case <-changed:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// ReadHead waits for the next head: that of the request for a server, an interim
// response or the final one for a client. The trailers are not one. The error is a
// [*StreamError] when the stream was reset or ended without it, else why the
// connection ended.
func (st *Stream) ReadHead() (StreamHead, error) {
	err := st.await(func() bool { return len(st.heads) > 0 || st.ended })
	defer st.mu.Unlock()
	if err != nil {
		return StreamHead{}, err
	}
	if len(st.heads) == 0 {
		return StreamHead{}, &StreamError{Reason: "an end without a head", Code: uint32(http2.ErrCodeProtocol), Local: true}
	}
	head := st.heads[0]
	st.heads = st.heads[1:]
	return head, nil
}

// Read reads the body as it comes. It returns [io.EOF] at the end of the stream.
// What came before a reset is read first.
func (st *Stream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	err := st.await(func() bool { return len(st.buf) > 0 || st.ended })
	if err != nil {
		st.mu.Unlock()
		return 0, err
	}
	n := copy(p, st.buf)
	if st.buf = st.buf[n:]; len(st.buf) == 0 {
		st.buf = nil
	}
	if n == 0 {
		err = io.EOF
	}
	credit := 0
	if st.owed += n; st.owed >= streamWindow/4 && !st.ended {
		credit, st.owed = st.owed, 0
		st.window += credit
	}
	st.mu.Unlock()
	st.session.link.credit(st.id, credit)
	return n, err
}

// Buffered is how many bytes of the body can be read at once.
func (st *Stream) Buffered() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.buf)
}

// Ended reports whether the body was read to its end.
func (st *Stream) Ended() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.ended && len(st.buf) == 0
}

// Trailers returns those of the peer, once the body is read.
func (st *Stream) Trailers() []Field {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.trailers
}

// LastAt is when the last bytes of the body came.
func (st *Stream) LastAt() time.Time {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.last
}

// settle forgets the stream when nothing is left either way: what came can still be
// read, and the peer may open another one.
func (st *Stream) settle() {
	st.mu.Lock()
	over := st.ended && st.closed
	st.mu.Unlock()
	if over {
		st.session.drop(st)
	}
}

// WriteHead writes a head: an interim response, or the final one, for a server. end
// is true when no body follows.
func (st *Stream) WriteHead(fields []Field, end bool) error {
	if err := st.writable(); err != nil {
		return err
	}
	link := st.session.link
	write := func() *packet {
		return link.post(false, func(f *http2.Framer) []byte {
			link.writeHead(f, st.id, fields, end)
			return nil
		})
	}
	if end {
		return st.finish(write)
	}
	p := write()
	<-p.done
	return p.err
}

// Write writes a piece of the body. It waits when the peer does not read.
func (st *Stream) Write(p []byte) (written int, err error) {
	for len(p) > 0 {
		n, err := st.reserve(len(p))
		if err != nil {
			return written, err
		}
		piece := p[:n]
		sent := st.session.link.post(false, func(f *http2.Framer) []byte {
			f.WriteData(st.id, false, piece)
			return nil
		})
		if <-sent.done; sent.err != nil {
			return written, sent.err
		}
		written, p = written+n, p[n:]
	}
	return written, nil
}

// reserve waits for room in the windows of the peer.
func (st *Stream) reserve(want int) (int, error) {
	link := st.session.link
	for {
		st.mu.Lock()
		changed, err := st.changed, st.err
		st.mu.Unlock()
		if err != nil {
			return 0, err
		}
		n, room := link.reserve(st.id, want)
		if n > 0 {
			return n, nil
		}
		select {
		case <-room:
		case <-changed:
		case <-link.over:
			return 0, link.reason()
		}
	}
}

// End ends the stream on this side, with trailers if any.
func (st *Stream) End(trailers []Field) error {
	if len(trailers) > 0 {
		return st.WriteHead(trailers, true)
	}
	if err := st.writable(); err != nil {
		return err
	}
	return st.finish(func() *packet {
		return st.session.link.post(false, func(f *http2.Framer) []byte {
			f.WriteData(st.id, true, nil)
			return nil
		})
	})
}

func (st *Stream) writable() error {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.err
}

// finish writes the end of what this side says. A client that reads it may open its
// next stream at once: a server has made room before. A client makes room after, or
// its own next stream could leave first.
func (st *Stream) finish(write func() *packet) error {
	over := func() {
		st.mu.Lock()
		st.closed = true
		st.mu.Unlock()
		st.settle()
	}
	if !st.session.client {
		over()
	}
	p := write()
	<-p.done
	if st.session.client {
		over()
	}
	return p.err
}

// Reset ends the stream both ways, with a code. What waits on it fails.
func (st *Stream) Reset(code uint32) {
	st.mu.Lock()
	over, idle := st.err != nil || st.ended && st.closed, st.idle
	st.mu.Unlock()
	if over {
		return
	}
	st.stop(&StreamError{Reason: resetReason(code), Code: code, Local: true})
	if !st.session.client { // as for its last words
		st.session.drop(st)
	}
	if !idle {
		st.session.link.control(func(f *http2.Framer) { f.WriteRSTStream(st.id, http2.ErrCode(code)) })
	}
	st.session.drop(st)
}
