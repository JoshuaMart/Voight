package engine

import (
	"bytes"
	"math"
	"strconv"
)

// MaxHead is the size from which a head, or the trailers of a chunked body, is
// no longer read as such. It bounds what a peer can make the engine keep. A
// head parsed from bytes alone has no limit, since its bytes are already there.
const MaxHead = 256 << 10

// A parsed message costs more than its bytes, up to a hundred times for lines of
// one letter. These limits bound what is parsed, never what is sent or kept: the
// bytes are all there, a notice says what was not listed, and the end of a
// message is found from all its headers.
const (
	// MaxHeaders is how many headers of a message are in [Message.Headers], and
	// how many trailers in [Message.Trailers].
	MaxHeaders = 2_000
	// MaxRequests is how many requests are read in the bytes of a connection.
	MaxRequests = 10_000
	// maxListed bounds the headers listed for all the messages of a connection, in
	// each direction.
	maxListed = 200_000
)

// ParseRequest reads the first request of raw. It never fails: what it could not
// understand is in the notices. The bytes after the request are returned as
// they are; those of the request and rest together are always raw.
func ParseRequest(raw []byte) (req *Request, rest []byte) {
	return parseRequest(raw, new(maxListed))
}

// parseRequest takes the headers it lists from room.
func parseRequest(raw []byte, room *int) (req *Request, rest []byte) {
	var scanner headScanner
	end := scanner.scan(raw)
	whole := end > 0
	if !whole {
		end = len(raw)
	}
	req, body := parseRequestHead(raw[:end:end], whole, room)
	ns := notices(req.Notices)
	req.readBody(raw, end, whole, body, &ns, room)
	if body.framing == FramingLength && whole && !req.Complete {
		ns.add(NoticeLengthMismatch, end, "Content-Length announces %d bytes, %d are there", body.length, len(req.Body.Bytes))
	}
	req.Notices = ns
	return req, raw[len(req.Raw):]
}

// ParseRequests reads all the requests of a stream, delimited by their declared
// framing. Blank lines after the last one are not a request: they come back in
// rest, as does what follows [MaxRequests] requests.
func ParseRequests(stream []byte) (requests []*Request, rest []byte) {
	rest = stream
	room := maxListed
	for len(rest) > 0 {
		if n := len(requests); n > 0 {
			requests[n-1].CheckNext(rest, int64(len(rest)))
			if n == MaxRequests && !isBlankLines(rest) {
				ns := notices(requests[n-1].Notices)
				ns.add(NoticeUnread, len(requests[n-1].Raw), "%d bytes after %d requests are not read", len(rest), n)
				requests[n-1].Notices = ns
				break
			}
		}
		if isBlankLines(rest) {
			break
		}
		offset := int64(len(stream) - len(rest))
		var req *Request
		req, rest = parseRequest(rest, &room)
		req.Offset = offset
		requests = append(requests, req)
	}
	return requests, rest
}

// CheckNext adds a notice when what was sent after the request does not start
// another one, which means that the request does not stop where it says. next is
// the start of these bytes, and size their number. [ParseRequests] does it; it is
// for a caller that reads one request of a connection. When next stops before
// the end of a line, nothing is concluded.
func (r *Request) CheckNext(next []byte, size int64) {
	if size == 0 {
		return
	}
	at := skipBlankLines(next, nil)
	content, end := lineEnd(next, at)
	if whole := int64(len(next)) == size; !whole && (at == len(next) || end == content) {
		return
	}
	if at < len(next) && !isBlankLines(next[at:]) {
		var other Request
		other.Raw = next
		other.parseRequestLine(other.part(at, content), nil)
		if len(other.Version.Bytes) > 0 {
			return
		}
	}
	ns := notices(r.Notices)
	ns.add(NoticeLengthMismatch, len(r.Raw), "%d bytes after the end of the request do not start another one", size)
	r.Notices = ns
}

// isBlankLines reports whether there is nothing but line endings in b. It stops
// at the first other byte: callers ask before each message of a stream, where
// reading to the end each time would be quadratic.
func isBlankLines(b []byte) bool { return len(bytes.TrimLeft(b, "\r\n")) == 0 }

// ParseResponse reads the first response of raw, as an answer to a request with
// this method: the framing of a response depends on it. It never fails, and
// returns the bytes after the response as they are. A body that runs until the
// connection closes is taken to end with raw.
func ParseResponse(raw []byte, method string) (resp *Response, rest []byte) {
	return parseResponse(raw, method, new(maxListed))
}

func parseResponse(raw []byte, method string, room *int) (resp *Response, rest []byte) {
	var scanner headScanner
	end := scanner.scan(raw)
	whole := end > 0
	if !whole {
		end = len(raw)
	}
	resp, body := parseResponseHead(raw[:end:end], method, whole, room)
	ns := notices(resp.Notices)
	resp.readBody(raw, end, whole, body, &ns, room)
	if body.framing == FramingClose && whole {
		resp.Complete = true
	}
	if body.framing == FramingLength && whole && !resp.Complete {
		ns.add(NoticeIncomplete, end, "Content-Length announces %d bytes, %d were received", body.length, len(resp.Body.Bytes))
	}
	resp.Notices = ns
	return resp, raw[len(resp.Raw):]
}

// readBody delimits the body that follows a head of headEnd bytes.
func (m *Message) readBody(raw []byte, headEnd int, whole bool, body bodyScanner, ns *notices, room *int) {
	end := headEnd
	if whole {
		body.notices = ns
		for end < len(raw) && !body.done {
			n, _ := body.next(raw[end:])
			end += n
		}
		m.Complete = body.done
		if m.Framing == FramingChunked && !m.Complete && body.state != chunkLost {
			ns.add(NoticeIncomplete, end, "the chunked body has no end")
		}
	}
	m.Raw = raw[:end:end]
	m.Body = m.part(headEnd, end)
	m.lastChunk = body.lastChunk
	if body.trailers > 0 && body.state != chunkLost {
		m.Trailers = m.parseHeaders(body.trailers, end, ns, room).listed
	}
}

// A headScanner finds the end of a head in bytes that arrive in pieces.
type headScanner struct {
	line    int  // start of the current line
	next    int  // first byte not looked at
	started bool // a line that is not blank was seen
}

// scan returns the length of the head, up to and including its blank line, or 0
// when it is not all there. Each call receives the message from its first byte.
func (s *headScanner) scan(message []byte) int {
	for {
		i := bytes.IndexByte(message[s.next:], '\n')
		if i < 0 {
			s.next = len(message)
			return 0
		}
		end := s.next + i + 1
		blank := isBlankLine(message[s.line:end])
		s.line, s.next = end, end
		if blank && s.started {
			return end
		}
		s.started = s.started || !blank
	}
}

func isBlankLine(line []byte) bool {
	return len(line) == 1 && line[0] == '\n' || len(line) == 2 && line[0] == '\r' && line[1] == '\n'
}

func isBlank(b byte) bool { return b == ' ' || b == '\t' }

// lineEnd returns the offsets where the content of the line that starts at start
// ends, and where the next line starts.
func lineEnd(raw []byte, start int) (content, next int) {
	i := bytes.IndexByte(raw[start:], '\n')
	if i < 0 {
		return len(raw), len(raw)
	}
	content, next = start+i, start+i+1
	if content > start && raw[content-1] == '\r' {
		content--
	}
	return content, next
}

// skipBlankLines returns the offset of the first line that is not blank.
func skipBlankLines(raw []byte, ns *notices) (at int) {
	for at < len(raw) {
		content, next := lineEnd(raw, at)
		if content > at || next == content {
			break
		}
		ns.add(NoticeLeadingBlankLine, at, "blank line before the start line")
		at = next
	}
	return at
}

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

// isVersion reports whether b has the form HTTP/1.1.
func isVersion(b []byte) bool {
	return len(b) == 8 && bytes.HasPrefix(b, []byte("HTTP/")) && isDigit(b[5]) && b[6] == '.' && isDigit(b[7])
}

func isDigit(b byte) bool { return '0' <= b && b <= '9' }

// parseRequestHead reads a head and prepares the reading of the body after it.
// whole is false when the head stops before its blank line.
func parseRequestHead(head []byte, whole bool, room *int) (*Request, bodyScanner) {
	req := &Request{Message: Message{Raw: head, Framing: FramingNone}}
	var ns notices
	line, mixed := req.parseLines(&ns, room)
	req.parseRequestLine(line, &ns)
	if !whole {
		ns.add(NoticeIncomplete, len(head), "the head has no end")
		req.Notices = ns
		return req, bodyScanner{framing: FramingNone}
	}
	if len(req.Version.Bytes) > 0 && req.Version.String() != "HTTP/1.0" {
		hosts, second := 0, 0
		for h := range req.each {
			if bytes.EqualFold(h.Name.Bytes, []byte("Host")) {
				if hosts++; hosts == 2 {
					second = h.Line.Offset
				}
			}
		}
		switch hosts {
		case 0:
			ns.add(NoticeNoHost, line.Offset, "no Host header")
		case 1:
		default:
			ns.add(NoticeSeveralHosts, second, "%d Host headers", hosts)
		}
	}
	d := req.readDeclaredFraming(mixed, req.Version, &ns)
	if d.encoded && !d.chunked {
		// A response would run until the close. A request has no such end: each
		// server has its own idea, or refuses it.
		ns.add(NoticeAmbiguousFraming, line.Offset, "Transfer-Encoding that does not end with chunked")
	}
	body := bodyScanner{framing: FramingNone}
	switch {
	case d.chunked:
		body = newBodyScanner(FramingChunked, 0, len(head))
	case d.hasLength:
		body = newBodyScanner(FramingLength, d.length, len(head))
	}
	body.done = body.done || body.framing == FramingNone
	req.Framing = body.framing
	req.Notices = ns
	return req, body
}

func (r *Request) parseRequestLine(line Part, ns *notices) {
	b, at := line.Bytes, line.Offset
	first := bytes.IndexByte(b, ' ')
	if first < 0 {
		r.Method = line
		r.Target, r.Version = r.part(line.End(), line.End()), r.part(line.End(), line.End())
		ns.add(NoticeStartLine, at, "request line without a target")
		return
	}
	r.Method = r.part(at, at+first)
	last := bytes.LastIndexByte(b, ' ')
	if bytes.HasPrefix(b[last+1:], []byte("HTTP/")) {
		r.Target = r.part(at+first+1, at+max(last, first+1))
		r.Version = r.part(at+last+1, line.End())
	} else {
		r.Target = r.part(at+first+1, line.End())
		r.Version = r.part(line.End(), line.End())
	}
	switch {
	case !isToken(r.Method.Bytes):
		ns.add(NoticeStartLine, at, "forbidden character in the method")
	case len(r.Version.Bytes) == 0:
		ns.add(NoticeStartLine, at, "request line without a version")
	case !isVersion(r.Version.Bytes):
		ns.add(NoticeStartLine, r.Version.Offset, "malformed version")
	case len(r.Target.Bytes) == 0:
		ns.add(NoticeStartLine, at, "request line without a target")
	case bytes.ContainsAny(r.Target.Bytes, " \t"):
		ns.add(NoticeStartLine, r.Target.Offset, "blank in the target")
	}
}

// parseResponseHead is parseRequestHead for the response to a request with this
// method.
func parseResponseHead(head []byte, method string, whole bool, room *int) (*Response, bodyScanner) {
	resp := &Response{Message: Message{Raw: head, Framing: FramingNone}}
	var ns notices
	line, mixed := resp.parseLines(&ns, room)
	resp.parseStatusLine(line, &ns)
	body := bodyScanner{framing: FramingNone}
	switch {
	case !whole:
		ns.add(NoticeIncomplete, len(head), "the head has no end")
		resp.Notices = ns
		return resp, body
	case resp.Status == 101, method == "CONNECT" && resp.Status/100 == 2:
		body.framing = FramingTunnel
	case resp.Interim(), resp.Status == 204, resp.Status == 304, method == "HEAD":
	default:
		d := resp.readDeclaredFraming(mixed, resp.Version, &ns)
		switch {
		case d.chunked:
			body = newBodyScanner(FramingChunked, 0, len(head))
		case d.hasLength && !d.encoded:
			body = newBodyScanner(FramingLength, d.length, len(head))
		default:
			body = newBodyScanner(FramingClose, 0, len(head))
		}
	}
	body.done = body.done || body.framing == FramingNone || body.framing == FramingTunnel
	resp.Framing = body.framing
	resp.Notices = ns
	return resp, body
}

func (r *Response) parseStatusLine(line Part, ns *notices) {
	b, at := line.Bytes, line.Offset
	version := bytes.IndexByte(b, ' ')
	if version < 0 {
		version = len(b)
	}
	r.Version = r.part(at, at+version)
	code := version
	for code < len(b) && b[code] == ' ' {
		code++
	}
	reason := code
	for reason < len(b) && b[reason] != ' ' {
		reason++
	}
	if digits := b[code:reason]; len(digits) == 3 && isDigit(digits[0]) && isDigit(digits[1]) && isDigit(digits[2]) {
		r.Status, _ = strconv.Atoi(string(digits))
	}
	if reason < len(b) {
		reason++
	}
	r.Reason = r.part(at+reason, line.End())
	switch {
	case !isVersion(r.Version.Bytes):
		ns.add(NoticeStartLine, at, "status line without a valid version")
	case r.Status == 0:
		ns.add(NoticeStartLine, at, "status line without a valid code")
	case code > version+1:
		ns.add(NoticeStartLine, at+version, "several spaces before the status code")
	}
}

// declared is what the headers say of the end of a message.
type declared struct {
	encoded   bool // a Transfer-Encoding is there
	chunked   bool // and its last coding is chunked
	hasLength bool // a valid Content-Length is there
	length    int64
}

// readDeclaredFraming reads the framing headers and reports each reason another
// parser may have to read them differently.
func (m *Message) readDeclaredFraming(mixed bool, version Part, ns *notices) declared {
	var d declared
	var encodings, lengths int
	var last []byte // last transfer coding
	var at int      // offset of the last framing header
	for h := range m.each {
		isEncoding := bytes.EqualFold(h.Name.Bytes, []byte("Transfer-Encoding"))
		isLength := bytes.EqualFold(h.Name.Bytes, []byte("Content-Length"))
		if !isEncoding && !isLength {
			m.checkHiddenFraming(h, ns)
			continue
		}
		at = h.Line.Offset
		m.checkFramingLine(h, mixed, ns)
		values := bytes.SplitSeq(unfold(h.Value.Bytes), []byte(","))
		if isEncoding {
			encodings++
			d.encoded = true
			for v := range values {
				coding := bytes.Trim(v, " \t")
				if isChunked(last) || !isCoding(coding) {
					ns.add(NoticeAmbiguousFraming, h.Line.Offset, "Transfer-Encoding %s", quote(h.Value.Bytes))
				}
				if len(coding) > 0 {
					last = coding
				}
			}
			continue
		}
		for v := range values {
			lengths++
			n, ok := parseLength(bytes.Trim(v, " \t"))
			if !ok {
				ns.add(NoticeInvalidLength, h.Line.Offset, "Content-Length %s", quote(h.Value.Bytes))
			} else if !d.hasLength {
				d.hasLength, d.length = true, n
			}
		}
	}
	d.chunked = isChunked(last)
	switch {
	case encodings > 0 && lengths > 0:
		ns.add(NoticeAmbiguousFraming, at, "both Content-Length and Transfer-Encoding")
	case encodings > 1:
		ns.add(NoticeAmbiguousFraming, at, "%d Transfer-Encoding headers", encodings)
	case lengths > 1:
		ns.add(NoticeAmbiguousFraming, at, "%d lengths in Content-Length", lengths)
	case encodings > 0 && version.String() == "HTTP/1.0":
		ns.add(NoticeAmbiguousFraming, at, "Transfer-Encoding in HTTP/1.0")
	}
	return d
}

// checkFramingLine reports what may make a parser miss a framing header.
func (m *Message) checkFramingLine(h Header, mixed bool, ns *notices) {
	bare := func(end int) bool {
		return end >= 1 && m.Raw[end-1] == '\n' && (end < 2 || m.Raw[end-2] != '\r')
	}
	switch {
	case len(h.Separator.Bytes) > 0 && h.Separator.Bytes[0] != ':':
		ns.add(NoticeAmbiguousFraming, h.Line.Offset, "blank before the colon of %s", h.Name)
	case bytes.IndexByte(h.Value.Bytes, '\n') >= 0:
		ns.add(NoticeAmbiguousFraming, h.Line.Offset, "folded %s", h.Name)
	case mixed && (bare(h.Line.Offset) || bare(h.Line.End())):
		ns.add(NoticeAmbiguousFraming, h.Line.Offset, "%s next to a line that ends with LF alone", h.Name)
	}
}

// checkHiddenFraming reports a header that another parser may take for a framing
// header: a name that only looks like one, or one inside a value, after a CR, an
// LF or a NUL.
func (m *Message) checkHiddenFraming(h Header, ns *notices) {
	letters := make([]byte, 0, 32)
	for _, c := range h.Name.Bytes {
		if c |= 0x20; 'a' <= c && c <= 'z' {
			if len(letters) == cap(letters) {
				break
			}
			letters = append(letters, c)
		}
	}
	if s := string(letters); s == "transferencoding" || s == "contentlength" {
		ns.add(NoticeAmbiguousFraming, h.Line.Offset, "header name close to a framing header: %s", quote(h.Name.Bytes))
		return
	}
	if !bytes.ContainsAny(h.Line.Bytes[:len(h.Line.Bytes)-len(h.Ending.Bytes)], "\r\n\x00") {
		return
	}
	lower := bytes.ToLower(h.Line.Bytes)
	if bytes.Contains(lower, []byte("transfer-encoding")) || bytes.Contains(lower, []byte("content-length")) {
		ns.add(NoticeAmbiguousFraming, h.Line.Offset, "framing header hidden inside another header")
	}
}

// unfold replaces the line breaks of a folded value with spaces.
func unfold(value []byte) []byte {
	if bytes.IndexByte(value, '\n') < 0 {
		return value
	}
	value = bytes.ReplaceAll(value, []byte("\r\n"), []byte("  "))
	return bytes.ReplaceAll(value, []byte("\n"), []byte(" "))
}

func isChunked(coding []byte) bool { return bytes.EqualFold(coding, []byte("chunked")) }

func isCoding(coding []byte) bool {
	for _, known := range []string{"chunked", "gzip", "x-gzip", "deflate", "compress", "x-compress"} {
		if bytes.EqualFold(coding, []byte(known)) {
			return true
		}
	}
	return false
}

func parseLength(value []byte) (int64, bool) {
	if len(value) == 0 {
		return 0, false
	}
	var n int64
	for _, c := range value {
		if !isDigit(c) || n > (math.MaxInt64-9)/10 {
			return 0, false
		}
		n = n*10 + int64(c-'0')
	}
	return n, true
}

// quote makes a value of the peer safe and short.
func quote(value []byte) string {
	const limit = 40
	if len(value) > limit {
		return strconv.Quote(string(value[:limit])) + "..."
	}
	return strconv.Quote(string(value))
}
