package engine

import (
	"bytes"
	"math"
)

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
