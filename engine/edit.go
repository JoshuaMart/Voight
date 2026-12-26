package engine

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strconv"
)

// A Field is a header to write.
type Field struct{ Name, Value string }

// BuildRequest writes an HTTP/1.1 request, with the line endings. Names and
// values go out as given, whatever they contain. A body gets a Content-Length,
// unless headers holds one or a Transfer-Encoding. Nothing else is added, not
// even a Host.
func BuildRequest(method, target string, headers []Field, body []byte) []byte {
	var b bytes.Buffer
	b.WriteString(method + " " + target + " HTTP/1.1\r\n")
	framed := len(body) == 0
	for _, h := range headers {
		b.WriteString(h.Name + ": " + h.Value + "\r\n")
		framed = framed || isFramingName([]byte(h.Name))
	}
	if !framed {
		b.WriteString("Content-Length: " + strconv.Itoa(len(body)) + "\r\n")
	}
	b.WriteString("\r\n")
	b.Write(body)
	return b.Bytes()
}

func isFramingName(name []byte) bool {
	return bytes.EqualFold(name, []byte("Content-Length")) || bytes.EqualFold(name, []byte("Transfer-Encoding"))
}

// A Patch is a list of changes to a message. Every byte that no change names
// stays as it is.
type Patch struct {
	message *Message
	edits   []edit
	added   []Field // to a message of HTTP/2
	content []byte
	hasBody bool
	framing bool // a change names a framing header
}

type edit struct {
	start, end int
	with       []byte
}

// Patch starts a list of changes. The parts given to the patch are those of the
// message as it is, whatever changes came before.
func (m *Message) Patch() *Patch { return &Patch{message: m} }

// Replace puts bytes in place of a part. An empty part inserts them, and no
// bytes remove it: the Line of a [Header] removes the header.
func (p *Patch) Replace(part Part, with []byte) *Patch {
	p.edits = append(p.edits, edit{start: part.Offset, end: part.End(), with: with})
	for h := range p.message.each {
		if isFramingName(h.Name.Bytes) && part.Offset < h.Line.End() && part.End() > h.Line.Offset {
			p.framing = true
		}
	}
	return p
}

// AddHeader adds a header after the others, with its line ending. It ends the line
// before it when a head that was cut left it open.
func (p *Patch) AddHeader(name, value string) *Patch {
	if p.message.Framing == FramingStream {
		p.added = append(p.added, Field{name, value})
	} else {
		end := p.message.headersTo
		line := name + ": " + value + "\r\n"
		added := slices.ContainsFunc(p.edits, func(e edit) bool { return e.start == end && bytes.HasSuffix(e.with, []byte("\n")) })
		if end > 0 && end <= len(p.message.Raw) && p.message.Raw[end-1] != '\n' && !added {
			line = "\r\n" + line
		}
		p.edits = append(p.edits, edit{start: end, end: end, with: []byte(line)})
	}
	p.framing = p.framing || isFramingName([]byte(name))
	return p
}

// SetBody replaces the content of the body and lets the lengths follow: the
// value of Content-Length changes, chunks become a single one, and a message
// without either gets a Content-Length. The trailers stay.
//
// When another change of the patch names a Content-Length or a
// Transfer-Encoding, the lengths are the caller's: content replaces the bytes of
// the body as given.
//
// In HTTP/2 the stream ends the body: a content-length follows it only when it was
// right before, and none is added.
func (p *Patch) SetBody(content []byte) *Patch {
	p.content, p.hasBody = content, true
	return p
}

// ErrAmbiguousBody is returned by [Patch.Bytes] when [Patch.SetBody] cannot tell
// which length to follow. [Patch.Replace] still can change the bytes.
var ErrAmbiguousBody = errors.New("engine: the end of the message is ambiguous, no length can follow the body")

// Bytes returns the message with its changes, or the listing of one of HTTP/2. It
// fails when two changes overlap, when one is out of the message or, in HTTP/2, not
// inside one of its fields, and with [ErrAmbiguousBody].
func (p *Patch) Bytes() ([]byte, error) {
	if p.message.Framing == FramingStream {
		return p.streamPatch()
	}
	edits := slices.Clone(p.edits)
	if p.hasBody {
		body, err := p.bodyEdits()
		if err != nil {
			return nil, err
		}
		edits = append(edits, body...)
	}
	return splice(p.message.Raw, edits)
}

// splice applies changes to bytes.
func splice(raw []byte, edits []edit) ([]byte, error) {
	// Insertions come before a replacement that starts at the same place.
	slices.SortStableFunc(edits, func(a, b edit) int {
		if a.start != b.start {
			return a.start - b.start
		}
		return min(a.end-a.start, 1) - min(b.end-b.start, 1)
	})
	var out []byte
	at := 0
	for _, e := range edits {
		if e.start < 0 || e.end < e.start || e.end > len(raw) {
			return nil, fmt.Errorf("engine: change at offset %d out of a message of %d bytes", e.start, len(raw))
		}
		if e.start < at {
			return nil, fmt.Errorf("engine: two changes overlap at offset %d", e.start)
		}
		out = append(out, raw[at:e.start]...)
		out = append(out, e.with...)
		at = e.end
	}
	return append(out, raw[at:]...), nil
}

func (p *Patch) bodyEdits() ([]edit, error) {
	m := p.message
	body := edit{start: m.Body.Offset, end: m.Body.End(), with: p.content}
	if p.framing {
		return []edit{body}, nil
	}
	for _, n := range m.Notices {
		if n.Kind.Framing() && n.Kind != NoticeLengthMismatch || n.Kind == NoticeIncomplete {
			return nil, ErrAmbiguousBody
		}
	}
	if m.Framing == FramingChunked {
		body.end, body.with = m.lastChunk, nil
		if len(p.content) > 0 {
			body.with = fmt.Appendf(nil, "%x\r\n%s\r\n", len(p.content), p.content)
		}
		return []edit{body}, nil
	}
	length := strconv.Itoa(len(p.content))
	if headers := m.Lookup("Content-Length"); len(headers) > 0 {
		value := headers[0].Value
		return []edit{{start: value.Offset, end: value.End(), with: []byte(length)}, body}, nil
	}
	if len(p.content) == 0 || m.Framing == FramingClose {
		return []edit{body}, nil
	}
	end := m.headersTo
	return []edit{{start: end, end: end, with: []byte("Content-Length: " + length + "\r\n")}, body}, nil
}
