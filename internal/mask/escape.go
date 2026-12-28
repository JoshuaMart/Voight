package mask

import (
	"bytes"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// places maps the offsets of a text whose escapes were undone to those of the
// text itself. Between two of them, both advance together.
type places []place

type place struct{ plain, real int }

// real returns the part of the text that gives a part of the plain one. It holds
// the escapes whole.
func (p places) real(start, end int) (int, int) {
	return p.at(start, false), p.at(end, true)
}

func (p places) at(plain int, after bool) int {
	i, exact := slices.BinarySearchFunc(p, plain, func(a place, plain int) int { return a.plain - plain })
	if exact {
		return p[i].real
	}
	if i == 0 {
		return plain
	}
	real := p[i-1].real + plain - p[i-1].plain
	if i < len(p) && real > p[i].real {
		real = p[i].real // inside a character that a long escape gives
	}
	if after && i < len(p) && p[i].plain-p[i-1].plain != p[i].real-p[i-1].real {
		return p[i].real
	}
	return real
}

// unescape undoes the escapes of URLs, of JSON and JavaScript strings, and of
// HTML, all at once. It returns nil when there is none.
func unescape(text []byte) (plain []byte, all places) {
	copied := 0
	for at := 0; at < len(text); {
		next := bytes.IndexAny(text[at:], `%\&`)
		if next < 0 {
			break
		}
		at += next
		var room [utf8.UTFMax]byte
		value, size := escape(room[:0], text[at:])
		if size == 0 {
			at++
			continue
		}
		if plain == nil {
			plain = make([]byte, 0, len(text))
		}
		plain = append(plain, text[copied:at]...)
		all = append(all, place{plain: len(plain), real: at})
		plain = append(plain, value...)
		at += size
		copied = at
		all = append(all, place{plain: len(plain), real: at})
	}
	if plain == nil {
		return nil, nil
	}
	return append(plain, text[copied:]...), all
}

// cutEscape is an escape without its end, as [escape] reads them. The first half of a
// character on two is one too.
var cutEscape = regexp.MustCompile(`(?:%[0-9a-fA-F]?|&(?:#[xX]?[0-9a-fA-F]*|[a-z]*)|` +
	`\\(?:x[0-9a-fA-F]?|u[0-9a-fA-F]{0,3}|u[dD][89abAB][0-9a-fA-F]{2}(?:\\(?:u[0-9a-fA-F]{0,3})?)?)?)$`)

// unfinished returns the size of the escape that the end of a text cuts, or 0.
func unfinished(text []byte) int {
	return len(cutEscape.Find(text[max(0, len(text)-longestEscape):]))
}

// longestEscape is the size of a character on two, in JSON.
const longestEscape = 12

// escape appends what the escape at the start of a text stands for. size is that
// of the escape, 0 when there is none.
func escape(to, text []byte) (value []byte, size int) {
	switch {
	case len(text) < 2:
	case text[0] == '%':
		if n, ok := number(text[1:], 2, 16, 8); ok {
			return append(to, byte(n)), 3
		}
	case text[0] == '&':
		end := bytes.IndexByte(text[:min(len(text), 10)], ';')
		if end < 0 {
			return nil, 0
		}
		name := string(text[1:end])
		if c, known := entities[name]; known {
			return append(to, c), end + 1
		}
		digits, base := 1, 10
		if len(name) > 1 && (name[1] == 'x' || name[1] == 'X') {
			digits, base = 2, 16
		}
		if len(name) > digits && name[0] == '#' {
			if n, ok := number(text[1+digits:], len(name)-digits, base, 32); ok && n <= utf8.MaxRune {
				return utf8.AppendRune(to, rune(n)), end + 1
			}
		}
	case text[1] == 'x':
		if n, ok := number(text[2:], 2, 16, 8); ok {
			return append(to, byte(n)), 4
		}
	case text[1] == 'u':
		n, ok := number(text[2:], 4, 16, 16)
		if !ok {
			return nil, 0
		}
		if utf16.IsSurrogate(rune(n)) && len(text) >= 12 && text[6] == '\\' && text[7] == 'u' {
			if low, ok := number(text[8:], 4, 16, 16); ok {
				return utf8.AppendRune(to, utf16.DecodeRune(rune(n), rune(low))), 12
			}
		}
		return utf8.AppendRune(to, rune(n)), 6
	default:
		if at := strings.IndexByte(`/"'\nrtbf`, text[1]); at >= 0 {
			return append(to, "/\"'\\\n\r\t\b\f"[at]), 2
		}
	}
	return nil, 0
}

var entities = map[string]byte{"amp": '&', "lt": '<', "gt": '>', "quot": '"', "apos": '\''}

// number reads the digits at the start of a text, as a number of at most this many
// bits.
func number(text []byte, digits, base, bits int) (uint64, bool) {
	if len(text) < digits {
		return 0, false
	}
	n, err := strconv.ParseUint(string(text[:digits]), base, bits)
	return n, err == nil
}
