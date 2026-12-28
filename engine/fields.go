package engine

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// HTTP/2 has no text form: a request is a list of fields, some of whose names
// start with a colon, and a body. A listing writes one for a reader and for a
// file, and loses nothing:
//
//	HTTP/2
//	:method: POST
//	:path: /login
//	cookie: a=b
//
//	the body, as it is
//
// It is no request that a server reads, and its first line says so. In a name or
// a value, a line break is \r or \n and a backslash is \\, so that one line is one
// field whatever it has. \xNN and \uNNNN are read too. The trailers follow the
// fields, after the line "HTTP/2 trailers".
const (
	listingStart    = "HTTP/2"
	listingTrailers = "HTTP/2 trailers"
	emptyName       = `\e`
)

// FramingStream is a message of HTTP/2: its body ends with its stream, whatever
// its fields say.
const FramingStream Framing = "stream"

// List writes the listing of an HTTP/2 message.
func List(fields, trailers []Field, body []byte) []byte {
	size := len(body) + 16
	for _, f := range fields {
		size += len(f.Name) + len(f.Value) + 4
	}
	b := append(make([]byte, 0, size), listingStart+"\n"...)
	for _, f := range fields {
		b = appendField(b, f)
	}
	if len(trailers) > 0 {
		b = append(b, listingTrailers+"\n"...)
		for _, f := range trailers {
			b = appendField(b, f)
		}
	}
	return append(append(b, '\n'), body...)
}

func appendField(b []byte, f Field) []byte {
	if f.Name == "" {
		b = append(b, emptyName...)
	}
	for i := range len(f.Name) {
		switch c := f.Name[i]; {
		case c == ':' && i > 0, i == 0 && (c == ' ' || c == '\t'):
			b = fmt.Appendf(b, `\x%02x`, c)
		default:
			b = appendListed(b, c)
		}
	}
	b = append(b, ": "...)
	for i := range len(f.Value) {
		b = appendListed(b, f.Value[i])
	}
	return append(b, '\n')
}

func appendListed(b []byte, c byte) []byte {
	switch c {
	case '\\':
		return append(b, `\\`...)
	case '\r':
		return append(b, `\r`...)
	case '\n':
		return append(b, `\n`...)
	}
	return append(b, c)
}

// A listing is what one says.
type listing struct {
	fields, trailers []Field
	body             []byte
	lines            []int // where each field starts, trailers included
	head             int   // size of what comes before the body
	whole            bool  // the head goes to its end
}

// ReadListing reads what [List] writes, and what a person may write instead: line
// endings CRLF, and no blank line without a body. The error says what cannot be
// read.
func ReadListing(raw []byte) (fields, trailers []Field, body []byte, err error) {
	l, err := readListing(raw)
	return l.fields, l.trailers, l.body, err
}

// readListing reads as much as it can. The error is the first problem.
func readListing(raw []byte) (l listing, err error) {
	problem := func(format string, args ...any) {
		if err == nil {
			err = fmt.Errorf(format, args...)
		}
	}
	started, inTrailers := false, false
	for at := 0; at < len(raw); {
		content, next := lineEnd(raw, at)
		line := raw[at:content]
		switch {
		case !started:
			if started = true; string(line) != listingStart {
				problem("an HTTP/2 message starts with the line %q, then has one field on each line, such as \":method: GET\"", listingStart)
				continue // it may be a field
			}
		case len(line) == 0 && next > content:
			l.head, l.body, l.whole = next, raw[next:], true
			return l, err
		case string(line) == listingTrailers:
			inTrailers = true
		default:
			f, reason := readField(line)
			if reason != "" {
				problem("line %d: %s", 1+bytes.Count(raw[:at], []byte("\n")), reason)
			}
			l.lines = append(l.lines, at)
			if inTrailers {
				l.trailers = append(l.trailers, f)
			} else {
				l.fields = append(l.fields, f)
			}
		}
		at = next
	}
	l.head = len(raw)
	if !started {
		problem("the message is empty")
	}
	return l, err
}

func readField(line []byte) (f Field, problem string) {
	colon := -1
	if len(line) > 0 {
		if colon = bytes.IndexByte(line[1:], ':'); colon >= 0 {
			colon++
		} else if line[0] == ':' {
			return Field{Name: string(line)}, "a field is written \"name: value\""
		}
	}
	if colon < 0 {
		return Field{Name: string(line)}, "a field is written \"name: value\""
	}
	name, value := line[:colon], bytes.TrimPrefix(line[colon+1:], []byte(" "))
	if string(name) != emptyName {
		f.Name, problem = readEscapes(name)
	}
	var other string
	if f.Value, other = readEscapes(value); problem == "" {
		problem = other
	}
	return f, problem
}

func readEscapes(text []byte) (s, problem string) {
	if bytes.IndexByte(text, '\\') < 0 {
		return string(text), ""
	}
	out := make([]byte, 0, len(text))
	for i := 0; i < len(text); i++ {
		if text[i] != '\\' {
			out = append(out, text[i])
			continue
		}
		next := byte(0)
		if i+1 < len(text) {
			next = text[i+1]
		}
		digits := 0
		switch next {
		case '\\':
			out = append(out, '\\')
		case 'r':
			out = append(out, '\r')
		case 'n':
			out = append(out, '\n')
		case 't':
			out = append(out, '\t')
		case 'x':
			digits = 2
		case 'u':
			digits = 4
		default:
			out = append(out, '\\')
			if problem == "" {
				problem = `a backslash is written \\, and starts \r, \n, \t, \x41 or \u00e9`
			}
			continue
		}
		i++
		if digits == 0 {
			continue
		}
		n, err := uint64(0), errors.New("cut")
		if i+digits < len(text) {
			n, err = strconv.ParseUint(string(text[i+1:i+1+digits]), 16, 4*digits)
		}
		if err != nil {
			out = append(out, '\\', next)
			if problem == "" {
				problem = fmt.Sprintf(`\%c is followed by %d hexadecimal digits`, next, digits)
			}
			continue
		}
		if i += digits; digits == 2 {
			out = append(out, byte(n))
		} else {
			out = utf8.AppendRune(out, rune(n))
		}
	}
	return string(out), problem
}

// ParseListedRequest reads the listing of a request. Like [ParseRequest], it never
// fails. The message has no Raw: its parts have the names and the values as they
// are, and their offsets only serve [Message.Patch]. Those of its notices are in
// the listing. complete tells whether its stream was ended.
func ParseListedRequest(raw []byte, complete bool) *Request {
	l, _ := readListing(raw)
	return l.request(complete)
}

// ParseListedResponse reads the listing of the answer to a request with this
// method, as [ParseListedRequest] does.
func ParseListedResponse(raw []byte, method string, complete bool) *Response {
	l, _ := readListing(raw)
	return l.response(method, complete)
}

func newListing(fields, trailers []Field, body []byte) listing {
	l := listing{fields: fields, trailers: trailers, body: body, whole: true, head: len(listingStart) + 1}
	var line []byte
	add := func(all []Field) {
		for _, f := range all {
			l.lines = append(l.lines, l.head)
			line = appendField(line[:0], f)
			l.head += len(line)
		}
	}
	add(fields)
	if len(trailers) > 0 {
		l.head += len(listingTrailers) + 1
		add(trailers)
	}
	l.head++
	return l
}

func (l *listing) request(complete bool) *Request {
	var ns notices
	r := &Request{Message: l.message(complete && l.whole, &ns), Version: Part{Bytes: []byte(listingStart)}}
	r.Method, r.Target = r.pseudo(":method"), r.pseudo(":path")
	known := map[string]int{":method": 0, ":scheme": 0, ":path": 0, ":authority": 0, ":protocol": 0}
	l.checkPseudo(known, &ns)
	method := r.Method.String()
	for _, name := range []string{":method", ":scheme", ":path"} {
		if known[name] == 0 && (name == ":method" || method != "CONNECT") && l.whole {
			ns.add(NoticePseudoHeader, 0, "the pseudo-header %s is missing", name)
		}
	}
	if known[":authority"] == 0 && len(r.Lookup("Host")) == 0 && l.whole {
		ns.add(NoticeNoHost, 0, "neither :authority nor host")
	}
	l.checkLength(&r.Message, &ns)
	r.Notices = ns
	return r
}

func (l *listing) response(method string, complete bool) *Response {
	var ns notices
	r := &Response{Message: l.message(complete && l.whole, &ns), Version: Part{Bytes: []byte(listingStart)}}
	r.Status, _ = strconv.Atoi(r.pseudo(":status").String())
	known := map[string]int{":status": 0}
	l.checkPseudo(known, &ns)
	if known[":status"] == 0 && l.whole {
		ns.add(NoticePseudoHeader, 0, "the pseudo-header :status is missing")
	}
	if method != "HEAD" && r.Status != 304 && !r.Interim() {
		l.checkLength(&r.Message, &ns)
	}
	r.Notices = ns
	return r
}

// message builds the parts, over a copy of the listing whose escapes are undone.
func (l *listing) message(complete bool, ns *notices) Message {
	size := len(listingStart) + 1
	for _, f := range l.fields {
		size += len(f.Name) + len(f.Value) + 3
	}
	m := Message{Framing: FramingStream, Complete: complete, fields: l.fields, trailing: l.trailers}
	text := append(make([]byte, 0, size), listingStart+"\n"...)
	add := func(all []Field) (listed []Header) {
		for i, f := range all {
			if i == MaxHeaders {
				ns.add(NoticeUnlisted, l.lines[i], "%d fields past those listed", len(all)-i)
				break
			}
			var h Header
			h, text = streamHeader(text, f)
			listed = append(listed, h)
		}
		return listed
	}
	m.Headers = add(l.fields)
	m.unlisted = len(l.fields) - len(m.Headers)
	if len(l.trailers) > 0 {
		text = append(text, listingTrailers+"\n"...)
		m.Trailers = add(l.trailers)
	}
	at := len(text) + 1
	for _, f := range l.fields[len(m.Headers):] {
		at += len(f.Name) + len(f.Value) + 3
	}
	m.Body = Part{Offset: at, Bytes: l.body}
	for i, f := range slices.Concat(l.fields, l.trailers) {
		checkField(f, l.lines[i], ns)
	}
	return m
}

// streamHeader adds the line of a field to a text, and returns its parts.
func streamHeader(text []byte, f Field) (Header, []byte) {
	start := len(text)
	text = append(append(append(append(text, f.Name...), ": "...), f.Value...), '\n')
	part := func(from, to int) Part { return Part{Offset: from, Bytes: text[from:to:to]} }
	name, value := start+len(f.Name), len(text)-1-len(f.Value)
	return Header{
		Line: part(start, len(text)), Name: part(start, name), Separator: part(name, value),
		Value: part(value, len(text)-1), Ending: part(len(text)-1, len(text)),
	}, text
}

func (m *Message) pseudo(name string) Part {
	for h := range m.each {
		if string(h.Name.Bytes) == name {
			return h.Value
		}
	}
	return Part{}
}

// connectionFields are those that HTTP/2 forbids, since they are about a
// connection of HTTP/1.1. A server that passes them on may be desynchronized.
var connectionFields = []string{"connection", "proxy-connection", "keep-alive", "transfer-encoding", "upgrade"}

func checkField(f Field, at int, ns *notices) {
	name := strings.TrimPrefix(f.Name, ":")
	lower := strings.ToLower(f.Name)
	switch {
	case f.Name == "":
		ns.add(NoticeEmptyName, at, "field without a name")
	case strings.IndexFunc(name, func(r rune) bool { return r >= 'A' && r <= 'Z' }) >= 0:
		ns.add(NoticeInvalidName, at, "upper case in the name %q: HTTP/2 only has lower case", clip(f.Name))
	case !isToken([]byte(name)):
		ns.add(NoticeInvalidName, at, "the name %q has a character that is forbidden", clip(f.Name))
	case slices.Contains(connectionFields, lower) || lower == "te" && !strings.EqualFold(f.Value, "trailers"):
		ns.add(NoticeConnectionField, at, "%s belongs to HTTP/1.1, and is forbidden here", lower)
	}
	if strings.ContainsAny(f.Name+f.Value, "\r\n") {
		ns.add(NoticeLineBreak, at, "line break in the field %q", clip(f.Name))
	}
	if strings.IndexByte(f.Name+f.Value, 0) >= 0 {
		ns.add(NoticeNUL, at, "NUL byte in the field %q", clip(f.Name))
	}
}

// clip bounds a name in a notice.
func clip(name string) string {
	const most = 60
	if len(name) > most {
		return name[:most] + "..."
	}
	return name
}

// checkPseudo counts the pseudo-headers of a head, and reports those out of place.
func (l *listing) checkPseudo(known map[string]int, ns *notices) {
	regular := false
	for i, f := range slices.Concat(l.fields, l.trailers) {
		if !strings.HasPrefix(f.Name, ":") {
			regular = true
			continue
		}
		count, expected := known[f.Name]
		switch {
		case i >= len(l.fields):
			ns.add(NoticePseudoHeader, l.lines[i], "pseudo-header %q in the trailers", clip(f.Name))
			continue
		case !expected:
			ns.add(NoticePseudoHeader, l.lines[i], "unknown pseudo-header %q", clip(f.Name))
			continue
		case count > 0:
			ns.add(NoticePseudoHeader, l.lines[i], "the pseudo-header %s is repeated", f.Name)
		case regular:
			ns.add(NoticePseudoHeader, l.lines[i], "the pseudo-header %s comes after a field", f.Name)
		}
		known[f.Name]++
	}
}

// checkLength compares the length announced, if any, with that of the body.
func (l *listing) checkLength(m *Message, ns *notices) {
	if !m.Complete {
		return
	}
	for i, f := range l.fields {
		if strings.EqualFold(f.Name, "Content-Length") && f.Value != strconv.Itoa(len(l.body)) {
			ns.add(NoticeLengthMismatch, l.lines[i], "content-length announces %q bytes, the stream has %d", clip(f.Value), len(l.body))
		}
	}
}

// Listing writes a message of HTTP/2 as [List] does. It is nil for one of
// HTTP/1.1, whose bytes are in Raw.
func (m *Message) Listing() []byte {
	if m.Framing != FramingStream {
		return nil
	}
	return List(m.fields, m.trailing, m.Body.Bytes)
}

// Fields returns the fields of a message of HTTP/2 and its trailers, as they are.
// They must not be modified.
func (m *Message) Fields() (fields, trailers []Field) { return m.fields, m.trailing }

// RequestFields builds the fields of a well-formed HTTP/2 request: the
// pseudo-headers, then the headers with their names in lower case. A body gets a
// content-length unless there is one. Nothing else is added.
func RequestFields(method, scheme, authority, path string, headers []Field, body []byte) []Field {
	fields := []Field{{":method", method}, {":scheme", scheme}, {":authority", authority}, {":path", path}}
	framed := len(body) == 0
	for _, h := range headers {
		name := strings.ToLower(h.Name)
		fields = append(fields, Field{name, h.Value})
		framed = framed || name == "content-length"
	}
	if !framed {
		fields = append(fields, Field{"content-length", strconv.Itoa(len(body))})
	}
	return fields
}

// streamPatch is [Patch.Bytes] for a message of HTTP/2: it returns a listing. A
// change is inside one name, one value or the body, or takes a whole field away.
func (p *Patch) streamPatch() ([]byte, error) {
	m := p.message
	body := m.Body.Bytes
	pending := slices.Clone(p.edits)
	// within applies the changes that are inside a part.
	within := func(part Part) (string, error) {
		var inside []edit
		pending = slices.DeleteFunc(pending, func(e edit) bool {
			if e.start < part.Offset || e.end > part.End() {
				return false
			}
			e.start, e.end = e.start-part.Offset, e.end-part.Offset
			inside = append(inside, e)
			return true
		})
		if len(inside) == 0 {
			return string(part.Bytes), nil
		}
		out, err := splice(part.Bytes, inside)
		return string(out), err
	}
	var fields []Field
	for h := range m.each {
		removed := false
		pending = slices.DeleteFunc(pending, func(e edit) bool {
			whole := e.start == h.Line.Offset && e.end == h.Line.End() && len(e.with) == 0
			removed = removed || whole
			return whole
		})
		if removed {
			// What else changes in it has nothing left to change.
			pending = slices.DeleteFunc(pending, func(e edit) bool { return e.start >= h.Line.Offset && e.end < h.Line.End() })
			continue
		}
		for i, e := range pending { // the separator is not chosen here
			if value, found := bytes.CutPrefix(e.with, []byte(": ")); found && e.start == h.Separator.Offset && e.end >= h.Value.Offset {
				pending[i].start, pending[i].with = h.Value.Offset, value
			}
		}
		name, err := within(h.Name)
		if err != nil {
			return nil, err
		}
		value, err := within(h.Value)
		if err != nil {
			return nil, err
		}
		fields = append(fields, Field{name, value})
	}
	fields = append(fields, p.added...)
	if p.hasBody {
		before := strconv.Itoa(len(body))
		body = p.content
		for i, f := range fields {
			// One that was wrong is the test, and stays.
			if !p.framing && strings.EqualFold(f.Name, "Content-Length") && f.Value == before {
				fields[i].Value = strconv.Itoa(len(body))
			}
		}
	} else {
		changed, err := within(m.Body)
		if err != nil {
			return nil, err
		}
		body = []byte(changed)
	}
	if len(pending) > 0 {
		return nil, fmt.Errorf("engine: the change at offset %d is not inside a name, a value or the body", pending[0].start)
	}
	return List(fields, m.trailing, body), nil
}
