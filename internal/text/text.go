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
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/compare"
	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/proxy"
	"github.com/JoshuaMart/voight/internal/service"
	"github.com/JoshuaMart/voight/internal/store"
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
		parts = append(parts, "ended by: "+e.Outcome)
	}
	if e.Reset != "" {
		parts = append(parts, "stream reset: "+e.Reset)
	}
	if e.Assumed {
		parts = append(parts, "pairing assumed")
	}
	if e.Base != "" {
		parts = append(parts, "replays "+e.Base)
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

func (w *writer) answer(a *service.Answer) {
	w.line("%s", Exchange(&a.Exchange))
	if len(a.Secrets) > 0 {
		w.line("sent with the value of %s: the request has %d bytes, its body %d", strings.Join(a.Secrets, ", "), a.RequestSize, a.RequestBodySize)
	}
	w.hooks(a.Hooks, a.MoreHooks, a.ID)
	w.notices("request", a.RequestNotices)
	w.notices("response", a.ResponseNotices)
	if a.Location != "" {
		w.line("location: %s", inline(a.Location))
	}
	if len(a.SetCookies) > 0 {
		w.line("sets the cookies: %s", inline(strings.Join(a.SetCookies, ", ")))
	}
	if a.Body != nil {
		w.excerpt("body", a.Body, "read "+a.ID+" --body")
	}
	for _, r := range a.Reflections {
		if r.Around == nil {
			w.line("%s is reflected at offset %d of the body: read %s --body --from %[2]d", inline(r.Value), r.Offset, a.ID)
			continue
		}
		w.line("%s is reflected at offset %d of the body:", inline(r.Value), r.Offset)
		if around, err := r.Around.Data(); err == nil {
			w.data(around)
		}
	}
	if a.ReflectionsCut != "" {
		w.line("cut: %s, find one with: read %s --grep VALUE", a.ReflectionsCut, a.ID)
	}
}

// answers writes the exchanges of a sequence.
func (w *writer) answers(s *service.Sequence) {
	for i := range s.Exchanges {
		w.answer(&s.Exchanges[i])
	}
	if n := s.NotDetailed; n > 0 {
		first := s.Exchanges[len(s.Exchanges)-n].ID
		w.line("cut: the notices and the bodies of the last %d exchanges are not shown, read each with: read %s", n, first)
	}
}

// Send writes the answer to a send: its exchanges, and what is unusual.
func Send(s *service.Sequence) string {
	w := newWriter()
	if s.WaitedMS > 0 {
		w.line("held back %s by the rate", millis(s.WaitedMS))
	}
	w.answers(s)
	for _, c := range s.Connections {
		if len(s.Exchanges) == 0 {
			w.line("%s  no request found in the bytes  ended by: %s", s.ID, c.Outcome)
		}
		w.streamFindings(&c)
		w.connectionEnd(&c)
	}
	w.hooks(s.Hooks, s.MoreHooks, s.ID)
	return w.String()
}

// streamFindings says what a send alone does not show of its steps.
func (w *writer) streamFindings(c *service.Connection) {
	for _, t := range c.Steps {
		if t.Unsent > 0 {
			w.line("%d bytes of the body did not leave: the target gave no window for them, or ended the stream", t.Unsent)
		}
	}
}

// Replay writes the answer to a replay: what differs from the original first.
func Replay(r *service.Replay) string {
	w := newWriter()
	if len(r.Accounts) > 0 {
		w.accounts(r.Accounts)
		return w.String()
	}
	w.applied(r.As)
	w.comparison(r.Comparison, false)
	w.lost(r.Lost)
	rest := Send(r.Sequence)
	return rest + w.String()
}

// lost writes what the conversions could not keep.
func (w *writer) lost(all []edit.Loss) {
	for i, l := range all {
		if i == maxLost {
			w.line("cut: %d more losses of the conversion", len(all)-i)
			break
		}
		field := ""
		if l.Field != "" {
			field = inline(l.Field) + ": "
		}
		w.line("lost in the conversion: %s%s", field, inline(l.What))
	}
}

// Draft writes a request that did not leave.
func Draft(d *service.Draft) string {
	w := newWriter()
	w.line("not sent: this is what a replay would send")
	w.lost(d.Lost)
	if d.Note != "" {
		w.line("%s", d.Note)
	}
	content, err := d.Request.Data()
	if err != nil {
		w.line("%s", inline(err.Error()))
	}
	w.data(content)
	return w.String()
}

// maxLost bounds the losses shown.
const maxLost = 20

// Comparison writes what differs between two exchanges.
func Comparison(c *service.Comparison) string {
	w := newWriter()
	w.line("%s", Exchange(&c.Before))
	w.line("%s", Exchange(&c.After))
	w.comparison(c, true)
	return w.String()
}

// comparison writes the differences. alone is false after a replay, where the
// call that reads on is another one.
func (w *writer) comparison(c *service.Comparison, alone bool) {
	if c == nil {
		return
	}
	var parts []string
	change := func(what, before, after string) {
		if before != after {
			parts = append(parts, fmt.Sprintf("%s %s -> %s", what, before, after))
		}
	}
	if c.Before.Protocol != c.After.Protocol {
		name := func(e *service.Exchange) string {
			if e.Protocol == engine.ProtocolHTTP2 {
				return "HTTP/2"
			}
			return "HTTP/1.1"
		}
		change("version", name(&c.Before), name(&c.After))
	}
	change("status", fmt.Sprint(c.Before.Status), fmt.Sprint(c.After.Status))
	change("type", inline(c.Before.Type), inline(c.After.Type))
	change("size", size(c.Before.ResponseSize), size(c.After.ResponseSize))
	if c.Before.WaitMS != nil && c.After.WaitMS != nil {
		change("time", millis(*c.Before.WaitMS), millis(*c.After.WaitMS))
	}
	if c.Before.Status == c.After.Status {
		parts = append([]string{fmt.Sprintf("status %d for both", c.After.Status)}, parts...)
	}
	if c.SameBody {
		parts = append(parts, "same body")
	}
	w.line("diff with %s: %s", c.Before.ID, strings.Join(parts, ", "))
	switch {
	case c.SameBody:
	case c.How == compare.ByByte:
		w.line("the bodies differ, and are not text")
	case c.How == compare.Unlike:
		w.line("the bodies have nothing in common")
	case c.How == compare.ByMarkup:
		w.line("the text of the page is the same, its markup is not")
	}
	if len(c.Headers)+len(c.Body) > 0 {
		var b strings.Builder
		for _, d := range c.Headers {
			fmt.Fprintf(&b, "header %s\n", difference(&d))
		}
		for _, d := range c.Body {
			fmt.Fprintf(&b, "%s\n", difference(&d))
		}
		w.data([]byte(b.String()))
	}
	if left := c.Count - c.From - len(c.Headers) - len(c.Body); left > 0 {
		noise := ""
		if c.NoiseFrom != "" {
			noise = " --noise-from " + c.NoiseFrom
		}
		w.line("cut: %d of %d differences left, read on with: compare %s %s%s --from %d", left, c.Count, c.Before.ID, c.After.ID, noise, c.Count-left)
	} else if alone && c.Count == 0 && !c.SameBody && c.How != compare.ByByte && c.How != compare.Unlike {
		w.line("nothing else differs than what changes by itself")
	}
	if c.NoiseFrom != "" {
		w.line("the original was sent again as %s, and %s", c.NoiseFrom, noise(c))
	}
	if c.NoNoise != "" {
		w.line("%s", c.NoNoise)
	}
}

func noise(c *service.Comparison) string {
	const most = 10
	if len(c.Noise) == 0 {
		return "nothing was left out"
	}
	var names []string
	for _, n := range c.Noise[:min(len(c.Noise), most)] {
		names = append(names, inline(n))
	}
	if more := len(c.Noise) - most; more > 0 {
		names = append(names, fmt.Sprintf("%d more", more))
	}
	return "what changes by itself is left out: " + strings.Join(names, ", ")
}

func difference(d *compare.Difference) string {
	switch {
	case d.Before == nil:
		return d.Where + ": added " + *d.After
	case d.After == nil:
		return d.Where + ": removed " + *d.Before
	case strings.Contains(*d.Before+*d.After, "\n"):
		return d.Where + ":\n- " + strings.ReplaceAll(*d.Before, "\n", "\n- ") + "\n+ " + strings.ReplaceAll(*d.After, "\n", "\n+ ")
	}
	return d.Where + ": " + *d.Before + " -> " + *d.After
}

const leftover = "leftover, after the last response asked for"

func (w *writer) connectionEnd(c *service.Connection) {
	if c.Error != "" {
		w.line("connection: %s", inline(c.Error))
	}
	if c.Unparsed > 0 {
		w.line("%d bytes sent are not read as requests", c.Unparsed)
	}
	if c.Leftover != nil {
		w.excerpt(leftover, c.Leftover, "read "+c.LeftoverExchange+" --leftover")
	}
}

// Sequences writes a sequence a line.
func Sequences(all *service.Sequences) string {
	w := newWriter()
	for i := range all.Sequences {
		s := &all.Sequences[i]
		counts := ""
		if s.Exchanges > 0 {
			counts = ": " + statuses(s.Statuses)
		}
		w.line("%s  %s  %s  %s  %s  %d connections  %d exchanges%s  by %s", s.ID, s.At.Format(time.RFC3339), url(s.Scheme, s.Host, s.Port, ""), s.Outcome, millis(s.DurationMS),
			s.Connections, s.Exchanges, counts, inline(s.Actor))
	}
	if len(all.Sequences) == 0 {
		w.line("no sequence with more than one request and one read")
	}
	if all.Before != "" {
		w.line("more: add --before %s", all.Before)
	}
	return w.String()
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
		version := ""
		if c.Protocol == engine.ProtocolHTTP2 {
			version = "  HTTP/2"
		}
		w.line("connection %s  %s%s  opened in %s  ended by: %s  %s", name, c.Remote, version, millis(c.OpenMS), c.Outcome, strings.Join(c.Exchanges, " "))
		w.steps(c.Steps)
		w.connectionEnd(&c)
	}
	w.answers(s)
	w.hooks(s.Hooks, s.MoreHooks, s.ID)
	return w.String()
}

// steps writes those of a connection. Requests in a row that went the same way take
// one line.
func (w *writer) steps(all []service.Step) {
	alike := func(a, b *service.Step) bool {
		return a.Kind == "request" && b.Kind == "request" && a.Outcome == b.Outcome && a.Error == b.Error && a.Size == b.Size &&
			a.Hold == b.Hold && a.IgnoreWindow == b.IgnoreWindow && a.Unsent == b.Unsent && (a.StartMS == nil) == (b.StartMS == nil)
	}
	for i := 0; i < len(all); {
		end := i + 1
		for end < len(all) && alike(&all[i], &all[end]) {
			end++
		}
		line := step(&all[i])
		if n := end - i; n > 1 {
			line += fmt.Sprintf("  and %d more like it", n-1)
			if last := all[end-1].Stream; last > 0 {
				line += fmt.Sprintf(", to stream %d", last)
			}
		}
		w.line("  %s", line)
		i = end
	}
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
	case "request":
		if t.Stream > 0 {
			what = fmt.Sprintf("request on stream %d", t.Stream)
		}
		if t.Hold {
			what += ", its end held"
		}
		if t.IgnoreWindow {
			what += ", whatever the window"
		}
		if t.Unsent > 0 {
			what += fmt.Sprintf(", %d bytes of its body did not leave", t.Unsent)
		}
	case "release":
		if t.StartMS != nil {
			what = fmt.Sprintf("release of %d requests, %d bytes", t.Released, t.Bytes)
			switch {
			case t.Packets == 1:
				what += " in one packet"
			case t.Packets > 1:
				what += fmt.Sprintf(" in %d packets, so they did not arrive together: hold fewer requests", t.Packets)
			}
			if t.Early > 0 {
				what += fmt.Sprintf(", but %d had their answer already: this target does not wait for their end, so they did not run together", t.Early)
			}
		}
	case "frames":
		what = "frames " + inline(strings.Join(t.Frames, ", "))
		if t.Written != nil && *t.Written < t.Size {
			what += fmt.Sprintf(", %d of %d bytes sent", *t.Written, t.Size)
		}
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
			w.line("%s at offset %d:", where, m.Offset)
			if around, err := m.Around.Data(); err == nil {
				w.data(around)
			}
		}
		if next := r.Asked.From + len(r.Matches); next < *r.Found {
			w.line("cut: %d places left, read on with: %s --grep %s --from %d", *r.Found-next, again, Argument(r.Asked.Grep), next)
		}
	}
	if r.Value != nil {
		w.excerpt("value", r.Value, again+" --json-path "+Argument(r.Asked.JSON))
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
	w.line("never decrypted by the proxy: %s", list(c.NeverDecrypt, "none"))
	w.rules(c.Rules)
	for i := range c.Identities {
		w.identity(&c.Identities[i])
	}
	w.kept(c.KeptConnections)
	for _, change := range c.Changes {
		w.line("%s  %s = %s  by %s", change.At.Format(time.RFC3339), change.Name, change.Value, change.Actor)
	}
	if c.ChangesLeft > 0 {
		w.line("cut: %d older changes left, read on with: configure --history --before %d", c.ChangesLeft, c.Changes[len(c.Changes)-1].ID)
	}
	return w.String()
}

func (w *writer) rules(all []proxy.Rule) {
	if len(all) == 0 {
		w.line("rules of the proxy: none")
	}
	for _, r := range all {
		w.line("rule %s", rule(&r))
	}
}

// rule writes a rule in words.
func rule(r *proxy.Rule) string {
	part := map[string]string{"line": "the start line", "body": "the body", "header": "the header " + Argument(r.Name)}[r.Part]
	find := Argument(r.Find)
	if r.Regexp {
		find = "what matches " + find
	}
	what := ""
	switch {
	case r.Action == "add" && r.Part == "header":
		what = part + " with " + Argument(r.With)
	case r.Action == "add":
		what = Argument(r.With) + " to " + part
	case r.Find == "" && r.Action == "remove":
		what = part
	case r.Find == "":
		what = "the value of " + part + " with " + Argument(r.With)
	case r.Action == "remove" && r.Part == "header":
		what = part + " when it has " + find
	case r.Action == "remove":
		what = find + " from " + part
	default:
		what = find + " with " + Argument(r.With) + " in " + part
	}
	line := fmt.Sprintf("%s: on a %s, %s %s", r.ID, r.On, r.Action, what)
	for _, c := range []struct{ name, value string }{{"host", r.If.Host}, {"method", r.If.Method}, {"path", r.If.Path}, {"status", r.If.Status}, {"type", r.If.Type}} {
		if c.value != "" {
			line += fmt.Sprintf(", if %s %s", c.name, Argument(c.value))
		}
	}
	return line
}

func (w *writer) kept(connections int) {
	if connections > 0 {
		w.line("%d connections of the browser are older than a change, and keep what was in force: restart the browser for all to follow", connections)
	}
}

// problems says what each kind of report means.
var problems = map[string]string{
	string(proxy.ReportHidden):      "never decrypted, as you asked",
	string(proxy.ReportUnreadable):  "went through unread",
	string(proxy.ReportUnreachable): "could not be reached",
	string(proxy.ReportRefused):     "the browser refused the connection",
	string(proxy.ReportRule):        "a rule failed",
}

// Left describes a request that a breakpoint let go.
func Left(l *service.Left) string {
	if l.Exchange == "" {
		return l.ID + " left, and is not recorded\n"
	}
	return l.ID + " left as " + l.Exchange + "\n"
}

// ProxyStatus writes what goes on in the live proxy.
func ProxyStatus(s *service.ProxyStatus) string {
	w := newWriter()
	if s.Address == "" {
		w.line("the live proxy does not run: start Voight without --proxy off")
	} else {
		w.line("the live proxy listens on %s, %d connections of the browser are open", s.Address, s.Connections)
	}
	if s.Held > 0 {
		w.line("%d of its requests wait at a breakpoint of the owner, in the web interface: their pages wait too", s.Held)
	}
	w.recording(&s.Recording)
	w.kept(s.KeptConnections)
	w.rules(s.Rules)
	if len(s.Ignored) > 0 {
		w.line("out of the scope, neither read nor recorded:")
	}
	for _, h := range s.Ignored {
		line := fmt.Sprintf("  %s  %d connections", inline(h.Host), h.Connections)
		if h.Excluded {
			line += "  excluded"
		}
		w.line("%s", line)
	}
	if i := slices.IndexFunc(s.Ignored, func(h service.IgnoredHost) bool { return !h.Excluded }); i >= 0 {
		w.line("to add one: configure --allow %s", Argument(strings.Join(append(slices.Clone(s.Allowed), s.Ignored[i].Host), ",")))
	}
	for _, p := range s.Problems {
		line := fmt.Sprintf("%s  %s  %d times", inline(p.Host), problems[p.Kind], p.Count)
		if p.Detail != "" {
			line += ", the last one: " + inline(p.Detail)
		}
		w.line("%s", line)
	}
	if s.NotShown > 0 {
		w.line("cut: %d more hosts or problems", s.NotShown)
	}
	return w.String()
}

// Certificate writes the certificate to install, and how.
func Certificate(c *service.Certificate) string {
	w := newWriter()
	w.WriteString(c.PEM)
	w.line("")
	w.line("name: %s", c.Name)
	w.line("SHA-256: %s", c.Fingerprint)
	w.line(`
Whoever has the private key of this authority reads the HTTPS of a browser that trusts it.
It stays in the folder of Voight. Use a browser profile made for tests, and Voight installs nothing by itself.

Save the certificate:  voight proxy certificate voight.pem

One run of Chrome, with its own profile and nothing to install (on macOS, chrome is
"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"):
  chrome --user-data-dir=/tmp/voight-chrome --proxy-server=http://%[1]s \
    --proxy-bypass-list='<-loopback>' --ignore-certificate-errors-spki-list=%[2]s
Firefox, in a profile for tests: Settings, Certificates, View Certificates, Authorities, Import, trust it for websites.
  Then Settings, Network Settings, manual proxy %[1]s, also for HTTPS.
curl:  curl --cacert voight.pem --proxy http://%[1]s https://lab.test/
To remove it later, look for its name in the same list.`, proxyAddress(c.Proxy), c.KeyHash)
	return w.String()
}

func proxyAddress(address string) string {
	if address == "" {
		return "127.0.0.1:8080"
	}
	return address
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
	if p.RecoveredBrowser > 0 {
		line += fmt.Sprintf("connections of the browser that a crash cut: %d\n", p.RecoveredBrowser)
	}
	for _, warning := range p.Warnings {
		line += "warning: " + warning + "\n"
	}
	return line
}

// Export writes where a copy of the project is.
func Export(e *service.Export) string {
	if e.Blank {
		return "exported to " + e.Path + ", with stars in place of the secrets: a replay from it is not authenticated\n"
	}
	return "exported to " + e.Path + "\n"
}

// HAR writes what became of an export, and what the file lacks.
func HAR(e *service.HARExport) string {
	w := newWriter()
	secrets := "with their secrets in clear"
	if e.Masked {
		secrets = "with labels in place of the secrets"
	}
	w.line("%d exchanges exported to %s, %s", e.Exchanges, e.File, secrets)
	for _, l := range e.Lost {
		w.line("missing from %d of them: %s", l.Exchanges, l.What)
	}
	if len(e.Unwritten) > 0 {
		w.line("not there: the exchanges of %s, which cannot be written yet", strings.Join(e.Unwritten, ", "))
	}
	return w.String()
}

// Error writes an error of the service.
func Error(e *service.Error) string {
	line := e.Message
	if len(e.Exchanges) > 0 {
		line += "\nrecorded as " + strings.Join(e.Exchanges, " ")
	}
	return line + "\n"
}
