package text

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/JoshuaMart/voight/internal/service"
	"github.com/JoshuaMart/voight/internal/store"
)

// Search writes one line per exchange.
func Search(r *service.SearchResult) string {
	w := newWriter()
	for i := range r.Exchanges {
		w.line("%s", Exchange(&r.Exchanges[i]))
	}
	if len(r.Exchanges) == 0 {
		w.line("no exchange matches")
	}
	switch {
	case r.Before != "" && r.Total > 0:
		w.line("%s in all, more: add --before %s", plural(r.Total, "exchange"), r.Before)
	case r.Before != "":
		w.line("more: add --before %s", r.Before)
	case r.Total > 0:
		w.line("%s in all", plural(r.Total, "exchange"))
	}
	if len(r.Unwritten) > 0 {
		w.line("not here: the exchanges of %s, which cannot be written yet", strings.Join(r.Unwritten, ", "))
	}
	w.recording(&r.Recording)
	return w.String()
}

// recording writes what is missing from the traffic of the browser.
func (w *writer) recording(r *service.Recording) {
	if r.Failing != "" {
		w.line("RECORDING STOPPED since %s: %s. The browser goes on, and %s wait in memory", r.Since.Format(time.RFC3339), r.Failing, size(int64(r.Waiting)))
	}
	if r.Missed > 0 {
		w.line("not here: %d exchanges of the browser, lost so far", r.Missed)
	}
	for _, g := range r.Gaps {
		w.line("not here: %d exchanges of the browser, from %s to %s: %s", g.Exchanges, g.From.Format(time.RFC3339), g.To.Format(time.RFC3339), g.Reason)
	}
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
	if r.Connection != nil {
		w.line("made by %s, %s, connected to %s%s", r.Exchange.Actor, r.Exchange.At.Format(time.RFC3339), r.Connection.Remote, secured(r.Connection.TLS))
	}
	for i := range r.Chain {
		w.line("replays %s", Exchange(&r.Chain[i]))
	}
	if len(r.Secrets) > 0 {
		w.line("sent with the value of %s", strings.Join(r.Secrets, ", "))
	}
	w.hooks(r.Hooks, r.MoreHooks, id)
	if r.Times != nil {
		for _, rule := range r.Exchange.Rules {
			w.line("rule %s", inline(rule))
		}
	}
	for _, n := range r.Notes {
		w.line("note by %s, %s: %s", n.Actor, n.At.Format(time.RFC3339), inlineNote(n.Text))
	}
	w.browser("what the browser sent", r.BrowserRequest, "read "+id+" --browser --request")
	w.message("request", r.Request, "read "+id+" --request")
	if r.Interim != nil {
		w.notices("interim responses", r.Interim.Notices)
		w.excerpt(fmt.Sprintf("heads of %d interim responses", r.Interim.Count), r.Interim.Heads, "read "+id+" --interim")
	}
	w.message("response", r.Response, "read "+id+" --response")
	w.browser("what the browser received", r.BrowserResponse, "read "+id+" --browser --response")
	if r.Leftover != nil {
		w.excerpt(leftover, r.Leftover, "read "+id+" --leftover")
	}
	if r.Messages != nil {
		w.messages(r.Messages, r.Asked.Message > 0, "read "+id+" --messages")
	}
	again := "read " + id
	if r.Asked.Side != "" {
		again += " --" + strings.ReplaceAll(r.Asked.Side, "browser-", "browser --")
	}
	if r.Found != nil {
		w.line("found %d times", *r.Found)
		for _, m := range r.Matches {
			where := strings.TrimSpace(m.Side + " " + m.View)
			if m.Message > 0 {
				where = fmt.Sprintf("message %d", m.Message)
			}
			same := ""
			if m.Here > 0 {
				same = fmt.Sprintf(", and %d more in this text", m.Here)
			}
			if m.Same > 0 {
				same += fmt.Sprintf(", and %d more with the same text around", m.Same)
			}
			w.line("%s at offset %d%s:", where, m.Offset, same)
			if around, err := m.Around.Data(); err == nil {
				w.data(around)
			}
		}
		if r.Next > 0 {
			how := ""
			if r.Asked.Regexp {
				how = " --regexp"
			}
			if r.Asked.Length > 0 {
				how += fmt.Sprintf(" --length %d", r.Asked.Length)
			}
			w.line("cut: %d places left, read on with: %s --grep %s%s --from %d", *r.Found-r.Next, again, Argument(r.Asked.Grep), how, r.Next)
		}
	}
	if r.Value != nil {
		w.excerpt("value", r.Value, again+" --json-path "+Argument(r.Asked.JSON))
	}
	if r.Links != nil {
		w.links(r.Links, r.Asked.From, "read "+id+" --links")
	}
	return w.String()
}

// secured describes TLS on the side of the target.
func secured(t *store.TLS) string {
	if t == nil {
		return ""
	}
	line := ", " + t.Version
	if t.Protocol != "" {
		line += ", " + inline(t.Protocol)
	}
	if t.Valid != nil && !*t.Valid {
		line += ", certificate not valid: " + inline(t.Problem)
	}
	return line
}

func (w *writer) browser(what string, f *service.BrowserForm, more string) {
	if f == nil {
		return
	}
	if f.BodyUnchanged {
		what += " (its body is the same)"
	}
	w.excerpt(what, f.Excerpt, more)
}

// messages writes those of a WebSocket. alone is true for one asked for by its
// number.
func (w *writer) messages(all *service.Messages, alone bool, more string) {
	if !alone {
		w.line("%d WebSocket messages", all.Count)
	}
	last := 0
	for _, m := range all.Shown {
		way := "from the target"
		if m.Outgoing {
			way = "to the target"
		}
		last = m.Number
		w.excerpt(fmt.Sprintf("message %d %s, %s, %s", m.Number, way, m.Kind, m.At.Format("15:04:05.000")), m.Content, fmt.Sprintf("%s %d", more, m.Number))
	}
	if left := all.Count - last; !alone && left > 0 && last > 0 {
		w.line("cut: %d messages left, read on with: %s --from %d", left, more, last+1)
	}
}

// Argument writes a value for a command line.
func Argument(s string) string {
	safe := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._-/:@,", r)
	}
	if s != "" && s[0] != '-' && strings.IndexFunc(s, func(r rune) bool { return !safe(r) }) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(Escape([]byte(s)), "'", `'\''`) + "'"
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
	if m.Head != nil {
		w.excerpt(side+" head", m.Head, more+" --head")
	}
	if m.Body != nil {
		w.excerpt(side+" body", m.Body, more+" --body")
	} else if m.Empty && side == "response" {
		w.line("empty body")
	}
}
