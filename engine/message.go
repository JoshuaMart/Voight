package engine

import (
	"bytes"
	"time"
)

// A Part is a piece of a message, with its place in the bytes of that message.
type Part struct {
	// Offset is the index of the first byte in [Message.Raw].
	Offset int
	// Bytes aliases [Message.Raw]. It must not be modified.
	Bytes []byte
}

// End is the offset just after the part.
func (p Part) End() int { return p.Offset + len(p.Bytes) }

// String returns the bytes as a string.
func (p Part) String() string { return string(p.Bytes) }

// A Header is one header or trailer. Name, Separator, Value and Ending follow
// each other and cover Line entirely.
type Header struct {
	// Line is the whole header: its line ending, and its next lines when it is
	// folded.
	Line Part
	// Name is what precedes the colon, or the whole line without a colon.
	Name Part
	// Separator is the colon with the blanks around it.
	Separator Part
	// Value is the value without the blanks around it.
	Value Part
	// Ending is the blanks after the value and the line ending.
	Ending Part
}

// Framing is how the end of a message was found.
type Framing string

// The framings of HTTP/1.1.
const (
	// FramingNone is a message without a body.
	FramingNone Framing = "none"
	// FramingLength is a body delimited by Content-Length.
	FramingLength Framing = "content-length"
	// FramingChunked is a body made of chunks.
	FramingChunked Framing = "chunked"
	// FramingClose is a response body that runs until the connection closes.
	FramingClose Framing = "until-close"
	// FramingTunnel is a response after which the connection no longer carries
	// this protocol: a 101, or a 2xx to CONNECT. It has no body; what follows
	// belongs to the tunnel.
	FramingTunnel Framing = "tunnel"
)

// A Message is what requests and responses share: an overlay computed from the
// bytes on the wire, which stay the reference.
//
// One of HTTP/2 has the framing [FramingStream]. It has no bytes of its own on the
// wire, so Raw is empty: its fields, pseudo-headers included, are in Headers and in
// [Message.Fields], and [Message.Listing] writes it for a reader.
type Message struct {
	// Raw is the exact bytes of the message. It must not be modified.
	Raw []byte
	// Offset is the place of the message in the bytes its connection carried in
	// that direction.
	Offset int64
	// Start and End are when the first and last bytes were sent or received: for a
	// request, the start of the write that has the first one, and the end of the
	// write that has the last one. They are zero for a message parsed from bytes
	// alone.
	Start, End time.Time
	// Headers are the header lines in their order, duplicates included, up to
	// [MaxHeaders]. A [NoticeUnlisted] says when there are more.
	Headers []Header
	// Body is the body as on the wire: a chunked one keeps its chunk sizes and its
	// trailers. See [Message.Content].
	Body Part
	// Trailers are the header lines after the last chunk.
	Trailers []Header
	// Framing is how the end of the message was found.
	Framing Framing
	// Complete reports whether the message goes to its end.
	Complete bool
	// Notices are the anomalies found.
	Notices []Notice

	lastChunk int // offset of the last chunk's size line, 0 when there is none
	headersAt int // offset of the first header line
	headersTo int // offset just after the last one
	unlisted  int // headers that are not in Headers

	fields, trailing []Field // of a message of HTTP/2
}

// Lookup returns every header with this name, ignoring case, in their order. It
// also finds those that Headers does not list, up to [MaxHeaders] in all.
func (m *Message) Lookup(name string) []Header {
	var found []Header
	for h := range m.each {
		if bytes.EqualFold(h.Name.Bytes, []byte(name)) {
			if found = append(found, h); len(found) == MaxHeaders {
				break
			}
		}
	}
	return found
}

// Content returns the body without its transfer framing: the data of the chunks
// for a chunked body, else the body itself. Compression is left as it is. The
// result may alias Raw and must not be modified.
func (m *Message) Content() []byte {
	if m.Framing != FramingChunked {
		return m.Body.Bytes
	}
	var content []byte
	scanner := bodyScanner{framing: FramingChunked}
	for rest := m.Body.Bytes; len(rest) > 0 && !scanner.done; {
		n, data := scanner.next(rest)
		if data {
			content = append(content, rest[:n]...)
		}
		rest = rest[n:]
	}
	return content
}

// AmbiguousFraming reports whether a notice puts the end of the message in
// doubt: another parser may have read the bytes that follow differently.
//
// It is never the case in HTTP/2, where the stream ends the message. A length that
// says something else is there to mislead whoever reads the message next.
func (m *Message) AmbiguousFraming() bool {
	return m.Framing != FramingStream && notices(m.Notices).framing()
}

func (m *Message) part(start, end int) Part {
	return Part{Offset: start, Bytes: m.Raw[start:end:end]}
}

// A Request is a request read in the bytes sent.
type Request struct {
	Message
	// Method, Target and Version are the parts of the request line. They are
	// bytes, not checked nor decoded. In HTTP/2, the first two are the values of
	// :method and :path, and Version is "HTTP/2".
	Method, Target, Version Part
}

// A Response is a response read in the bytes received.
type Response struct {
	Message
	// Version and Reason are the text parts of the status line.
	Version, Reason Part
	// Status is the status code, 0 when the status line, or :status, has none.
	Status int
}

// Interim reports whether the response only announces another one. A 101 does
// not: it is the last response of its connection in this protocol. HTTP/2 has no 101,
// and a response comes after one that is sent all the same.
func (r *Response) Interim() bool {
	return r.Status >= 100 && r.Status <= 199 && (r.Status != 101 || r.Framing == FramingStream)
}
