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
	"time"
	"unicode"
	"unicode/utf8"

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
		parts = append(parts, millis(*e.WaitMS))
	}
	switch {
	case e.NotSent != "" || e.Outcome == "complete":
	case e.Outcome == "unread":
		parts = append(parts, "not read to its end")
	default:
		parts = append(parts, "ended by: "+e.Outcome)
	}
	if e.Assumed {
		parts = append(parts, "pairing assumed")
	}
	if e.Actor != "owner" {
		parts = append(parts, "by "+e.Actor)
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
		if more == "" {
			w.line("cut: %d bytes left", left)
		} else {
			w.line("cut: %d bytes left, read on with: %s --from %d", left, more, e.From+len(content))
		}
	}
}

func (w *writer) answer(a *service.Answer) {
	w.line("%s", Exchange(&a.Exchange))
	w.notices("request", a.RequestNotices)
	w.notices("response", a.ResponseNotices)
	if a.Body != nil {
		w.excerpt("body", a.Body, "read "+a.ID+" --body")
	}
	for _, r := range a.Reflections {
		w.line("%s is reflected at offset %d of the body:", inline(r.Value), r.Offset)
		if around, err := r.Around.Data(); err == nil {
			w.data(around)
		}
	}
}

// Send writes the answer to a send: its exchanges, and what is unusual.
func Send(s *service.Sequence) string {
	w := newWriter()
	if s.WaitedMS > 0 {
		w.line("held back %s by the rate", millis(s.WaitedMS))
	}
	for i := range s.Exchanges {
		w.answer(&s.Exchanges[i])
	}
	for _, c := range s.Connections {
		if len(s.Exchanges) == 0 {
			w.line("%s  no request found in the bytes  ended by: %s", s.ID, c.Outcome)
		}
		w.connectionEnd(&c)
	}
	return w.String()
}

func (w *writer) connectionEnd(c *service.Connection) {
	if c.Error != "" {
		w.line("connection: %s", inline(c.Error))
	}
	if c.Leftover != nil {
		w.excerpt("leftover, after the last response asked for", c.Leftover, "")
	}
}

// Sequence writes a sequence: each connection with its steps, then the
// exchanges.
func Sequence(s *service.Sequence) string {
	w := newWriter()
	w.line("%s  %s  %s  %s  %d exchanges", s.ID, url(s.Scheme, s.Host, s.Port, ""), s.Outcome, millis(s.DurationMS), len(s.Exchanges))
	if s.Error != "" {
		w.line("%s", inline(s.Error))
	}
	if s.WaitedMS > 0 {
		w.line("held back %s by the rate", millis(s.WaitedMS))
	}
	for _, c := range s.Connections {
		name := inline(c.ID)
		if name == "" {
			name = "(unnamed)"
		}
		w.line("connection %s  %s  opened in %s  ended by: %s  %s", name, c.Remote, millis(c.OpenMS), c.Outcome, strings.Join(c.Exchanges, " "))
		for _, t := range c.Steps {
			w.line("  %s", step(&t))
		}
		w.connectionEnd(&c)
	}
	for i := range s.Exchanges {
		w.answer(&s.Exchanges[i])
	}
	return w.String()
}

func step(t *service.Step) string {
	what := t.Kind
	switch t.Kind {
	case "send":
		sent := "an unknown number"
		if t.Written != nil {
			sent = fmt.Sprint(*t.Written)
		}
		what = fmt.Sprintf("send %s of %d bytes in %d writes", sent, t.Size, t.Writes)
	case "read":
		what = fmt.Sprintf("read %d of %d responses", t.Got, t.Responses)
		if t.StartMS == nil {
			what = fmt.Sprintf("read %d responses", t.Responses)
		}
	case "sleep":
		what = "sleep " + millis(t.Millis)
	case "signal", "wait", "barrier":
		what += " " + inline(t.Name)
	}
	parts := []string{what, t.Outcome}
	if t.StartMS != nil {
		parts = append([]string{"+" + millis(*t.StartMS)}, parts...)
		if took := *t.EndMS - *t.StartMS; took >= 1 && t.Kind != "sleep" {
			parts = append(parts, "after "+millis(took))
		}
	}
	if t.Error != "" {
		parts = append(parts, inline(t.Error))
	}
	return strings.Join(parts, "  ")
}

// Search writes one line per exchange.
func Search(r *service.SearchResult) string {
	w := newWriter()
	for i := range r.Exchanges {
		w.line("%s", Exchange(&r.Exchanges[i]))
	}
	if len(r.Exchanges) == 0 {
		w.line("no exchange matches")
	}
	if r.Before != "" {
		w.line("more: add --before %s", r.Before)
	}
	return w.String()
}

// Reading writes the part of an exchange that was asked for.
func Reading(r *service.Reading) string {
	if r.Sequence != nil {
		return Sequence(r.Sequence)
	}
	w := newWriter()
	id := r.Exchange.ID
	w.line("%s", Exchange(r.Exchange))
	if r.Exchange.Sequence != "" && r.Times != nil {
		w.line("made by %s, sequence %s, %s", r.Exchange.Actor, r.Exchange.Sequence, r.Exchange.At.Format(time.RFC3339))
	}
	for _, n := range r.Notes {
		w.line("note by %s, %s: %s", n.Actor, n.At.Format(time.RFC3339), inlineNote(n.Text))
	}
	w.message("request", r.Request, "read "+id+" --request")
	for i := range r.Interim {
		w.message("interim response", &r.Interim[i], "")
	}
	w.message("response", r.Response, "read "+id+" --response")
	if r.Found != nil {
		w.line("found %d times", *r.Found)
		for _, m := range r.Matches {
			w.line("%s %s at offset %d:", m.Side, m.View, m.Offset)
			if around, err := m.Around.Data(); err == nil {
				w.data(around)
			}
		}
		if left := *r.Found - len(r.Matches); left > 0 {
			w.line("cut: %d places not shown", left)
		}
	}
	if r.Value != nil {
		w.excerpt("value", r.Value, "")
	}
	return w.String()
}

// inlineNote keeps a comment whole: it comes from the owner or an agent.
func inlineNote(s string) string {
	return strings.ReplaceAll(Escape([]byte(s)), "\n", "\n  ")
}

func (w *writer) message(side string, m *service.Message, more string) {
	if m == nil {
		return
	}
	w.notices(side, m.Notices)
	read := func(view string) string {
		if more == "" {
			return ""
		}
		return more + " --" + view
	}
	if m.Head != nil {
		w.excerpt(side+" head", m.Head, read("head"))
	}
	if m.Body != nil {
		w.excerpt(side+" body", m.Body, read("body"))
	}
}

// Configuration writes the settings in force.
func Configuration(c *service.Configuration) string {
	w := newWriter()
	list := func(hosts []string, none string) string {
		if len(hosts) == 0 {
			return none
		}
		return strings.Join(hosts, ", ")
	}
	w.line("project: %s", c.Project)
	w.line("allowed hosts: %s", list(c.Allowed, "all"))
	w.line("excluded hosts: %s", list(c.Excluded, "none"))
	if c.Rate == 0 {
		w.line("rate: no limit")
	} else {
		w.line("rate: %g requests per second for each host", c.Rate)
	}
	for _, change := range c.Changes {
		w.line("%s  %s = %s  by %s", change.At.Format(time.RFC3339), change.Name, change.Value, change.Actor)
	}
	return w.String()
}

// Projects writes one line per project.
func Projects(all []service.Project) string {
	w := newWriter()
	for _, p := range all {
		w.WriteString(Project(&p))
	}
	if len(all) == 0 {
		w.line("no project")
	}
	return w.String()
}

// Project writes the line of a project.
func Project(p *service.Project) string {
	parts := []string{p.Name}
	if p.Open {
		parts = append(parts, "open")
	}
	parts = append(parts, size(p.Size), p.Modified.Format(time.RFC3339), p.Path)
	line := strings.Join(parts, "  ") + "\n"
	if p.Recovered > 0 {
		line += fmt.Sprintf("sequences that a crash interrupted: %d, their exchanges say \"interrupted\"\n", p.Recovered)
	}
	return line
}

// Error writes an error of the service.
func Error(e *service.Error) string {
	line := e.Message
	if len(e.Exchanges) > 0 {
		line += "\nrecorded as " + strings.Join(e.Exchanges, " ")
	}
	return line + "\n"
}
