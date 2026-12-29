package text

import (
	"slices"
	"strings"

	"github.com/JoshuaMart/voight/internal/compare"
	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/service"
)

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
	if len(a.Headers) > 0 {
		w.line("some headers: %s", inline(strings.Join(a.Headers, " | ")))
	}
	if a.Body != nil {
		if a.Like != nil {
			w.line("this page starts like %s, up to byte %d: read its start with read %s --body", a.Like.ID, a.Like.Until, a.ID)
		}
		w.excerpt("body", a.Body, "read "+a.ID+" --body")
	}
	if a.Empty {
		w.line("empty body")
	}
	if a.Twin != nil {
		any := ""
		if a.Twin.Any {
			any = ": any path may get it"
		}
		w.line("same page as %s, which asked for %s%s", a.Twin.ID, inline(a.Twin.Path), any)
	}
	for _, r := range a.Reflections {
		if r.Chance != "" {
			w.line("%s is at offset %d of the body, maybe by chance: it is %s", inline(r.Value), r.Offset, r.Chance)
			continue
		}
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
	var headers []string
	for i := range s.Exchanges {
		a := s.Exchanges[i]
		if slices.Equal(a.Headers, headers) {
			a.Headers = nil // the same target says the same
		} else {
			headers = a.Headers
		}
		w.answer(&a)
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
	w.stopped(s)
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

// stopped says that nothing more goes to the host, before what the send found.
func (w *writer) stopped(s *service.Sequence) {
	if s.Stopped != "" {
		w.line("now stopped: %s", s.Stopped)
	} else if s.Warning != "" {
		w.line("%s", s.Warning)
	}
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
	if r.Tries != nil {
		w.tries(r.Tries)
		return w.String()
	}
	if len(r.Accounts) > 0 {
		w.accounts(r.Accounts)
		return w.String()
	}
	w.applied(r.As)
	w.comparison(r.Comparison, false)
	w.lost(r.Lost)
	rest := Send(withoutRepeat(r))
	return rest + w.String()
}

// withoutRepeat takes the body of a replay out of what is shown when the differences have
// it whole.
func withoutRepeat(r *service.Replay) *service.Sequence {
	if r.Comparison == nil || len(r.Exchanges) != 1 || r.Exchanges[0].Body == nil || r.Comparison.How != compare.ByLine || len(r.Comparison.Body) != 1 {
		return r.Sequence
	}
	body, after := r.Exchanges[0].Body, r.Comparison.Body[0].After
	content, err := body.Content.Data()
	if err != nil || after == nil || body.Size != len(content) || strings.TrimSuffix(string(content), "\n") != strings.TrimSuffix(*after, "\n") {
		return r.Sequence
	}
	s := *r.Sequence
	s.Exchanges = slices.Clone(s.Exchanges)
	s.Exchanges[0].Body = nil
	return &s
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
