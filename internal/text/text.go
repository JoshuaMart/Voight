// Package text writes the answers of the service for a reader, human or model:
// compact, one fact per line, the identifier first.
//
// What a target sent stands between two markers that it cannot guess, and its
// control characters are written \xNN, so that they act on no terminal. Nothing
// is removed.
package text

import (
	"crypto/rand"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/service"
)

// A writer builds one answer.
type writer struct {
	strings.Builder
	marker string
}

func newWriter() *writer {
	return &writer{marker: strings.ToLower(rand.Text()[:10])}
}

func (w *writer) line(format string, args ...any) {
	fmt.Fprintf(w, format+"\n", args...)
}

// data writes what came from a target.
func (w *writer) data(content []byte) {
	shown := Escape(content)
	w.line("--- target data %s ---", w.marker)
	w.WriteString(shown)
	if !strings.HasSuffix(shown, "\n") {
		w.WriteByte('\n')
	}
	w.line("--- end %s ---", w.marker)
}

// Escape writes bytes for a terminal. A line ending CRLF is shown as LF.
func Escape(data []byte) string {
	var b strings.Builder
	for i := 0; i < len(data); {
		r, size := utf8.DecodeRune(data[i:])
		switch {
		case r == '\r' && i+1 < len(data) && data[i+1] == '\n':
		case r == '\n', r == '\t', unicode.IsPrint(r) && !(r == utf8.RuneError && size == 1):
			b.WriteRune(r)
		case r == utf8.RuneError && size == 1, r < 0x80:
			fmt.Fprintf(&b, `\x%02x`, data[i])
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
		i += size
	}
	return b.String()
}

// maxInline bounds a value of the target inside a line.
const maxInline = 200

// inline writes a value of the target inside a line.
func inline(s string) string {
	shown := strings.ReplaceAll(Escape([]byte(s)), "\n", `\n`)
	if len(shown) <= maxInline {
		return shown
	}
	end := maxInline
	for !utf8.RuneStart(shown[end]) {
		end--
	}
	return fmt.Sprintf("%s...(%d bytes)", shown[:end], len(s))
}

func size(n int64) string {
	switch {
	case n < 1000:
		return fmt.Sprintf("%d B", n)
	case n < 1000_000:
		return fmt.Sprintf("%.1f KB", float64(n)/1000)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/1000_000)
}

// times writes how long an answer took: to its first byte, and to its last one when that is
// far later.
func times(first, whole *float64) string {
	if whole == nil {
		return millis(*first)
	}
	return millis(*first) + ", whole in " + millis(*whole)
}

func millis(ms float64) string {
	if ms < 10 {
		return fmt.Sprintf("%.1f ms", ms)
	}
	return fmt.Sprintf("%.0f ms", ms)
}

func url(scheme, host string, port int, path string) string {
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if scheme == "http" && port != 80 || scheme == "https" && port != 443 {
		host = fmt.Sprintf("%s:%d", host, port)
	}
	if path != "" && !strings.HasPrefix(path, "/") {
		path = " " + path // an absolute URL, or anything else
	}
	return scheme + "://" + host + inline(path)
}

// changedQuery says what differs between the queries of two paths, as the reader sees
// them: a secret is hidden before anything is split.
func changedQuery(before, after string) (all []string) {
	pieces := func(path string) []string {
		_, query, _ := strings.Cut(path, "?")
		return strings.FieldsFunc(query, func(c rune) bool { return c == '&' })
	}
	left := map[string]int{}
	for _, piece := range pieces(before) {
		left[piece]++
	}
	names := map[string]int{} // of what is new, to tell a change from a parameter that went away
	for _, piece := range pieces(after) {
		if left[piece] > 0 {
			left[piece]--
			continue
		}
		name, _, _ := strings.Cut(piece, "=")
		names[name]++
		all = append(all, piece)
	}
	for _, piece := range pieces(before) {
		if left[piece] == 0 {
			continue
		}
		left[piece]--
		if name, _, _ := strings.Cut(piece, "="); names[name] > 0 {
			names[name]--
		} else {
			all = append(all, "without "+name)
		}
	}
	return all
}

// changes says what a replay changed that its line would not show: in its address when that
// is cut, and in the rest of the request.
func changes(e *service.Exchange) string {
	const most = 3
	var all []string
	if e.BasePath != "" && len(Escape([]byte(e.Path))) > maxInline {
		changed := changedQuery(e.BasePath, e.Path)
		for _, one := range changed[:min(len(changed), most)] {
			all = append(all, inline(short(one)))
		}
		if more := len(changed) - most; more > 0 {
			all = append(all, fmt.Sprintf("%d more", more))
		}
	}
	if e.Changed != "" {
		all = append(all, inline(e.Changed))
	}
	if len(all) == 0 {
		return ""
	}
	return " with " + strings.Join(all, ", ")
}

// gaveUp says how long an answer was waited for, and how long the connection took to open:
// a slow program is not a host that does not answer.
func gaveUp(e *service.Exchange) string {
	if e.GaveUpMS == nil {
		return ""
	}
	what := ", "
	if e.Status == 0 && e.ResponseSize == 0 {
		what += "nothing in "
	} else {
		what += "not whole "
	}
	what += millis(*e.GaveUpMS) + " after the request"
	if e.OpenedMS != nil {
		what += ", connected in " + millis(*e.OpenedMS)
	}
	return what
}

// Exchange writes the line of an exchange.
func Exchange(e *service.Exchange) string {
	method := inline(e.Method)
	if method == "" {
		method = "(no request)"
	}
	parts := []string{e.ID, method + " " + url(e.Scheme, e.Host, e.Port, e.Path)}
	switch {
	case e.NotSent != "":
		parts = append(parts, "not sent: "+inline(e.NotSent))
	case e.Status != 0 || e.ResponseSize > 0 || e.Outcome == "complete":
		parts = append(parts, fmt.Sprint(e.Status))
		if e.Type != "" {
			parts = append(parts, inline(e.Type))
		}
		parts = append(parts, size(e.ResponseSize))
	default:
		parts = append(parts, "no response")
	}
	if e.WaitMS != nil {
		parts = append(parts, times(e.WaitMS, e.WholeMS))
	}
	if e.Protocol == engine.ProtocolHTTP2 {
		parts = append(parts, "HTTP/2")
	}
	switch {
	case e.NotSent != "" || e.Outcome == "complete":
	case e.Open:
		parts = append(parts, "still open")
	case e.Outcome == "unread":
		parts = append(parts, "not read to its end")
	case e.Outcome == "client-closed":
		parts = append(parts, "given up by the browser")
	default:
		parts = append(parts, "ended by: "+e.Outcome+gaveUp(e))
	}
	if e.Reset != "" {
		parts = append(parts, "stream reset: "+e.Reset)
	}
	if e.Assumed {
		parts = append(parts, "pairing assumed")
	}
	if e.Base != "" {
		parts = append(parts, "replays "+e.Base+changes(e))
	}
	if e.Actor != "owner" {
		parts = append(parts, "by "+e.Actor)
	}
	if len(e.Rules) > 0 {
		parts = append(parts, "rules applied")
	}
	if len(e.Callbacks) > 0 {
		parts = append(parts, "CALLBACKS: "+service.CountCallbacks(e.Callbacks))
	}
	if len(e.Tags) > 0 {
		parts = append(parts, "["+strings.Join(e.Tags, ", ")+"]")
	}
	return strings.Join(parts, "  ")
}

func (w *writer) notices(side string, all []service.Notice) {
	for _, n := range all {
		times := ""
		if n.Count > 1 {
			times = fmt.Sprintf(" (%d times)", n.Count)
		}
		w.line("%s: %s at offset %d, %s%s", side, n.Kind, n.Offset, inline(n.Detail), times)
	}
}

// excerpt writes a part of a content, and how to read on. more is the call that
// reads it, without its offset.
func (w *writer) excerpt(what string, e *service.Excerpt, more string) {
	details := []string{fmt.Sprintf("%d bytes", e.Size)}
	if e.Encoding != "" {
		details = append(details, "decoded from "+inline(e.Encoding))
	}
	if e.Wire > 0 {
		details = append(details, size(e.Wire)+" on the wire")
	}
	if e.From > 0 {
		details = append(details, fmt.Sprintf("from %d", e.From))
	}
	if e.Problem != "" {
		details = append(details, inline(e.Problem))
	}
	if e.Binary != "" {
		w.line("%s, %s: %s", what, strings.Join(details, ", "), e.Binary)
		return
	}
	w.line("%s, %s:", what, strings.Join(details, ", "))
	content, err := e.Content.Data()
	if err != nil || len(content) == 0 {
		return
	}
	w.data(content)
	if left := e.Size - e.From - len(content); left > 0 {
		w.line("cut: %d bytes left, read on with: %s --from %d", left, more, e.From+len(content))
	}
}

// Error writes an error of the service.
func Error(e *service.Error) string {
	line := e.Message
	if len(e.Exchanges) > 0 {
		line += "\nrecorded as " + strings.Join(e.Exchanges, " ")
	}
	return line + "\n"
}
