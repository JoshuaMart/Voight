package proxy

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/JoshuaMart/voight/engine"
)

const (
	// maxMessage is what is kept of a WebSocket message.
	maxMessage = 10 << 20
	// maxInflated is how far a compressed message is read. Past it, those that
	// follow and refer to it cannot be read either.
	maxInflated = 32 << 20
	// window is how far back a compressed message may refer.
	window = 32 << 10
)

// A budget bounds what all the connections together keep in memory for more than
// an instant: the messages and the bodies that must be whole to be read.
type budget struct{ left atomic.Int64 }

func (b *budget) take(n int) bool {
	if b.left.Add(-int64(n)) >= 0 {
		return true
	}
	b.left.Add(int64(n))
	return false
}

func (b *budget) give(n int) { b.left.Add(int64(n)) }

// isWebSocket reports whether a 101 starts a WebSocket.
func isWebSocket(resp *engine.Response) bool {
	for _, h := range resp.Lookup("Upgrade") {
		if strings.EqualFold(h.Value.String(), "websocket") {
			return resp.Status == 101
		}
	}
	return false
}

// newMessageReaders returns what reads the messages of a WebSocket each way, as
// the handshake settled it.
func newMessageReaders(resp *engine.Response, b *budget, record func(outgoing bool, opcode int, data []byte, size int64, problem string)) (out, in *messageReader) {
	out = &messageReader{budget: b, record: func(opcode int, data []byte, size int64, problem string) { record(true, opcode, data, size, problem) }}
	in = &messageReader{budget: b, record: func(opcode int, data []byte, size int64, problem string) { record(false, opcode, data, size, problem) }}
	for _, h := range resp.Lookup("Sec-WebSocket-Extensions") {
		for extension := range strings.SplitSeq(h.Value.String(), ",") {
			name, parameters, _ := strings.Cut(extension, ";")
			if !strings.EqualFold(strings.TrimSpace(name), "permessage-deflate") {
				continue
			}
			out.inflater, in.inflater = &inflater{keeps: true}, &inflater{keeps: true}
			for parameter := range strings.SplitSeq(parameters, ";") {
				switch strings.ToLower(strings.TrimSpace(parameter)) {
				case "client_no_context_takeover":
					out.inflater.keeps = false
				case "server_no_context_takeover":
					in.inflater.keeps = false
				}
			}
		}
	}
	return out, in
}

// A messageReader finds the messages in the bytes that go one way on a WebSocket.
// It changes nothing, and refuses nothing: the peers judge the frames.
type messageReader struct {
	budget   *budget
	inflater *inflater // nil without compression
	record   func(opcode int, data []byte, size int64, problem string)

	head    []byte // of the frame, while it is not whole
	inFrame bool
	left    uint64 // bytes of the frame to come
	masked  bool
	mask    [4]byte
	at      int  // in the mask
	control bool // the frame is not a part of the message in progress
	final   bool

	message, single partial
}

// A partial is a message in progress.
type partial struct {
	started    bool
	opcode     int
	compressed bool
	data       []byte
	size       int64
	reserved   int // taken from the budget
}

// feed reads the next bytes. A message is recorded when its last byte is there.
func (r *messageReader) feed(p []byte) {
	for len(p) > 0 || r.inFrame && r.left == 0 {
		if !r.inFrame {
			n := min(headSize(r.head)-len(r.head), len(p))
			r.head, p = append(r.head, p[:n]...), p[n:]
			if len(r.head) < headSize(r.head) {
				if len(p) == 0 {
					return
				}
				continue
			}
			r.startFrame()
			continue
		}
		n := int(min(r.left, uint64(len(p))))
		m := &r.message
		if r.control {
			m = &r.single
		}
		r.add(m, p[:n])
		p, r.left = p[n:], r.left-uint64(n)
		if r.left > 0 {
			return
		}
		r.inFrame = false
		if r.final {
			r.end(m)
		}
	}
}

// headSize returns the size of the head of a frame, or what is needed to know
// more of it.
func headSize(head []byte) int {
	if len(head) < 2 {
		return 2
	}
	size := 2
	switch head[1] & 0x7f {
	case 126:
		size += 2
	case 127:
		size += 8
	}
	if head[1]&0x80 != 0 {
		size += 4
	}
	return size
}

func (r *messageReader) startFrame() {
	h := r.head
	opcode := int(h[0] & 0x0f)
	r.final, r.masked, r.at = h[0]&0x80 != 0, h[1]&0x80 != 0, 0
	rest := h[2:]
	switch r.left = uint64(h[1] & 0x7f); r.left {
	case 126:
		r.left, rest = uint64(binary.BigEndian.Uint16(rest)), rest[2:]
	case 127:
		r.left, rest = binary.BigEndian.Uint64(rest), rest[8:]
	}
	if r.masked {
		copy(r.mask[:], rest)
	}
	r.head, r.inFrame = r.head[:0], true
	if r.control = opcode >= 8; r.control {
		r.single = partial{started: true, opcode: opcode}
		r.final = true // it cannot be cut
	} else if opcode != 0 || !r.message.started {
		r.cut(&r.message, "another message starts before its end")
		r.message = partial{started: true, opcode: opcode, compressed: h[0]&0x40 != 0}
	}
}

func (r *messageReader) add(m *partial, p []byte) {
	m.size += int64(len(p))
	keep := p[:min(len(p), max(0, maxMessage-len(m.data)))]
	if len(m.data) < int(m.size)-len(p) || len(keep) > 0 && !r.budget.take(len(keep)) {
		keep = nil // a byte is missing already: the rest would not follow
	}
	m.reserved += len(keep)
	from := len(m.data)
	m.data = append(m.data, keep...)
	if !r.masked {
		return
	}
	for i := range m.data[from:] {
		m.data[from+i] ^= r.mask[(r.at+i)&3]
	}
	r.at = (r.at + len(p)) & 3
}

func (r *messageReader) end(m *partial) {
	data, size, problem := m.data, m.size, ""
	whole := int64(len(data)) == size
	switch {
	case !m.compressed || m.opcode >= 8:
	case r.inflater == nil:
		problem = "it says that it is compressed, and the handshake did not agree on it"
	default:
		inflated, err := r.inflater.message(data, whole)
		if err != nil {
			problem = "compressed, as on the wire: " + err.Error()
			break
		}
		data, size = inflated[:min(len(inflated), maxMessage)], int64(len(inflated))
	}
	r.record(m.opcode, data, size, problem)
	r.drop(m)
}

func (r *messageReader) drop(m *partial) {
	r.budget.give(m.reserved)
	*m = partial{}
}

// cut records what came of a message that has no end.
func (r *messageReader) cut(m *partial, why string) {
	if m.started {
		if m.compressed {
			why += "; compressed, as on the wire"
		}
		r.record(m.opcode, m.data, m.size, why)
	}
	r.drop(m)
}

// close ends the messages in progress with the connection.
func (r *messageReader) close() {
	const why = "the connection ended before its end"
	r.cut(&r.message, why)
	r.cut(&r.single, why)
}

// An inflater undoes permessage-deflate one way.
type inflater struct {
	keeps bool // a message may refer to those before
	past  []byte
	lost  error // why nothing more can be read
}

var flateReaders = sync.Pool{New: func() any { return flate.NewReader(nil) }}

// message returns the text of a compressed message.
func (f *inflater) message(data []byte, whole bool) ([]byte, error) {
	if f.lost != nil {
		return nil, f.lost
	}
	text, err := f.inflate(data, whole)
	if err != nil && f.keeps {
		f.lost = fmt.Errorf("it may refer to an earlier message that was not read (%w)", err)
	}
	if err != nil {
		return nil, err
	}
	if f.keeps {
		all := text
		if len(all) < window {
			all = append(f.past, text...)
		}
		f.past = bytes.Clone(all[max(0, len(all)-window):])
	}
	return text, nil
}

func (f *inflater) inflate(data []byte, whole bool) ([]byte, error) {
	if !whole {
		return nil, errors.New("too large to be decompressed")
	}
	reader := flateReaders.Get().(io.ReadCloser)
	defer flateReaders.Put(reader)
	// The sender removes the end of the last block. An empty last one follows, so
	// that the reader finds the end.
	source := io.MultiReader(bytes.NewReader(data), strings.NewReader("\x00\x00\xff\xff\x01\x00\x00\xff\xff"))
	if err := reader.(flate.Resetter).Reset(source, f.past); err != nil {
		return nil, err
	}
	text, err := io.ReadAll(io.LimitReader(reader, maxInflated+1))
	if err != nil {
		return nil, err
	}
	if len(text) > maxInflated {
		return nil, fmt.Errorf("larger than %d MB once decompressed", maxInflated>>20)
	}
	return text, nil
}
