package text

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/JoshuaMart/voight/internal/service"
)

// oneLine writes a text of the target on one line.
func oneLine(s string) string { return strings.ReplaceAll(Escape([]byte(s)), "\n", `\n`) }

// innerNote is for an address that only the server reaches.
const innerNote = "  inner address, its path looked for on the host of the page"

// seenAs says what the history has of an address.
func seenAs(s *service.Seen) string {
	list := func(names []string) string { return oneLine(strings.Join(names, ", ")) }
	switch {
	case s.Hidden:
		return "SECRET IN ITS PATH"
	case s.Gone:
		return s.Exchange + " NOT THERE"
	case s.Exchange != "" && len(s.New) > 0:
		return s.Exchange + " NEVER WITH " + list(s.New)
	case s.Exchange != "":
		return s.Exchange
	case len(s.Methods) > 0:
		return "NEVER, only by " + list(s.Methods)
	}
	return "NEVER"
}

// links writes where a page leads. All that names something of the target is between the
// marks of its data, one thing a line.
func (w *writer) links(l *service.Links, from int, more string) {
	one, seen := oneLine, seenAs
	here := func(address string) string {
		if rest, own := strings.CutPrefix(address, l.Origin); own && strings.HasPrefix(rest, "/") {
			return one(rest)
		}
		return one(address)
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
			if a.Inner {
				b.WriteString(innerNote)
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
		w.line("%s in its scripts or its data, only likely, NEVER for the %d that nobody requested, ... for what a script adds:", plural(l.CodeCount, "text"), l.CodeNever)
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
	w.mistaken(l.Mistaken, l.MoreMistaken)
	if l.Unread > 0 {
		w.line("not listed: %d malformed addresses", l.Unread)
	}
	if l.Left > 0 {
		w.line("not looked at: %d more addresses, the page has too many", l.Left)
	}
	if l.CodeLeft {
		w.line("not looked at: the end of a script or of its data, which has too many texts")
	}
}

// mistaken writes the links that lack their scheme.
func (w *writer) mistaken(all []string, more int) {
	if len(all) == 0 {
		return
	}
	list := oneLine(strings.Join(all, ", "))
	if more > 0 {
		list += fmt.Sprintf(", and %d more", more)
	}
	w.line("links without http:// or mailto:, likely mistakes of the site, which lead to its own host:")
	w.data([]byte(list + "\n"))
}

// named writes what the pages of the history name and that nobody requested.
func (w *writer) named(n *service.Named) {
	total := 0
	for _, lines := range n.Count {
		total += lines
	}
	w.line("read again: %s and %s, nothing sent", plural(n.Pages, "page"), plural(n.Scripts, "script"))
	if n.Unread > 0 {
		w.line("not read, for lack of time: %d more. Give a host to read fewer", n.Unread)
	}
	if n.Left {
		w.line("there were too many addresses to look at all of them")
	}
	switch {
	case n.Pages+n.Scripts == 0:
		w.line("no page of these hosts is in the history: request one first")
	case total == 0:
		w.line("all that they name was requested")
	case len(n.Shown) == 0:
		w.line("%d lines match, none from %d", total, n.From)
	}
	titles := map[string]string{
		service.NamedForm:    "forms that nobody sent",
		service.NamedProgram: "addresses with a query, or of a program, that nobody requested",
		service.NamedGone:    "named, and not there: a program may have been",
		service.NamedText:    "texts of scripts and data, only likely, ... for what a script adds",
		service.NamedFiles:   "other addresses that nobody requested, by folder",
	}
	for _, kind := range service.NamedKinds {
		var b strings.Builder
		for i := range n.Shown {
			a := &n.Shown[i]
			if a.Kind != kind {
				continue
			}
			if kind == service.NamedFiles && a.Files > 1 {
				fmt.Fprintf(&b, "%d %s in %s, such as %s", a.Files, cmp.Or(oneLine(a.Extension), "without extension"), oneLine(a.Folder), oneLine(a.Address))
			} else {
				if kind != service.NamedFiles {
					b.WriteString(seenAs(&a.Seen) + "  ")
				}
				if a.Method != "" {
					b.WriteString(oneLine(a.Method) + " ")
				}
				b.WriteString(oneLine(a.Address))
			}
			if a.Alike > 0 {
				fmt.Fprintf(&b, "  and %d more like %s", a.Alike, oneLine(a.Path))
			}
			if a.Completed {
				b.WriteString("  put together by a script")
			}
			if len(a.Fields) > 0 {
				b.WriteString("  with " + oneLine(strings.Join(a.Fields, ", ")))
			}
			if a.Comment {
				b.WriteString("  in a comment")
			}
			if a.Inner {
				b.WriteString(innerNote)
			}
			b.WriteString("  named by " + a.By + "\n")
		}
		if b.Len() > 0 {
			lines := fmt.Sprint(n.Count[kind])
			if kind == service.NamedFiles {
				lines = fmt.Sprintf("%d in %s", n.Files, plural(n.Count[kind], "line"))
			}
			w.line("%s (%s):", titles[kind], lines)
			w.data([]byte(b.String()))
		}
	}
	if n.Next > 0 {
		w.line("cut: %d of %d lines left, read on with the same filters and --from %d", total-n.Next, total, n.Next)
	}
	if n.From > 0 {
		return
	}
	if len(n.Elsewhere) > 0 {
		var hosts []string
		for _, h := range n.Elsewhere {
			hosts = append(hosts, fmt.Sprintf("%s (%d)", h.Host, h.Count))
		}
		if n.MoreElsewhere > 0 {
			hosts = append(hosts, fmt.Sprintf("%d more", n.MoreElsewhere))
		}
		w.line("other hosts in scope that they name, not listed:")
		w.data([]byte(oneLine(strings.Join(hosts, ", ")) + "\n"))
	}
	if len(n.Others) > 0 {
		var b strings.Builder
		for i := range n.Others {
			a := &n.Others[i]
			b.WriteString(seenAs(&a.Seen) + "  ")
			if a.Method != "" {
				b.WriteString(oneLine(a.Method) + " ")
			}
			b.WriteString(oneLine(a.Address))
			if a.Alike > 0 {
				fmt.Fprintf(&b, "  and %d more like %s", a.Alike, oneLine(a.Path))
			}
			b.WriteString("  named by " + a.By + "\n")
		}
		w.line("programs of these other hosts, which this one may have too:")
		w.data([]byte(b.String()))
		if n.MoreOthers > 0 {
			w.line("%d more of them: the links of the exchange that names one list them", n.MoreOthers)
		}
	}
	w.mistaken(n.Mistaken, n.MoreMistaken)
	var left []string
	if n.Assets > 0 {
		left = append(left, count(n.Assets, "image, style or font", "images, styles or fonts"))
	}
	if n.Outside > 0 {
		left = append(left, plural(n.Outside, "host")+" out of scope")
	}
	if len(left) > 0 {
		w.line("not listed: %s", strings.Join(left, ", "))
	}
}
