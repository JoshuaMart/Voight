package text

import (
	"fmt"
	"strings"

	"github.com/JoshuaMart/voight/internal/service"
)

// links writes where a page leads. All that names something of the target is between the
// marks of its data, one thing a line.
func (w *writer) links(l *service.Links, from int, more string) {
	one := func(s string) string { return strings.ReplaceAll(Escape([]byte(s)), "\n", `\n`) }
	list := func(names []string) string { return one(strings.Join(names, ", ")) }
	here := func(address string) string {
		if rest, own := strings.CutPrefix(address, l.Origin); own && strings.HasPrefix(rest, "/") {
			return one(rest)
		}
		return one(address)
	}
	seen := func(s *service.Seen) string {
		switch {
		case s.Hidden:
			return "SECRET IN ITS PATH"
		case s.Exchange != "" && len(s.New) > 0:
			return s.Exchange + " NEVER WITH " + list(s.New)
		case s.Exchange != "":
			return s.Exchange
		case len(s.Methods) > 0:
			return "NEVER, only by " + list(s.Methods)
		}
		return "NEVER"
	}
	fields := func(b *strings.Builder, all []service.FormField, more int) {
		for _, f := range all {
			fmt.Fprintf(b, "  %s  %s", one(f.Name), one(f.Kind))
			if f.Unchecked {
				b.WriteString(", not checked")
			}
			if f.Comment {
				b.WriteString(", in a comment")
			}
			if f.Value != "" {
				fmt.Fprintf(b, " = %s", one(f.Value))
			}
			b.WriteByte('\n')
		}
		if more > 0 {
			fmt.Fprintf(b, "  and %d more fields\n", more)
		}
	}

	if l.Problem != "" {
		w.line("the links may not be all there: %s", l.Problem)
	}
	if len(l.Forms) > 0 {
		var b strings.Builder
		alike := 0
		for i := range l.Forms {
			f := &l.Forms[i]
			fmt.Fprintf(&b, "%s  %s %s", seen(&f.Seen), one(f.Method), here(f.Address))
			if f.Encoding != "" {
				b.WriteString("  " + one(f.Encoding))
			}
			if f.OutOfScope {
				b.WriteString("  OUT OF SCOPE")
			}
			if f.Comment {
				b.WriteString("  in a comment")
			}
			if f.Alike > 0 {
				fmt.Fprintf(&b, "  and %d more with the same fields", f.Alike)
				alike += f.Alike
			}
			b.WriteByte('\n')
			fields(&b, f.Fields, f.MoreFields)
		}
		w.line("%s, NEVER for one that nobody sent:", plural(len(l.Forms)+alike+l.MoreForms, "form"))
		w.data([]byte(b.String()))
	}
	if l.MoreForms > 0 {
		w.line("cut: %d forms left, show more with: %s --length 30000", l.MoreForms, more)
	}
	if len(l.Loose) > 0 {
		var b strings.Builder
		fields(&b, l.Loose, l.MoreLoose)
		w.line("fields outside a form:")
		w.data([]byte(b.String()))
	}
	links := func(all []service.Link) {
		if len(all) == 0 {
			return
		}
		var b strings.Builder
		for i := range all {
			a := &all[i]
			fmt.Fprintf(&b, "%s  ", seen(&a.Seen))
			if a.Method != "" {
				b.WriteString(one(a.Method) + " ")
			}
			b.WriteString(here(a.Address))
			if a.Alike > 0 {
				fmt.Fprintf(&b, "  and %d more like %s", a.Alike, one(a.Path))
			}
			if a.Comment {
				b.WriteString("  in a comment")
			}
			b.WriteByte('\n')
		}
		w.data([]byte(b.String()))
	}
	if l.Count > 0 || l.CodeCount == 0 {
		w.line("%s, NEVER for the %d that nobody requested:", plural(l.Count, "link"), l.Never)
		links(l.Shown)
	}
	if l.CodeCount > 0 {
		w.line("%s in scripts, only likely, NEVER for the %d that nobody requested, ... for what the script adds:", plural(l.CodeCount, "text"), l.CodeNever)
		links(l.Code)
	}
	if l.Next > 0 {
		w.line("cut: %d left, read on with: %s --from %d", l.Count+l.CodeCount-l.Next, more, l.Next)
	}
	if from > 0 {
		return
	}
	if l.Stopped != "" {
		w.line("nothing leaves for this host now: %s", inline(l.Stopped))
	}
	if len(l.Outside) > 0 {
		var hosts []string
		for _, h := range l.Outside {
			hosts = append(hosts, fmt.Sprintf("%s (%d)", one(h.Host), h.Count))
		}
		if l.MoreOutside > 0 {
			hosts = append(hosts, fmt.Sprintf("%d more hosts", l.MoreOutside))
		}
		w.line("links out of scope, not listed:")
		w.data([]byte(strings.Join(hosts, ", ")))
	}
	if l.Assets > 0 {
		w.line("not listed: %d images, styles or fonts", l.Assets)
	}
	if l.Unread > 0 {
		w.line("not listed: %d malformed addresses", l.Unread)
	}
	if l.Left > 0 {
		w.line("not looked at: %d more addresses, the page has too many", l.Left)
	}
	if l.CodeLeft {
		w.line("not looked at: the end of a script, which has too many texts")
	}
}
