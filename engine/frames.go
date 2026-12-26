package engine

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

// The types of frames of HTTP/2, for a [Frame].
const (
	FrameData         = uint8(http2.FrameData)
	FrameHeaders      = uint8(http2.FrameHeaders)
	FramePriority     = uint8(http2.FramePriority)
	FrameRSTStream    = uint8(http2.FrameRSTStream)
	FrameSettings     = uint8(http2.FrameSettings)
	FramePushPromise  = uint8(http2.FramePushPromise)
	FramePing         = uint8(http2.FramePing)
	FrameGoAway       = uint8(http2.FrameGoAway)
	FrameWindowUpdate = uint8(http2.FrameWindowUpdate)
	FrameContinuation = uint8(http2.FrameContinuation)
)

// The flags of frames that matter most. Some have the same bit in two types.
const (
	FlagEndStream  = uint8(http2.FlagDataEndStream)
	FlagAck        = uint8(http2.FlagSettingsAck)
	FlagEndHeaders = uint8(http2.FlagHeadersEndHeaders)
	FlagPadded     = uint8(http2.FlagDataPadded)
	FlagPriority   = uint8(http2.FlagHeadersPriority)
)

// FrameTypeName returns the name of a type of frame, such as HEADERS.
func FrameTypeName(kind uint8) string { return http2.FrameType(kind).String() }

// FrameType finds a type of frame by its name, whatever its case.
func FrameType(name string) (kind uint8, known bool) {
	for kind := range uint8(0x20) {
		if strings.EqualFold(FrameTypeName(kind), name) {
			return kind, true
		}
	}
	return 0, false
}

// ErrorCodeName returns the name of an error code of HTTP/2, such as
// REFUSED_STREAM.
func ErrorCodeName(code uint32) string {
	name := http2.ErrCode(code).String()
	if strings.HasPrefix(name, "unknown") {
		return fmt.Sprintf("0x%x", code)
	}
	return name
}

// A Frame is a frame of HTTP/2 to write as given: nothing in it is checked.
type Frame struct {
	Type, Flags uint8
	Stream      uint32
	// Payload is the content of the frame. Fields, if any, are written after it as a
	// block of headers, each in full: neither a table nor the Huffman code.
	Payload []byte
	Fields  []Field
	// Length is what the frame announces, when it is not the size of its content.
	Length *uint32
}

// Append adds the bytes of the frame to b.
func (f *Frame) Append(b []byte) []byte {
	start := len(b)
	b = append(b, 0, 0, 0, f.Type, f.Flags, byte(f.Stream>>24), byte(f.Stream>>16), byte(f.Stream>>8), byte(f.Stream))
	b = appendBlock(append(b, f.Payload...), f.Fields)
	size := uint32(len(b) - start - frameHeader)
	if f.Length != nil {
		size = *f.Length
	}
	b[start], b[start+1], b[start+2] = byte(size>>16), byte(size>>8), byte(size)
	return b
}

const (
	frameHeader = 9
	// minFrameSize is what every peer accepts in a frame.
	minFrameSize = 16 << 10
)

// appendBlock writes fields as an HPACK block that depends on nothing: the same
// fields always give the same bytes, whatever was sent before. The bytes of a
// sequence can then be recorded before they leave, and read in the record.
func appendBlock(b []byte, fields []Field) []byte {
	text := func(s string) {
		if n := len(s); n < 127 {
			b = append(b, byte(n))
		} else {
			b = append(b, 127)
			for n -= 127; n >= 128; n >>= 7 {
				b = append(b, byte(n)|128)
			}
			b = append(b, byte(n))
		}
		b = append(b, s...)
	}
	for _, f := range fields {
		b = append(b, 0x10) // a literal that no table keeps
		text(f.Name)
		text(f.Value)
	}
	return b
}

// A blockReader decodes the blocks of headers of one direction of a connection. All
// go through it, those of cancelled streams too: the next ones depend on them.
type blockReader struct {
	decoder   *hpack.Decoder
	fields    []Field
	size      int
	truncated bool
}

func newBlockReader() *blockReader {
	r := &blockReader{}
	r.decoder = hpack.NewDecoder(tableSize, func(f hpack.HeaderField) {
		// A few bytes may stand for a long field, thousands of times.
		if r.size += len(f.Name) + len(f.Value) + 32; r.size > MaxHead {
			r.truncated = true
			return
		}
		r.fields = append(r.fields, Field{f.Name, f.Value})
	})
	r.decoder.SetMaxStringLength(maxString)
	return r
}

// maxString is the largest name or value. A longer one ends the connection: the
// decoder cannot go past it, and nothing after it could be read.
const maxString = 4 * MaxHead

// tableSize is that of the dynamic table until a peer says otherwise.
const tableSize = 4096

// add decodes a piece of a block.
func (r *blockReader) add(fragment []byte) error {
	_, err := r.decoder.Write(fragment)
	return err
}

// end returns the fields of the block, and whether some were dropped.
func (r *blockReader) end() (fields []Field, truncated bool, err error) {
	fields, truncated, err = r.fields, r.truncated, r.decoder.Close()
	r.fields, r.size, r.truncated = nil, 0, false
	return fields, truncated, err
}

// PartKind names what a [StreamPart] is.
type PartKind string

// The kinds of a [StreamPart].
const (
	// PartHead is a block of headers: those of a request, of an interim or final
	// response, or the trailers.
	PartHead PartKind = "head"
	// PartData is a piece of a body.
	PartData PartKind = "data"
	// PartReset is the end of a stream by a RST_STREAM or a GOAWAY.
	PartReset PartKind = "reset"
)

// A StreamPart is something that a stream of HTTP/2 carried one way.
type StreamPart struct {
	Stream uint32
	Kind   PartKind
	Fields []Field // of a head
	Data   []byte  // of a body
	// End is true when nothing follows on the stream in this direction.
	End bool
	// Reason is why the stream was reset, such as "RST_STREAM CANCEL".
	Reason string
	// Start and At are when the first and the last bytes were sent or received.
	Start, At time.Time
}

const preface = http2.ClientPreface

// ReadStreams reads the parts of the streams in the bytes that a client sent, in
// their order. rest is what is not read as whole frames: the bytes that follow one
// whose length is wrong, for example. The parts have no times.
func ReadStreams(sent []byte) (parts []StreamPart, rest []byte) {
	parts, _, read := readStreams(sent)
	return parts, sent[read:]
}

// readStreams also returns where the frames of each part start and end.
func readStreams(sent []byte) (parts []StreamPart, places [][2]int, read int) {
	if bytes.HasPrefix(sent, []byte(preface)) {
		read = len(preface)
	}
	source := bytes.NewReader(sent[read:])
	framer := http2.NewFramer(io.Discard, source)
	framer.AllowIllegalReads = true
	blocks := newBlockReader()
	var open *StreamPart // a head without its end
	from := read
	add := func(p StreamPart, from int) {
		parts, places = append(parts, p), append(places, [2]int{from, len(sent) - source.Len()})
	}
	for {
		left := sent[read:]
		if len(left) < frameHeader || len(left)-frameHeader < int(left[0])<<16|int(left[1])<<8|int(left[2]) {
			break
		}
		// A frame that means nothing is still delimited: the next one is read.
		frame, _ := framer.ReadFrame()
		at := read
		read = len(sent) - source.Len()
		var fragment []byte
		ended := false
		switch f := frame.(type) {
		case *http2.DataFrame:
			add(StreamPart{Stream: f.StreamID, Kind: PartData, Data: bytes.Clone(f.Data()), End: f.StreamEnded()}, at)
			continue
		case *http2.RSTStreamFrame:
			add(StreamPart{Stream: f.StreamID, Kind: PartReset, Reason: resetReason(uint32(f.ErrCode)), End: true}, at)
			continue
		case *http2.HeadersFrame:
			if open != nil {
				blocks = newBlockReader() // the peer ends the connection there, whatever follows
			}
			from = at
			open = &StreamPart{Stream: f.StreamID, Kind: PartHead, End: f.StreamEnded()}
			fragment, ended = f.HeaderBlockFragment(), f.HeadersEnded()
		case *http2.ContinuationFrame:
			if open == nil {
				continue
			}
			fragment, ended = f.HeaderBlockFragment(), f.HeadersEnded()
		default:
			continue
		}
		failed := blocks.add(fragment)
		if !ended && failed == nil {
			continue
		}
		fields, _, err := blocks.end()
		if open.Fields = fields; failed != nil || err != nil {
			blocks = newBlockReader()
		}
		add(*open, from)
		open = nil
	}
	if open != nil { // no END_HEADERS: what is there is a request all the same
		open.Fields, _, _ = blocks.end()
		open.End = false
		parts, places = append(parts, *open), append(places, [2]int{from, read})
	}
	return parts, places, read
}

func resetReason(code uint32) string { return "RST_STREAM " + ErrorCodeName(code) }
