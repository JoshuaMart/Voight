package text

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/internal/service"
)

// hooks writes those of a request, and how to read what they receive.
func (w *writer) hooks(all []service.Hook, more int, of string) {
	received := 0
	for i := range all {
		h := &all[i]
		received += h.Interactions
		w.line("hook %s  %s%s%s", h.ID, h.Address, placed(h.Place), hookState(h))
	}
	if more > 0 {
		w.line("cut: %d more hooks, find those with a callback with: oob %s", more, of)
	}
	switch {
	case len(all) == 0:
	case received > 0:
		w.line("read their callbacks with: oob %s", of)
	default:
		w.line("wait for their callbacks with: oob %s --wait", of)
	}
}

func placed(place string) string {
	if place == "" {
		return ""
	}
	return "  in " + inline(place)
}

// hookState says what is worth knowing of a hook beside its address.
func hookState(h *service.Hook) string {
	var parts []string
	if h.Interactions > 0 {
		parts = append(parts, fmt.Sprintf("%d callbacks", h.Interactions))
	}
	switch h.State {
	case "alive":
	case "expired":
		parts = append(parts, "expired since "+h.Expires.Format(time.RFC3339))
	case "unknown":
		parts = append(parts, "NO LONGER ON HOOKD before its end: it receives nothing")
	case "elsewhere":
		parts = append(parts, "on another Hookd server than the one set, and is not read")
	case "copied":
		parts = append(parts, "belongs to the project that this one is a copy of, and is not read here")
	}
	if h.Lost > 0 {
		parts = append(parts, fmt.Sprintf("%d CALLBACKS LOST: Hookd erased them before they were read", h.Lost))
	}
	if h.NotKept > 0 {
		parts = append(parts, fmt.Sprintf("%d callbacks not kept, for lack of room", h.NotKept))
	}
	if h.Unread {
		last := "it was never read"
		if !h.ReadAt.IsZero() {
			last = "it was last read at " + h.ReadAt.Format(time.RFC3339)
		}
		parts = append(parts, last+": what came later is not known")
	}
	if len(parts) == 0 {
		return ""
	}
	return "  " + strings.Join(parts, "  ")
}

// OOB writes hooks with what they received, the last ones first.
func OOB(o *service.OOB) string {
	w := newWriter()
	if o.Off != "" {
		w.line("%s", inlineNote(o.Off))
	}
	if o.Failing != "" {
		w.line("HOOKD IS NOT READ since %s: %s. What the hooks received meanwhile is not known", o.Since.Format(time.RFC3339), inlineNote(o.Failing))
	}
	if o.Elsewhere > 0 {
		w.line("%d hooks are on a Hookd server that is not the one set now: nobody reads them", o.Elsewhere)
	}
	for i := range o.Interactions {
		n := &o.Interactions[i]
		from := n.Hook
		if n.Exchange != "" {
			from = n.Exchange + ", hook " + n.Hook
		}
		line := fmt.Sprintf("%s  %s from %s  %s  to %s%s", n.ID, strings.ToUpper(inline(n.Type)), inline(n.Source), n.At.Format(time.RFC3339), from, placed(n.Place))
		if n.Content == nil {
			w.line("%s  %s", line, "read it with: oob "+n.ID)
			continue
		}
		w.excerpt(line, n.Content, "oob "+n.ID)
	}
	if o.InteractionsLeft > 0 {
		w.line("cut: %d older callbacks, read on with: %s --before %s", o.InteractionsLeft, strings.TrimSpace("oob "+o.Asked), o.Interactions[len(o.Interactions)-1].ID)
	}
	if len(o.Interactions) == 0 && len(o.Hooks) > 0 && (o.Asked != "" || o.Waited) {
		none := "no callback so far"
		if o.Waited {
			none = "no callback in " + millis(o.WaitedMS)
		}
		has := func(state string) bool {
			return slices.ContainsFunc(o.Hooks, func(h service.Hook) bool { return h.State == state })
		}
		switch {
		case o.Off != "" || o.Failing != "":
		case has("alive"):
			none += ": Hookd answers, and has none"
		case has("unknown"):
			none += ": Hookd answers, and does not have these hooks any more"
		default:
			none += ": none of these hooks is read any more"
		}
		w.line("%s", none)
	}
	for i := range o.Hooks {
		h := &o.Hooks[i]
		of := h.Exchange
		if of == "" {
			of = h.Sequence
		}
		if of != "" {
			of = "  " + of
		}
		until := ""
		if h.State == "alive" {
			until = "  until " + h.Expires.Format(time.RFC3339)
		}
		w.line("hook %s  %s%s%s%s%s", h.ID, h.Address, of, placed(h.Place), until, hookState(h))
	}
	if o.HooksLeft > 0 {
		w.line("cut: %d older hooks, read on with: %s --before %s", o.HooksLeft, strings.TrimSpace("oob "+o.Asked), o.Hooks[len(o.Hooks)-1].ID)
	}
	if len(o.Hooks) == 0 && len(o.Interactions) == 0 {
		w.line("no hook yet: write {{oob.http}} in a request where a URL goes, or {{oob}} for the host name alone")
	}
	return w.String()
}

// identity writes an account of the target.
func (w *writer) identity(i *service.Identity) {
	parts := []string{"identity " + i.Name, "for " + strings.Join(i.Hosts, ", ")}
	for _, held := range []struct {
		what  string
		names []string
	}{{"cookies", i.Cookies}, {"headers", i.Headers}, {"tokens", i.Tokens}} {
		if len(held.names) > 0 {
			parts = append(parts, held.what+": "+inline(strings.Join(held.names, ", ")))
		}
	}
	if len(i.From) > 0 {
		parts = append(parts, "from "+strings.Join(i.From, ", "))
	}
	w.line("%s", strings.Join(parts, "  "))
	for _, warning := range i.Warnings {
		w.line("  %s", inline(warning))
	}
}

// applied writes what a replay as another account changed.
func (w *writer) applied(a *service.Applied) {
	if a == nil {
		return
	}
	names := func(all []string) string {
		if len(all) == 0 {
			return "nothing"
		}
		return inline(strings.Join(all, ", "))
	}
	w.line("as %s: removed %s; added %s", a.Name, names(a.Removed), names(a.Added))
	if len(a.Cookies) > 0 {
		w.line("  cookies kept: %s", names(a.Cookies))
	}
	if a.Same {
		w.line("  the original was sent with these same values")
	}
	if len(a.Suspects) > 0 {
		w.line("  KEPT, and may authenticate the original account: %s. Declare it in an identity, or remove it with an edit", names(a.Suspects))
	}
	if len(a.CSRF) > 0 {
		w.line("  looks like a token against forged requests, bound to a session: %s. A refusal may come from it, and not from an access control", names(a.CSRF))
	}
	if a.Unread != "" {
		w.line("  the tokens were not looked for in the body: %s", inline(a.Unread))
	}
	if a.Doubt != "" {
		w.line("  THE SESSION OF %s MAY BE OVER: %s. Voight does not renew it", a.Name, inline(a.Doubt))
	}
	if len(a.Renewed) > 0 {
		w.line("  the response gives new values to %s: the identity keeps the old ones, take them with configure", names(a.Renewed))
	}
}

// accounts writes the answers to several accounts: a line for each, then what is
// particular.
func (w *writer) accounts(all []service.Account) {
	for i := range all {
		a := &all[i]
		if a.Error != nil {
			w.line("%s  %s", a.Name, strings.TrimSuffix(Error(a.Error), "\n"))
			continue
		}
		if len(a.Replay.Exchanges) == 0 {
			w.line("%s  %s has no exchange", a.Name, a.Replay.ID)
			continue
		}
		same := ""
		if c := a.Replay.Comparison; c != nil {
			same = "  its body differs from the original"
			if c.SameBody {
				same = "  SAME BODY as the original"
			}
		}
		w.line("%s  %s%s", a.Name, Exchange(&a.Replay.Exchanges[0].Exchange), same)
	}
	for i := range all {
		if a := &all[i]; a.Replay != nil {
			w.line("")
			w.WriteString(Replay(a.Replay))
		}
	}
}
