package engine

import (
	"errors"
	"io"
	"math"
	"net"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/net/http2"
)

// ProtocolHTTP1 and ProtocolHTTP2 name the protocols that the engine speaks, as
// TLS does.
const (
	ProtocolHTTP1 = "http/1.1"
	ProtocolHTTP2 = "h2"
)

// Preface is what a client of HTTP/2 sends first.
const Preface = preface

// A StreamError is a stream of HTTP/2 that ended before its end.
type StreamError struct {
	// Reason says how, such as "RST_STREAM CANCEL".
	Reason string
	// Code is that of HTTP/2.
	Code uint32
	// Local is true when this side ended it.
	Local bool
}

// Error implements error.
func (e *StreamError) Error() string { return "engine: the stream was ended by " + e.Reason }

// A Session is a connection of HTTP/2, for a caller that relays one stream after
// the other as they come. It is either end of it. The fields of a head pass as they
// are, and the bodies as they arrive: a stream that is not read holds its peer, and
// no other stream.
//
// Its methods may be called from several goroutines.
type Session struct {
	link   *link
	client bool
	limit  uint32 // of the streams of the peer

	mu      sync.Mutex
	streams map[uint32]*Stream
	next    uint32
	last    uint32 // the last stream that the peer opened
	queue   []*Stream
	away    *GoAway
	left    bool // a GOAWAY was sent
	err     error
	changed chan struct{}
}

// SessionOptions configures a [Session].
type SessionOptions struct {
	// Client is true for the side that sends the requests.
	Client bool
	// MaxStreams is how many streams the peer may have open at once. Zero stands for
	// 100. It is for a server.
	MaxStreams uint32
}

// NewSession starts HTTP/2 on a connection, TLS included, where nothing was read
// nor written. It sends its settings at once. The caller closes it.
func NewSession(conn net.Conn, options SessionOptions) *Session {
	s := &Session{client: options.Client, limit: options.MaxStreams, streams: map[uint32]*Stream{}, next: 1, changed: make(chan struct{})}
	if s.limit == 0 {
		s.limit = 100
	}
	s.link = newLink(conn, options.Client)
	s.link.handler = (*sessionHandler)(s)
	s.link.compress()
	setting := http2.Setting{ID: http2.SettingMaxConcurrentStreams, Val: s.limit}
	if options.Client {
		setting = http2.Setting{ID: http2.SettingEnablePush, Val: 0}
	}
	s.link.start(conn, setting)
	return s
}

// Session starts HTTP/2 on a connection that was not used yet. The connection must
// not be used any more, except for its Info.
func (c *Conn) Session() *Session { return NewSession(c.stream, SessionOptions{Client: true}) }

// Settled returns once the peer has sent its settings, or cannot any more, at most
// after a duration.
func (s *Session) Settled(within time.Duration) error {
	timer := time.NewTimer(within)
	defer timer.Stop()
	select {
	case <-s.link.settled:
		return nil
	case <-s.link.over:
		return s.link.reason()
	case <-timer.C:
		return errors.New("engine: the peer has not sent its settings")
	}
}

func (l *link) reason() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

// MaxStreams is how many streams the peer accepts at once. limited is false when
// it sets no limit.
func (s *Session) MaxStreams() (n uint32, limited bool) {
	s.link.mu.Lock()
	defer s.link.mu.Unlock()
	return s.link.maxStreams, s.link.limited
}

// GoAway is the last one that the peer sent, or nil.
func (s *Session) GoAway() *GoAway {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.away
}

// Err is why the peer says nothing more, or nil while it may.
func (s *Session) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Close closes the connection, and returns once nothing runs on it.
func (s *Session) Close() error {
	err := s.link.conn.Close()
	s.link.mu.Lock()
	s.link.stop(net.ErrClosed)
	s.link.mu.Unlock()
	s.link.wait()
	return err
}

// Leave tells the peer that no stream after one is processed, with a code and some
// text. Those before go on.
func (s *Session) Leave(last, code uint32, debug []byte) error {
	s.mu.Lock()
	s.left = true
	s.mu.Unlock()
	p := s.link.post(false, func(f *http2.Framer) []byte {
		f.WriteGoAway(last, http2.ErrCode(code), debug)
		return nil
	})
	<-p.done
	return p.err
}

// NextGoAway waits for a GOAWAY other than the one given, which may be nil. A peer
// often sends two of them: it announces its end, then says which stream was the
// last. The error is why the connection ended.
func (s *Session) NextGoAway(seen *GoAway) (*GoAway, error) {
	for {
		s.mu.Lock()
		away, err, changed := s.away, s.err, s.changed
		s.mu.Unlock()
		switch {
		case away != seen:
			return away, nil
		case err != nil:
			return nil, err
		}
		<-changed
	}
}

// ErrNoStream is returned by [Session.Open] and [Session.Reserve] when the peer takes no new stream on
// this connection: it sent a GOAWAY, or the numbers are all used.
var ErrNoStream = errors.New("engine: the peer takes no new stream on this connection")

// Open starts a stream with the head of a request. end is true when no body
// follows. It waits while the peer has as many streams open as it accepts, until
// done.
func (s *Session) Open(done <-chan struct{}, fields []Field, end bool) (*Stream, error) {
	st, err := s.reserve(done)
	if err != nil {
		return nil, err
	}
	// The number and the head leave in the same order.
	p := st.start(fields, end)
	s.mu.Unlock()
	<-p.done
	return st, p.err
}

// Reserve takes the number of the next stream without sending anything, for a caller
// that needs it before. It waits as [Session.Open] does. The streams must then
// [Stream.Start] in the order of their numbers. One that never does is Reset.
func (s *Session) Reserve(done <-chan struct{}) (*Stream, error) {
	st, err := s.reserve(done)
	if err != nil {
		return nil, err
	}
	st.idle = true
	s.mu.Unlock()
	return st, nil
}

// reserve adds the next stream. It holds the lock then, unless it fails.
func (s *Session) reserve(done <-chan struct{}) (*Stream, error) {
	for {
		s.mu.Lock()
		if s.err != nil || s.away != nil || s.next > math.MaxInt32 {
			err := s.err
			s.mu.Unlock()
			if err == nil {
				err = ErrNoStream
			}
			return nil, err
		}
		most, limited := s.MaxStreams()
		if !limited || uint32(len(s.streams)) < most {
			break
		}
		changed, settings := s.changed, s.link.changes()
		s.mu.Unlock()
		select {
		case <-changed:
		case <-settings:
		case <-done:
			return nil, os.ErrDeadlineExceeded
		}
	}
	st := s.newStream(s.next)
	s.next += 2
	return st, nil
}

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

// newStream adds a stream. The caller holds the lock.
func (s *Session) newStream(id uint32) *Stream {
	st := &Stream{session: s, id: id, window: streamWindow, changed: make(chan struct{}), cut: make(chan struct{})}
	s.streams[id] = st
	return st
}

// Accept waits for the next stream of the peer.
func (s *Session) Accept() (*Stream, error) {
	for {
		s.mu.Lock()
		if len(s.queue) > 0 {
			st := s.queue[0]
			s.queue = s.queue[1:]
			s.mu.Unlock()
			return st, nil
		}
		err, changed := s.err, s.changed
		s.mu.Unlock()
		if err != nil {
			return nil, err
		}
		<-changed
	}
}

// notify wakes those who wait for a change. The caller holds the lock.
func (s *Session) notify() {
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *Session) stream(id uint32) *Stream {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.streams[id]
}

// drop forgets a stream that is over both ways.
func (s *Session) drop(st *Stream) {
	s.mu.Lock()
	if s.streams[st.id] == st {
		delete(s.streams, st.id)
		s.notify()
	}
	s.mu.Unlock()
	s.link.forget(st.id)
}

// sessionHandler is the side of a session that its link calls.
type sessionHandler Session

func (h *sessionHandler) headers(id uint32, fields []Field, end, truncated bool, start, at time.Time) {
	s := (*Session)(h)
	s.mu.Lock()
	st := s.streams[id]
	if st == nil {
		if s.client || id%2 == 0 || id <= s.last {
			s.mu.Unlock()
			return // of a stream that is over
		}
		s.last = id
		if s.left || uint32(len(s.streams)) >= s.limit {
			s.mu.Unlock()
			s.link.control(func(f *http2.Framer) { f.WriteRSTStream(id, http2.ErrCodeRefusedStream) })
			return
		}
		st = s.newStream(id)
		s.queue = append(s.queue, st)
		s.link.open(id)
		s.notify()
	}
	s.mu.Unlock()
	tooMany := false
	st.update(func() {
		head := StreamHead{Fields: fields, End: end, Truncated: truncated, Start: start, At: at}
		if tooMany = len(st.heads) >= maxHeads || len(st.trailers) > MaxHeaders; tooMany {
			return
		}
		if st.final {
			st.trailers = append(st.trailers, fields...)
		} else {
			st.heads = append(st.heads, head)
			st.final = !s.client || !isInterim(fields)
		}
		st.ended = st.ended || end
	})
	if tooMany {
		st.Reset(uint32(http2.ErrCodeEnhanceYourCalm))
	}
	st.settle()
}

// maxHeads bounds the interim responses that nobody has read. No window holds them.
const maxHeads = 100

func isInterim(fields []Field) bool {
	for _, f := range fields {
		if f.Name == ":status" {
			status, _ := strconv.Atoi(f.Value)
			return status >= 100 && status <= 199
		}
	}
	return false
}

func (h *sessionHandler) data(id uint32, data []byte, size int, end bool, at time.Time) {
	s := (*Session)(h)
	st := s.stream(id)
	if st == nil {
		return
	}
	tooMuch := false
	st.update(func() {
		if st.window -= size; st.window < 0 {
			tooMuch = true
			return
		}
		st.owed += size - len(data) // nobody reads the padding
		st.buf, st.last = append(st.buf, data...), at
		st.ended = st.ended || end
	})
	if tooMuch {
		st.Reset(uint32(http2.ErrCodeFlowControl))
	}
	if end {
		st.settle()
	}
}

func (h *sessionHandler) reset(id uint32, code uint32, _ time.Time) {
	s := (*Session)(h)
	if st := s.stream(id); st != nil {
		st.stop(&StreamError{Reason: resetReason(code), Code: code})
		s.drop(st)
	}
}

func (h *sessionHandler) goAway(g *GoAway, _ time.Time) {
	s := (*Session)(h)
	s.mu.Lock()
	s.away = g
	var refused []*Stream
	for id, st := range s.streams {
		if s.client && id > g.Last {
			refused = append(refused, st)
		}
	}
	s.notify()
	s.mu.Unlock()
	for _, st := range refused {
		st.stop(&StreamError{Reason: "GOAWAY " + g.Code, Code: uint32(http2.ErrCodeRefusedStream)})
		s.drop(st)
	}
}

func (h *sessionHandler) ended(err error) {
	s := (*Session)(h)
	s.mu.Lock()
	s.err = err
	all := make([]*Stream, 0, len(s.streams))
	for _, st := range s.streams {
		all = append(all, st)
	}
	s.notify()
	s.mu.Unlock()
	if err == io.EOF {
		err = io.ErrUnexpectedEOF // for a stream, it would be a good end
	}
	for _, st := range all {
		st.stop(err)
	}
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

// OpenStreams returns the numbers of the streams in progress, in their order.
func (s *Session) OpenStreams() []uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]uint32, 0, len(s.streams))
	for id := range s.streams {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}
