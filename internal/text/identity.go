package text

import (
	"strings"

	"github.com/JoshuaMart/voight/internal/service"
)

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
