package engine

import (
	"errors"
	"io"
	"net"
	"time"
)

// How much is asked of a connection at once: a little while nothing comes, since
// a caller may hold thousands of idle connections, and more once much does.
const (
	idleSize = 4 << 10
	readSize = 32 << 10
)

// An intake reads the messages that come from one side of a connection: the head
// whole, then the body as it arrives.
type intake struct {
	source   io.Reader
	received func(data []byte, at time.Time) // called with the bytes that come, if set
	// eager reads much from the start, and does not free its memory: a sequence
	// closes the connection once it has its responses, and what came with them must
	// be there.
	eager bool

	storage  []byte    // backs buf
	buf      []byte    // received and not consumed yet
	full     bool      // the last read left no room: more waits
	consumed int64     // bytes consumed since the start
	arrivals []arrival // when the bytes in buf came
	last     time.Time // when the last bytes came
	readErr  error     // why nothing more will come
	head     headScanner
	current  *bodyStream // of the last message
}

type arrival struct {
	end int64 // offset in the stream just after the bytes
	at  time.Time
}

// readHead waits for a whole head, and returns it with its offset. Its bytes stay
// in the buffer until startBody.
func (in *intake) readHead() (head []byte, offset int64, err error) {
	if in.unread() {
		return nil, 0, ErrUnreadBody
	}
	if len(in.buf) == 0 && cap(in.storage) > idleSize && !in.eager {
		in.storage, in.buf = nil, nil // the wait may be long
	}
	for {
		size := in.head.scan(in.buf)
		if size > MaxHead || size == 0 && len(in.buf) > MaxHead {
			return nil, 0, ErrHeadTooLarge
		}
		if size > 0 {
			return append(make([]byte, 0, size), in.buf[:size]...), in.consumed, nil
		}
		if err := in.fill(); err != nil {
			return nil, 0, err
		}
	}
}

// startBody dates the head just read, and goes on to its body.
func (in *intake) startBody(head *Message, offset int64, body bodyScanner) *bodyStream {
	size := len(head.Raw)
	head.Offset = offset
	head.Start, head.End = in.arrivedAt(offset), in.arrivedAt(offset+int64(size)-1)
	s := &bodyStream{in: in, body: body, done: body.done, end: head.End, notes: head.Notices}
	head.Notices = head.Notices[:len(head.Notices):len(head.Notices)]
	in.consume(size)
	in.head = headScanner{}
	in.current = s
	return s
}

func (in *intake) unread() bool { return in.current != nil && !in.current.done }

// read reads bytes that belong to no message.
func (in *intake) read(p []byte) (int, error) {
	if in.unread() {
		return 0, ErrUnreadBody
	}
	if len(p) == 0 {
		return 0, nil
	}
	if len(in.buf) == 0 {
		if err := in.fill(); err != nil {
			return 0, err
		}
	}
	n := copy(p, in.buf)
	in.consume(n)
	in.head = headScanner{}
	return n, nil
}

// fill waits for more bytes. It returns an error only when none came.
func (in *intake) fill() error {
	if in.readErr != nil {
		return in.readErr
	}
	if len(in.buf) == 0 {
		in.buf = in.storage[:0]
	}
	if size := cap(in.storage); in.full && size < readSize || cap(in.buf)-len(in.buf) < min(size, readSize)/2 || size == 0 {
		room := min(max(4*size, idleSize), readSize)
		if in.eager {
			room = readSize
		}
		in.storage = make([]byte, len(in.buf), 2*len(in.buf)+room)
		copy(in.storage, in.buf)
		in.buf = in.storage
	}
	for {
		n, err := in.source.Read(in.buf[len(in.buf):cap(in.buf)])
		if n > 0 {
			in.last = time.Now()
			if in.received != nil {
				in.received(in.buf[len(in.buf):len(in.buf)+n], in.last)
			}
			in.buf = in.buf[:len(in.buf)+n]
			in.full = len(in.buf) == cap(in.buf)
			in.arrivals = append(in.arrivals, arrival{end: in.consumed + int64(len(in.buf)), at: in.last})
		}
		if err != nil && !isTimeout(err) {
			in.readErr = err
		}
		if n > 0 {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (in *intake) consume(n int) {
	in.consumed += int64(n)
	in.buf = in.buf[n:]
	drop := 0
	for drop < len(in.arrivals) && in.arrivals[drop].end <= in.consumed {
		drop++
	}
	in.arrivals = in.arrivals[drop:]
}

// arrivedAt returns when a byte still in the buffer came.
func (in *intake) arrivedAt(offset int64) time.Time {
	for _, a := range in.arrivals {
		if a.end > offset {
			return a.at
		}
	}
	return in.last
}

func isTimeout(err error) bool {
	var timeout net.Error
	return errors.As(err, &timeout) && timeout.Timeout()
}

// A bodyStream is the body of a message, read as it arrives.
type bodyStream struct {
	in    *intake
	body  bodyScanner
	done  bool
	end   time.Time
	notes notices
}

// Read reads the body as on the wire, chunk sizes included. It returns [io.EOF]
// at the end of the body and [io.ErrUnexpectedEOF] when the connection was
// closed before.
func (s *bodyStream) Read(p []byte) (int, error) {
	if s.done {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	in := s.in
	if len(in.buf) == 0 {
		err := in.fill()
		closed := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
		switch {
		case closed && s.body.framing == FramingClose:
			s.done = true
			return 0, io.EOF
		case closed:
			return 0, io.ErrUnexpectedEOF
		case err != nil:
			return 0, err
		}
	}
	s.body.notices = &s.notes
	n, limit := 0, min(len(p), len(in.buf))
	for n < limit && !s.body.done {
		size, _ := s.body.next(in.buf[n:limit])
		n += size
	}
	copy(p, in.buf[:n])
	s.end = in.arrivedAt(in.consumed + int64(n) - 1)
	in.consume(n)
	s.done = s.body.done
	return n, nil
}

// Complete reports whether the body was read to its end.
func (s *bodyStream) Complete() bool { return s.done }

// End is when the last byte read so far came.
func (s *bodyStream) End() time.Time { return s.end }

// Notices returns the anomalies found so far, those of the head included.
func (s *bodyStream) Notices() []Notice {
	return append([]Notice(nil), s.notes...)
}

// A RequestReader reads the requests that a client sends, for a caller that
// stands between a client and a target. It changes nothing in the bytes, writes
// nothing, and never closes its source. One goroutine uses it at a time.
type RequestReader struct{ in intake }

// NewRequestReader reads requests from source, such as a connection accepted by
// the caller, who sets its deadlines and closes it.
func NewRequestReader(source io.Reader) *RequestReader {
	return &RequestReader{in: intake{source: source}}
}

// ReadRequest waits for the head of the next request. The body is then read from
// the stream returned, to its end, before the next call: a client that expects a
// 100 sends it only once the head is answered.
//
// After an error, the bytes that do not make a head are in
// [RequestReader.Buffered]; after a timeout, a new call goes on from them. The
// error is [io.EOF] when the client closed the connection.
func (r *RequestReader) ReadRequest() (*RequestStream, error) {
	head, at, err := r.in.readHead()
	if err != nil {
		return nil, err
	}
	s := new(RequestStream)
	var body bodyScanner
	s.Head, body = parseRequestHead(head, true, new(maxListed))
	s.bodyStream = r.in.startBody(&s.Head.Message, at, body)
	return s, nil
}

// Read reads the bytes that belong to no request, such as those of a tunnel after
// a CONNECT.
func (r *RequestReader) Read(p []byte) (int, error) { return r.in.read(p) }

// Wait waits for bytes that belong to no request read so far, without taking them:
// [RequestReader.Buffered] has them. The error is that of the source, and [io.EOF]
// when the client closed the connection.
func (r *RequestReader) Wait() error {
	switch {
	case r.in.unread():
		return ErrUnreadBody
	case len(r.in.buf) > 0:
		return nil
	}
	return r.in.fill()
}

// Buffered returns the bytes received that belong to no request read so far. They
// are valid until the next read.
func (r *RequestReader) Buffered() []byte { return r.in.buf }

// A RequestStream is a request whose body is read as it arrives.
type RequestStream struct {
	// Head is the request without its body: Raw stops at the blank line. Its times
	// are those of the arrival of its bytes.
	Head *Request
	*bodyStream
}
