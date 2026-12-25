package edit

import (
	"regexp"
	"strconv"
	"strings"
)

const hexDigits = "0123456789ABCDEF"

func percent(text []byte, keep func(c byte) bool) []byte {
	out := make([]byte, 0, len(text))
	for _, c := range text {
		if keep(c) {
			out = append(out, c)
		} else {
			out = append(out, '%', hexDigits[c>>4], hexDigits[c&15])
		}
	}
	return out
}

func isPlain(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0
}

// Placeholder is the name of a secret, such as {{e412.cookie.session}}. Its value
// takes its place at the last moment, as it is.
var Placeholder = regexp.MustCompile(`\{\{([A-Za-z0-9_-]+)\.(cookie|set-cookie|authorization|proxy-authorization)(?:\.([^{}\r\n]+))?\}\}`)

// encodeQuery writes a name or a value of a query or a form.
func encodeQuery(text []byte) []byte {
	var out []byte
	at := 0
	for _, p := range Placeholder.FindAllIndex(text, -1) {
		out = append(append(out, percent(text[at:p[0]], isPlain)...), text[p[0]:p[1]]...)
		at = p[1]
	}
	return append(out, percent(text[at:], isPlain)...)
}

// encodePath only encodes what would end the path or the line. A percent sign
// stays: a path is given as it is written.
func encodePath(text []byte) []byte {
	return percent(text, func(c byte) bool { return c > ' ' && c < 0x7f && c != '#' })
}

// encodeEnds only encodes what would end the URL or the line.
func encodeEnds(text []byte) []byte {
	return percent(text, func(c byte) bool { return c > ' ' && c != 0x7f && c != '#' })
}

// encodeCookie only encodes what would end the cookie or the line.
func encodeCookie(text []byte) []byte {
	return percent(text, func(c byte) bool { return c >= ' ' && c != 0x7f && c != ';' })
}

// decodeQuery undoes %41 and +, and leaves what is malformed.
func decodeQuery(text []byte) []byte {
	out := make([]byte, 0, len(text))
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c == '+' {
			c = ' '
		} else if c == '%' && i+2 < len(text) {
			if n, err := strconv.ParseUint(string(text[i+1:i+3]), 16, 8); err == nil {
				c = byte(n)
				i += 2
			}
		}
		out = append(out, c)
	}
	return out
}
