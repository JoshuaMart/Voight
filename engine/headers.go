package engine

import "bytes"

// parseLines reads what requests and responses share in a head: the start line,
// which it returns, and the headers. mixed reports whether some lines end with
// LF alone and others do not.
func (m *Message) parseLines(ns *notices, room *int) (start Part, mixed bool) {
	at := skipBlankLines(m.Raw, ns)
	if i := bytes.IndexByte(m.Raw, 0); i >= 0 {
		ns.add(NoticeNUL, i, "NUL byte in the head")
	}
	content, next := lineEnd(m.Raw, at)
	start = m.part(at, content)
	lines, bare := 1, m.checkLine(at, content, next, ns)
	headers := m.parseHeaders(next, len(m.Raw), ns, room)
	m.Headers = headers.listed
	m.headersAt, m.headersTo, m.unlisted = next, headers.end, headers.unlisted
	lines += headers.lines
	bare += headers.bare
	mixed = bare > 0 && bare < lines
	if mixed && bytes.HasSuffix(m.Raw, []byte("\n\n")) {
		ns.add(NoticeAmbiguousFraming, len(m.Raw)-1, "head that ends with LF alone")
	}
	return start, mixed
}

// checkLine reports the line ending anomalies of a line and returns 1 when it
// ends with LF alone.
func (m *Message) checkLine(start, content, next int, ns *notices) (bare int) {
	if ns == nil {
		return 0
	}
	line := m.Raw[start:content]
	for i := bytes.IndexByte(line, '\r'); i >= 0; {
		ns.add(NoticeBareCR, start+i, "CR without LF")
		more := bytes.IndexByte(line[i+1:], '\r')
		if more < 0 {
			break
		}
		i += 1 + more
	}
	if next == content+1 {
		ns.add(NoticeBareLF, content, "line that ends with LF alone")
		return 1
	}
	return 0
}

// headers is what parseHeaders found.
type headers struct {
	listed   []Header
	unlisted int // those past the limits
	end      int // offset just after the last one
	lines    int // the blank one included
	bare     int // lines that end with LF alone
}

// parseHeaders reads the header lines from start, up to a blank line or end. It
// lists as many as the limits allow, and takes them from room.
func (m *Message) parseHeaders(start, end int, ns *notices, room *int) headers {
	var all headers
	all.lines, all.bare, all.end = m.walkHeaders(start, end, ns, func(h Header) bool {
		if len(all.listed) == MaxHeaders || *room == 0 {
			ns.add(NoticeUnlisted, h.Line.Offset, "header past those listed")
			all.unlisted++
			return true
		}
		*room--
		all.listed = append(all.listed, h)
		return true
	})
	return all
}

// each calls yield with every header of the head, listed or not.
func (m *Message) each(yield func(Header) bool) {
	for _, h := range m.Headers {
		if !yield(h) {
			return
		}
	}
	if m.unlisted == 0 {
		return
	}
	if m.Framing == FramingStream {
		at := m.Headers[len(m.Headers)-1].Line.End()
		for _, f := range m.fields[len(m.Headers):] {
			// Its text starts where the one before ends, in a listing of its own.
			h, line := streamHeader(nil, f)
			for _, p := range []*Part{&h.Line, &h.Name, &h.Separator, &h.Value, &h.Ending} {
				p.Offset += at
			}
			if at += len(line); !yield(h) {
				return
			}
		}
		return
	}
	start := m.headersAt
	if n := len(m.Headers); n > 0 {
		start = m.Headers[n-1].Line.End()
	}
	m.walkHeaders(start, m.headersTo, nil, yield)
}

// walkHeaders reads the header lines without keeping any.
func (m *Message) walkHeaders(start, end int, ns *notices, yield func(Header) bool) (lines, bare, last int) {
	raw := m.Raw[:end]
	for start < end {
		content, next := lineEnd(raw, start)
		lines++
		bare += m.checkLine(start, content, next, ns)
		if content == start {
			break
		}
		// A line that starts with a blank continues the one before.
		for next < end && isBlank(raw[next]) {
			ns.add(NoticeFolded, next, "header that continues on the next line")
			line := next
			content, next = lineEnd(raw, line)
			lines++
			bare += m.checkLine(line, content, next, ns)
		}
		h := m.parseHeader(start, content, next, ns)
		start = next
		if !yield(h) {
			break
		}
	}
	return lines, bare, start
}

func (m *Message) parseHeader(start, content, next int, ns *notices) Header {
	h := Header{Line: m.part(start, next)}
	colon := bytes.IndexByte(m.Raw[start:content], ':')
	if colon < 0 {
		ns.add(NoticeNoColon, start, "header line without a colon")
		h.Name = m.part(start, content)
		h.Separator, h.Value = m.part(content, content), m.part(content, content)
		h.Ending = m.part(content, next)
		return h
	}
	colon += start
	name := colon
	for name > start && isBlank(m.Raw[name-1]) {
		name--
	}
	value := colon + 1
	for value < content && isBlank(m.Raw[value]) {
		value++
	}
	ending := content
	for ending > value && isBlank(m.Raw[ending-1]) {
		ending--
	}
	h.Name, h.Separator = m.part(start, name), m.part(name, value)
	h.Value, h.Ending = m.part(value, ending), m.part(ending, next)
	switch {
	case name == start:
		ns.add(NoticeEmptyName, start, "header without a name")
	case !isToken(h.Name.Bytes):
		ns.add(NoticeInvalidName, start, "forbidden character in a header name")
	}
	if name < colon {
		ns.add(NoticeSpaceBeforeColon, name, "blank between a header name and its colon")
	}
	return h
}

// isToken reports whether b is a token of RFC 9110, the form of methods and
// header names.
func isToken(b []byte) bool {
	for _, c := range b {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case bytes.IndexByte([]byte("!#$%&'*+-.^_`|~"), c) >= 0:
		default:
			return false
		}
	}
	return len(b) > 0
}

// unfold replaces the line breaks of a folded value with spaces.
func unfold(value []byte) []byte {
	if bytes.IndexByte(value, '\n') < 0 {
		return value
	}
	value = bytes.ReplaceAll(value, []byte("\r\n"), []byte("  "))
	return bytes.ReplaceAll(value, []byte("\n"), []byte(" "))
}
