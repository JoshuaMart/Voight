package engine

import "bytes"

// The states of a chunked body.
const (
	chunkSize    = iota // in the digits of a size line
	chunkExt            // in the rest of a size line
	chunkData           // in the data
	chunkDataEnd        // after the data, before its CR
	chunkDataLF         // after that CR
	chunkTrailer        // after the last chunk
	chunkLost           // the format is broken: nothing delimits what follows
)

// maxChunk is the size from which a chunk size is refused, far from an overflow.
const maxChunk = 1 << 58

// A bodyScanner finds the end of a body in bytes that arrive in pieces. It keeps
// none of them, so that its memory does not depend on the peer.
type bodyScanner struct {
	framing Framing
	length  int64 // announced by Content-Length
	left    int64 // before the end of the body, or of the chunk
	done    bool

	state     int
	size      int64
	digits    bool
	cr        bool // the byte before was a CR
	line      int  // bytes in the current trailer line, without its ending
	pos       int  // offset in the message of the next byte
	sizeLine  int  // offset of the current size line
	lastChunk int  // offset of the last chunk's size line, once seen
	trailers  int  // offset of the trailers, once seen
	notices   *notices
}

func newBodyScanner(framing Framing, length int64, offset int) bodyScanner {
	return bodyScanner{
		framing: framing, length: length, left: length,
		done: framing == FramingLength && length == 0,
		pos:  offset, sizeLine: offset,
	}
}

// next consumes the first bytes of p that belong together and returns their
// number. data tells the content of the body from its chunk framing. It consumes
// at least one byte, unless p is empty or the body is done.
func (s *bodyScanner) next(p []byte) (n int, data bool) {
	switch {
	case s.done:
		return 0, false
	case s.framing == FramingLength:
		n = int(min(int64(len(p)), s.left))
		s.left -= int64(n)
		s.done = s.left == 0
		return n, true
	case s.framing != FramingChunked:
		return len(p), true
	}
	for n < len(p) && !s.done {
		if s.state == chunkData || s.state == chunkLost {
			if n > 0 {
				return n, false
			}
			n = len(p)
			if s.state == chunkData {
				n = int(min(int64(len(p)), s.left))
				if s.left -= int64(n); s.left == 0 {
					s.state = chunkDataEnd
				}
			}
			s.pos += n
			return n, true
		}
		if reason := s.step(p[n]); reason != "" {
			s.note(NoticeInvalidChunk, reason)
			s.state = chunkLost
			continue
		}
		n++
		s.pos++
	}
	return n, false
}

// step reads one byte of chunk framing. It returns why the byte cannot be there,
// without consuming it.
func (s *bodyScanner) step(b byte) (reason string) {
	switch s.state {
	case chunkSize:
		digit := bytes.IndexByte([]byte("0123456789abcdef"), b|0x20)
		if b < '0' {
			digit = -1
		}
		switch {
		case digit >= 0:
			if s.size = s.size<<4 | int64(digit); s.size >= maxChunk {
				return "chunk size too large"
			}
			s.digits = true
		case !s.digits:
			return "no chunk size where one is expected"
		case b == '\n':
			s.noteBareLF()
			s.endSizeLine()
		case b == '\r':
			s.state, s.cr = chunkExt, true
		case b == ';':
			s.state = chunkExt
		case isBlank(b):
			s.note(NoticeAmbiguousFraming, "blank after a chunk size")
			s.state = chunkExt
		default:
			return "invalid character in a chunk size"
		}
	case chunkExt:
		if b == '\n' {
			if !s.cr {
				s.noteBareLF()
			}
			s.endSizeLine()
			break
		}
		if s.cr {
			s.note(NoticeBareCR, "CR without LF in a chunk size line")
			s.note(NoticeAmbiguousFraming, "CR without LF in a chunk size line")
		}
		s.cr = b == '\r'
	case chunkDataEnd:
		switch b {
		case '\r':
			s.state = chunkDataLF
		case '\n':
			s.noteBareLF()
			s.startSizeLine()
		default:
			return "chunk data longer than its size"
		}
	case chunkDataLF:
		if b != '\n' {
			return "chunk data longer than its size"
		}
		s.startSizeLine()
	case chunkTrailer:
		if s.pos-s.trailers >= MaxHead {
			return "trailers too long"
		}
		if b != '\n' {
			if s.cr {
				s.line++ // that CR was not part of a line ending
			}
			if s.cr = b == '\r'; !s.cr {
				s.line++
			}
			break
		}
		if s.line == 0 {
			if !s.cr {
				s.note(NoticeAmbiguousFraming, "last chunk that ends with LF alone")
			}
			s.done = true
		}
		s.line, s.cr = 0, false
	}
	return ""
}

func (s *bodyScanner) startSizeLine() {
	s.state, s.size, s.digits, s.cr = chunkSize, 0, false, false
	s.sizeLine = s.pos + 1
}

func (s *bodyScanner) endSizeLine() {
	s.cr = false
	if s.size > 0 {
		s.state, s.left = chunkData, s.size
		return
	}
	s.state, s.lastChunk, s.trailers = chunkTrailer, s.sizeLine, s.pos+1
}

func (s *bodyScanner) noteBareLF() {
	s.note(NoticeBareLF, "chunk line that ends with LF alone")
	s.note(NoticeAmbiguousFraming, "chunk line that ends with LF alone")
}

func (s *bodyScanner) note(kind NoticeKind, detail string) {
	if s.notices != nil {
		s.notices.add(kind, s.pos, "%s", detail)
	}
}
