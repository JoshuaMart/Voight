package engine

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

// A linkHandler receives what the peer of a link says, from one goroutine and in
// its order. It must not block.
type linkHandler interface {
	// headers is a block of headers. truncated tells that some of it was dropped.
	headers(stream uint32, fields []Field, end, truncated bool, start, at time.Time)
	// data is a piece of a body, valid during the call. size is what it takes from
	// the window, its padding included.
	data(stream uint32, data []byte, size int, end bool, at time.Time)
	reset(stream uint32, code uint32, at time.Time)
	goAway(g *GoAway, at time.Time)
	// ended is the last call.
	ended(err error)
}

// GoAway is the message with which a peer ends a connection of HTTP/2. As an
// error, it is why a connection ended.
type GoAway struct {
	// Code names the reason, such as ENHANCE_YOUR_CALM, or NO_ERROR.
	Code string
	// Last is the last stream that the peer may have processed. Those after it were
	// not.
	Last uint32
	// Debug is what else the peer says.
	Debug []byte

	code uint32
}

// Number is the code as sent.
func (g *GoAway) Number() uint32 { return g.code }

// Error implements error.
func (g *GoAway) Error() string {
	s := fmt.Sprintf("the peer sent GOAWAY %s, last stream %d", g.Code, g.Last)
	if len(g.Debug) > 0 {
		const most = 200
		s += fmt.Sprintf(": %q", g.Debug[:min(len(g.Debug), most)])
	}
	return s
}

// A LinkError is a peer that breaks the rules of HTTP/2 in a way that ends the
// connection.
type LinkError struct {
	// Code is that of the GOAWAY sent, such as PROTOCOL_ERROR.
	Code   string
	Reason string

	code http2.ErrCode
}

// Error implements error.
func (e *LinkError) Error() string {
	return fmt.Sprintf("engine: the peer broke HTTP/2 (%s): %s", e.Code, e.Reason)
}

func linkError(code http2.ErrCode, format string, args ...any) *LinkError {
	return &LinkError{Code: code.String(), Reason: fmt.Sprintf(format, args...), code: code}
}

// The windows that a link gives to its peer: how much it may send before some is
// read. That of the connection never closes: only a stream waits for its reader,
// or one that nobody reads would hold the others.
const (
	streamWindow     = 1 << 20
	connectionWindow = 1 << 30
	defaultWindow    = 65535 // before any settings
	maxWindow        = 1<<31 - 1
	// maxControl bounds the answers waiting for a peer that does not read, such as
	// those to its pings.
	maxControl = 1 << 20
)

// A link is a connection of HTTP/2, seen from either end. A goroutine reads it and
// another writes, so that a peer that does not read never stops the reading.
type link struct {
	conn    net.Conn
	client  bool
	handler linkHandler

	mu     sync.Mutex
	ready  *sync.Cond // the queue has something, or the link ended
	queue  []*packet
	held   int // bytes of the queue that nobody waits for
	framer *http2.Framer
	frames bytes.Buffer // what the framer writes
	// encoder writes the blocks of headers. Without one, they are written in full
	// ([appendBlock]).
	encoder *hpack.Encoder
	block   bytes.Buffer

	// What the peer allows.
	maxFrame   int
	initial    int64 // window of a new stream
	window     int64 // of the connection
	windows    map[uint32]int64
	maxStreams uint32
	limited    bool
	settled    chan struct{} // closed at its first settings
	isSettled  bool

	changed chan struct{} // closed and replaced when what is above changes
	over    chan struct{} // closed when the link ended
	err     error         // why
	ping    chan struct{} // closed at the answer to the last ping
	done    sync.WaitGroup

	// keep makes the link remember what it writes.
	keep   bool
	sent   []byte
	writes []Write
}

// A packet is bytes for one write. Those of several may leave together, unless one
// has to leave alone.
type packet struct {
	data  []byte
	alone bool
	done  chan struct{} // nil when nobody waits
	write Write
	err   error
}

func newLink(conn net.Conn, client bool) *link {
	l := &link{
		conn: conn, client: client, maxFrame: minFrameSize, initial: defaultWindow, window: defaultWindow,
		windows: map[uint32]int64{}, settled: make(chan struct{}), changed: make(chan struct{}), over: make(chan struct{}),
	}
	l.ready = sync.NewCond(&l.mu)
	l.framer = http2.NewFramer(&l.frames, nil)
	l.framer.AllowIllegalWrites = true
	return l
}

// compress makes the blocks of headers that follow use the tables of HPACK.
func (l *link) compress() { l.encoder = hpack.NewEncoder(&l.block) }

// start sends the settings and reads what comes. source has the bytes to read,
// those already read from the connection first.
func (l *link) start(source io.Reader, settings ...http2.Setting) {
	settings = append(settings, http2.Setting{ID: http2.SettingInitialWindowSize, Val: streamWindow})
	l.control(func(f *http2.Framer) {
		if l.client {
			l.frames.WriteString(preface)
		}
		f.WriteSettings(settings...)
		f.WriteWindowUpdate(0, connectionWindow-defaultWindow)
	})
	l.done.Go(l.write)
	l.done.Go(func() { l.readEnded(l.read(source)) })
}

// readEnded notes why nothing more will come. What is queued still leaves.
func (l *link) readEnded(err error) {
	l.mu.Lock()
	var broken *LinkError
	if errors.As(err, &broken) && l.err == nil {
		l.framer.WriteGoAway(0, broken.code, nil)
		l.push(&packet{data: l.taken()})
	}
	l.stop(err)
	l.mu.Unlock()
	l.handler.ended(err)
}

// stop refuses what comes next, for the first reason given. The caller holds the
// lock.
func (l *link) stop(err error) {
	if l.err == nil {
		l.err = err
		close(l.over)
		l.ready.Broadcast()
	}
}

// wait returns once the goroutines of the link are over.
func (l *link) wait() { l.done.Wait() }

// taken returns what the framer wrote. The caller holds the lock.
func (l *link) taken() []byte {
	data := bytes.Clone(l.frames.Bytes())
	l.frames.Reset()
	return data
}

func (l *link) push(p *packet) {
	l.queue = append(l.queue, p)
	l.ready.Signal()
}

// control writes frames that nobody waits for.
func (l *link) control(frames func(f *http2.Framer)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return
	}
	frames(l.framer)
	p := &packet{data: l.taken()}
	if l.held += len(p.data); l.held > maxControl {
		l.conn.Close() // it asks, and does not read the answers
		return
	}
	l.push(p)
}

// post gives frames to write, in the order of the calls. build runs under the lock:
// a block of headers depends on those written before.
func (l *link) post(alone bool, build func(f *http2.Framer) (raw []byte)) *packet {
	l.mu.Lock()
	defer l.mu.Unlock()
	p := &packet{alone: alone, done: make(chan struct{})}
	if l.err != nil {
		p.err = l.err
		close(p.done)
		return p
	}
	if raw := build(l.framer); raw != nil {
		p.data = raw
	} else {
		p.data = l.taken()
	}
	l.push(p)
	return p
}

// maxTogether bounds what leaves in one write.
const maxTogether = 64 << 10

func (l *link) write() {
	var together []byte
	for {
		l.mu.Lock()
		for len(l.queue) == 0 && l.err == nil {
			l.ready.Wait()
		}
		if len(l.queue) == 0 { // the link is over
			l.mu.Unlock()
			return
		}
		count, size := 1, len(l.queue[0].data)
		for !l.queue[0].alone && count < len(l.queue) && !l.queue[count].alone && size+len(l.queue[count].data) <= maxTogether {
			size += len(l.queue[count].data)
			count++
		}
		batch := l.queue[:count:count]
		l.queue = l.queue[count:]
		l.mu.Unlock()

		data := batch[0].data
		if count > 1 {
			together = together[:0]
			for _, p := range batch {
				together = append(together, p.data...)
			}
			data = together
		}
		start := time.Now()
		n, err := l.conn.Write(data)
		end := time.Now()

		l.mu.Lock()
		offset := len(l.sent)
		if l.keep {
			l.sent = append(l.sent, data[:n]...)
			l.writes = append(l.writes, Write{Offset: offset, Len: n, Start: start, End: end})
		}
		for _, p := range batch {
			gone := min(len(p.data), n)
			p.write = Write{Offset: offset, Len: gone, Start: start, End: end}
			offset, n = offset+gone, n-gone
			if p.done == nil {
				l.held -= len(p.data)
				continue
			}
			if gone < len(p.data) {
				p.err = err
			}
			close(p.done)
		}
		if err != nil {
			for _, p := range l.queue {
				if p.err = err; p.done != nil {
					close(p.done)
				}
			}
			l.queue = nil
			l.stop(err) // the reading goes on: a peer often answers, then closes
		}
		l.mu.Unlock()
		if err != nil {
			return
		}
	}
}

// notify wakes those who wait for a change. The caller holds the lock.
func (l *link) notify() {
	close(l.changed)
	l.changed = make(chan struct{})
}

// changes returns what is closed at the next change of what the peer allows.
func (l *link) changes() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.changed
}

// open makes room for a stream that starts.
func (l *link) open(stream uint32) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.windows[stream] = l.initial
}

// forget drops a stream on which nothing more will be written.
func (l *link) forget(stream uint32) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.windows, stream)
}

// reserve takes at most want bytes from the windows of the peer. When they are
// closed, it returns 0 and what tells that something changed.
func (l *link) reserve(stream uint32, want int) (n int, changed <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n = int(min(int64(want), int64(l.maxFrame), maxTogether, l.window, max(l.windows[stream], 0)))
	if n <= 0 {
		return 0, l.changed
	}
	l.window -= int64(n)
	l.windows[stream] -= int64(n)
	return n, nil
}

// frameSize is the largest that the peer reads.
func (l *link) frameSize() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.maxFrame
}

// credit lets the peer send more on a stream.
func (l *link) credit(stream uint32, n int) {
	if n > 0 {
		l.control(func(f *http2.Framer) { f.WriteWindowUpdate(stream, uint32(n)) })
	}
}

// writeHead writes a block of headers. It is called in [link.post].
func (l *link) writeHead(f *http2.Framer, stream uint32, fields []Field, end bool) {
	var block []byte
	if l.encoder != nil {
		l.block.Reset()
		for _, field := range fields {
			l.encoder.WriteField(hpack.HeaderField{Name: field.Name, Value: field.Value})
		}
		block = l.block.Bytes()
	} else {
		block = appendBlock(nil, fields)
	}
	piece := block[:min(len(block), l.maxFrame)]
	block = block[len(piece):]
	f.WriteHeaders(http2.HeadersFrameParam{StreamID: stream, BlockFragment: piece, EndStream: end, EndHeaders: len(block) == 0})
	for len(block) > 0 {
		piece, block = block[:min(len(block), l.maxFrame)], block[min(len(block), l.maxFrame):]
		f.WriteContinuation(stream, len(block) == 0, piece)
	}
}

// askPing sends a ping, and returns what is closed at its answer: the peer has then
// read all that was sent before.
func (l *link) askPing() <-chan struct{} {
	answered := make(chan struct{})
	l.mu.Lock()
	l.ping = answered
	l.mu.Unlock()
	l.control(func(f *http2.Framer) { f.WritePing(false, [8]byte{'v', 'o', 'i', 'g', 'h', 't'}) })
	return answered
}

// read passes on what the peer says, until the end of the connection, which it
// returns.
func (l *link) read(source io.Reader) error {
	reader := &watched{Reader: bufio.NewReaderSize(source, idleSize)}
	if !l.client {
		got := make([]byte, len(preface))
		if n, err := io.ReadFull(reader, got); err != nil {
			return err
		} else if string(got) != preface {
			return linkError(http2.ErrCodeProtocol, "it starts with %q", got[:n])
		}
	}
	framer := http2.NewFramer(nil, reader)
	framer.AllowIllegalReads = true // the order of the frames is checked here
	framer.SetMaxReadFrameSize(minFrameSize)
	framer.SetReuseFrames()
	blocks := newBlockReader()
	var open struct { // the head without its end
		stream uint32
		end    bool
		start  time.Time
		pushed bool
	}
	owed := 0 // to the window of the connection
	for first := true; ; first = false {
		header, err := framer.ReadFrameHeader()
		if err != nil {
			return readError(framer, err)
		}
		if first && (header.Type != http2.FrameSettings || header.Flags.Has(http2.FlagSettingsAck)) {
			return linkError(http2.ErrCodeProtocol, "its first frame is %s and not SETTINGS", header.Type)
		}
		if open.stream != 0 && (header.Type != http2.FrameContinuation || header.StreamID != open.stream) {
			return linkError(http2.ErrCodeProtocol, "%s on stream %d in the middle of the headers of stream %d", header.Type, header.StreamID, open.stream)
		}
		frame, err := framer.ReadFrameForHeader(header)
		now := time.Now()
		var ofStream http2.StreamError
		if errors.As(err, &ofStream) {
			if header.Type == http2.FrameHeaders {
				return readError(framer, err) // its block was not decoded: the next ones cannot be
			}
			l.control(func(f *http2.Framer) { f.WriteRSTStream(ofStream.StreamID, ofStream.Code) })
			l.handler.reset(ofStream.StreamID, uint32(ofStream.Code), now)
			continue
		}
		if errors.Is(err, io.ErrUnexpectedEOF) && !reader.ended {
			return linkError(http2.ErrCodeFrameSize, "%s on stream %d is too short for its flags", header.Type, header.StreamID)
		}
		if err != nil {
			return readError(framer, err)
		}
		var fragment []byte
		ended := false
		switch f := frame.(type) {
		case *http2.SettingsFrame:
			if err := l.settings(f); err != nil {
				return err
			}
			continue
		case *http2.PingFrame:
			l.pinged(f)
			continue
		case *http2.WindowUpdateFrame:
			if err := l.widen(f.StreamID, int64(f.Increment)); err != nil {
				return err
			}
			continue
		case *http2.GoAwayFrame:
			l.handler.goAway(&GoAway{
				Code: ErrorCodeName(uint32(f.ErrCode)), Last: f.LastStreamID, Debug: bytes.Clone(f.DebugData()), code: uint32(f.ErrCode),
			}, now)
			continue
		case *http2.RSTStreamFrame:
			l.handler.reset(f.StreamID, uint32(f.ErrCode), now)
			continue
		case *http2.DataFrame:
			if owed += int(f.Length); owed >= streamWindow {
				l.credit(0, owed)
				owed = 0
			}
			l.handler.data(f.StreamID, f.Data(), int(f.Length), f.StreamEnded(), now)
			continue
		case *http2.HeadersFrame:
			open.stream, open.end, open.start, open.pushed = f.StreamID, f.StreamEnded(), now, false
			fragment, ended = f.HeaderBlockFragment(), f.HeadersEnded()
		case *http2.PushPromiseFrame:
			// Refused by our settings. Its block still changes the tables.
			open.stream, open.pushed = f.StreamID, true
			fragment, ended = f.HeaderBlockFragment(), f.HeadersEnded()
			l.control(func(w *http2.Framer) { w.WriteRSTStream(f.PromiseID, http2.ErrCodeRefusedStream) })
		case *http2.ContinuationFrame:
			if open.stream == 0 {
				return linkError(http2.ErrCodeProtocol, "CONTINUATION on stream %d without headers before", f.StreamID)
			}
			fragment, ended = f.HeaderBlockFragment(), f.HeadersEnded()
		default:
			continue // unknown frames, and priorities
		}
		if err := blocks.add(fragment); err != nil {
			return linkError(http2.ErrCodeCompression, "the headers of stream %d cannot be decoded: %v", open.stream, err)
		}
		if !ended {
			continue
		}
		fields, truncated, err := blocks.end()
		if err != nil {
			return linkError(http2.ErrCodeCompression, "the headers of stream %d cannot be decoded: %v", open.stream, err)
		}
		if !open.pushed {
			l.handler.headers(open.stream, fields, open.end, truncated, open.start, now)
		}
		open.stream = 0
	}
}

// A watched reader tells whether it failed. The framer gives the same error for a frame
// that the end of the connection cuts, and for a whole one that lacks a field.
type watched struct {
	*bufio.Reader
	ended bool
}

func (w *watched) Read(p []byte) (int, error) {
	n, err := w.Reader.Read(p)
	w.ended = w.ended || err != nil
	return n, err
}

// readError tells a frame that cannot be read from a connection that ended.
func readError(framer *http2.Framer, err error) error {
	var ofConnection http2.ConnectionError
	var ofStream http2.StreamError
	detail := err.Error()
	if framer.ErrorDetail() != nil {
		detail = framer.ErrorDetail().Error()
	}
	switch {
	case errors.As(err, &ofConnection):
		return linkError(http2.ErrCode(ofConnection), "%s", detail)
	case errors.As(err, &ofStream):
		return linkError(ofStream.Code, "%s", detail)
	case errors.Is(err, http2.ErrFrameTooLarge):
		return linkError(http2.ErrCodeFrameSize, "%s", detail)
	}
	return err
}

func (l *link) settings(f *http2.SettingsFrame) error {
	if f.IsAck() {
		return nil
	}
	l.mu.Lock()
	err := f.ForeachSetting(func(s http2.Setting) error {
		switch s.ID {
		case http2.SettingMaxFrameSize:
			if s.Val < minFrameSize || s.Val >= 1<<24 {
				return linkError(http2.ErrCodeProtocol, "a frame size of %d in its settings", s.Val)
			}
			l.maxFrame = int(s.Val)
		case http2.SettingInitialWindowSize:
			change := int64(s.Val) - l.initial
			l.initial = int64(s.Val)
			for stream := range l.windows {
				if l.windows[stream] += change; l.windows[stream] > maxWindow {
					return linkError(http2.ErrCodeFlowControl, "a window larger than the maximum")
				}
			}
		case http2.SettingMaxConcurrentStreams:
			l.maxStreams, l.limited = s.Val, true
		case http2.SettingHeaderTableSize:
			if l.encoder != nil {
				l.encoder.SetMaxDynamicTableSizeLimit(min(s.Val, tableSize))
			}
		}
		return nil
	})
	l.notify()
	if !l.isSettled {
		l.isSettled = true
		close(l.settled)
	}
	l.mu.Unlock()
	if err == nil {
		l.control(func(f *http2.Framer) { f.WriteSettingsAck() })
	}
	return err
}

func (l *link) pinged(f *http2.PingFrame) {
	if !f.IsAck() {
		data := f.Data
		l.control(func(w *http2.Framer) { w.WritePing(true, data) })
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ping != nil {
		close(l.ping)
		l.ping = nil
	}
}

func (l *link) widen(stream uint32, n int64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if stream == 0 {
		if l.window += n; l.window > maxWindow {
			return linkError(http2.ErrCodeFlowControl, "a window larger than the maximum")
		}
	} else if _, open := l.windows[stream]; !open {
		return nil
	} else if l.windows[stream] += n; l.windows[stream] > maxWindow {
		return linkError(http2.ErrCodeFlowControl, "a window larger than the maximum")
	}
	l.notify()
	return nil
}
