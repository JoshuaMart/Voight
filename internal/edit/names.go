package edit

import (
	"bytes"
	"crypto/rand"
	"encoding/xml"
	"regexp"
	"strings"
)

// placeholder matches the names that a value takes the place of. Any other text
// between braces is what a test of template injection sends.
var placeholder = regexp.MustCompile(`\{\{(?:~([A-Z2-7]{26})([ujx]?):)?(?:oob(?:\.(https?|smtp))?(?:\.([0-9]{1,4}[mhd]))?|` +
	`([A-Za-z0-9_-]+)\.(?:(cookie|set-cookie|authorization|proxy-authorization)(?:\.([^{}\r\n]+))?|(header|token|field)\.([^{}\r\n]+)))\}\}`)

// A Placeholder is a name whose value takes its place at the last moment.
//
// {{oob.http.7d}} is the address of a new hook, with a form and a life that may both be
// absent. The others are secrets: {{e412.cookie.session}} of an exchange, and
// {{bob.token.csrf}} of an identity. {{e412.field.csrf}} is what a form of a page has.
type Placeholder struct {
	Start, End int
	// Text is the name as the caller would write it.
	Text string
	// Mark tells a name that Voight wrote itself from the same text in a recorded
	// request. Encoding is then how to write the value: "u" for a URL or a form, "j"
	// for a JSON string, "x" for a text of XML, or empty for the value as it is.
	Mark, Encoding string

	OOB       bool
	Form, TTL string

	Owner, Kind, Name string
}

// Placeholders finds the names in a text.
func Placeholders(text []byte) (all []Placeholder) {
	for _, at := range placeholder.FindAllSubmatchIndex(text, -1) {
		group := func(i int) string {
			if at[2*i] < 0 {
				return ""
			}
			return string(text[at[2*i]:at[2*i+1]])
		}
		p := Placeholder{
			Start: at[0], End: at[1], Mark: group(1), Encoding: group(2), Form: group(3), TTL: group(4),
			Owner: group(5), Kind: group(6) + group(8), Name: group(7) + group(9),
		}
		p.OOB, p.Text = p.Owner == "", string(text[at[0]:at[1]])
		if p.Mark != "" {
			p.Text = "{{" + p.Text[len("{{~:")+len(p.Mark)+len(p.Encoding):]
		}
		all = append(all, p)
	}
	return all
}

// NewMark makes a mark, which no text recorded so far has.
func NewMark() string { return rand.Text() }

// marked is a name with a mark, such as bob.cookie.session.
func marked(mark, encoding, name string) string { return "{{~" + mark + encoding + ":" + name + "}}" }

// remark says how the names of a text are encoded where it goes: those that the caller
// wrote there, or with only those that have the mark already.
func remark(text []byte, mark, encoding string, only bool) []byte {
	if mark == "" {
		return text
	}
	var out []byte
	at := 0
	for _, p := range Placeholders(text) {
		if only && p.Mark != mark || !only && p.Mark != "" {
			continue
		}
		out = append(append(out, text[at:p.Start]...), marked(mark, encoding, strings.Trim(p.Text, "{}"))...)
		at = p.End
	}
	return append(out, text[at:]...)
}

// AppendEncoded adds a value to a text as an [Placeholder.Encoding] says.
func AppendEncoded(b, value []byte, encoding string) []byte {
	switch encoding {
	case "u":
		return append(b, percent(value, isPlain)...)
	case "j":
		return append(b, escapeJSON(value)...)
	case "x":
		return append(b, escapeXML(value)...)
	}
	return append(b, value...)
}

func escapeXML(text []byte) []byte {
	var out bytes.Buffer
	xml.EscapeText(&out, text) // a buffer does not fail
	return out.Bytes()
}

// escapeJSON writes a text inside a JSON string. Bytes that are not valid UTF-8 stay as
// they are: another value would be sent otherwise.
func escapeJSON(text []byte) []byte {
	out := make([]byte, 0, len(text))
	for _, c := range text {
		switch {
		case c == '"' || c == '\\':
			out = append(out, '\\', c)
		case c < ' ':
			out = append(out, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&15])
		default:
			out = append(out, c)
		}
	}
	return out
}
