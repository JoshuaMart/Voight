package text

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/JoshuaMart/voight/internal/service"
)

// Sitemap writes the routes, or the one asked for.
func Sitemap(m *service.Sitemap) string {
	w := newWriter()
	if m.Route != nil {
		w.route(m.Route, m.As)
	} else if m.Named != nil {
		w.named(m.Named)
	} else {
		w.routes(m)
	}
	if m.NotSent > 0 {
		w.line("not counted: %s that did not leave", plural(m.NotSent, "request"))
	}
	if len(m.Unwritten) > 0 {
		w.line("not here: the exchanges of %s, which cannot be written yet", strings.Join(m.Unwritten, ", "))
	}
	w.recording(&m.Recording)
	return w.String()
}

func (w *writer) routes(m *service.Sitemap) {
	c := &m.Coverage
	as := ""
	if m.As != "" {
		as = " as " + m.As
	}
	w.line("%d routes, %d not replayed%s; %d parameters, %d not tried%s; %d routes that an identity never called",
		c.Routes, c.NotReplayed, as, c.Parameters, c.NotTried, as, c.NotCalled)
	if c.Elsewhere > 0 {
		w.line("%d of them only redirect to another host: a login, or a site that moved", c.Elsewhere)
	}
	for i := range m.Routes {
		w.line("%s", routeLine(&m.Routes[i]))
	}
	switch left := m.Count - m.From - len(m.Routes); {
	case m.Count == 0:
		w.line("no route matches")
	case len(m.Routes) == 0:
		w.line("%d routes match, none from %d", m.Count, m.From)
	case left > 0:
		w.line("cut: %d of %d routes left, read on with the same filters and --from %d", left, m.Count, m.Next)
	}
	if c.Probed > 0 && (len(m.Routes) == 0 || !m.Routes[0].Probed) {
		w.line("set apart: %d requested only by hand or by a replay, all answered 404, 405, or a page that says so. List them with: sitemap --probed", c.Probed)
	}
	if c.Static > 0 {
		w.line("set apart: %d styles, scripts, images or fonts. A filter on the path or the type lists them", c.Static)
	}
}

func routeName(r *service.Route) string {
	return inline(r.Method) + " " + url(r.Scheme, r.Host, r.Port, r.Path)
}

func calls(all []service.Called) string {
	var parts []string
	for _, c := range all {
		parts = append(parts, c.As+" "+statuses(c.Statuses))
	}
	return strings.Join(parts, "; ")
}

func parameter(p *service.Parameter) string {
	name := p.Part
	if p.Name != "" {
		name += " " + inline(p.Name)
	}
	return name
}

func routeLine(r *service.Route) string {
	parts := []string{r.Example, routeName(r), calls(r.Called)}
	if r.Probed {
		return strings.Join(parts, "  ")
	}
	if r.Leads != "" {
		parts = append(parts, "always redirects to "+inline(r.Leads))
	}
	if r.Empty {
		parts = append(parts, "EMPTY, maybe not there")
	}
	if len(r.NotCalled) > 0 {
		parts = append(parts, "never as "+strings.Join(r.NotCalled, ", "))
	}
	if r.Replays == 0 {
		parts = append(parts, "NOT REPLAYED")
	} else {
		parts = append(parts, plural(r.Replays, "replay"))
	}
	var left, tried []string
	for i := range r.Parameters {
		if p := &r.Parameters[i]; p.Tried == 0 {
			left = append(left, parameter(p))
		} else {
			tried = append(tried, parameter(p))
		}
	}
	list := func(what string, names []string, count int) {
		if count == 0 {
			return
		}
		if len(names) == 0 {
			parts = append(parts, fmt.Sprintf("%d %s", count, what))
			return
		}
		if more := count - len(names); more > 0 {
			names = append(names, fmt.Sprintf("%d more", more))
		}
		parts = append(parts, what+": "+strings.Join(names, ", "))
	}
	list("not tried", left, r.NotTried)
	list("tried", tried, r.ParameterCount-r.NotTried)
	return strings.Join(parts, "  ")
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// route writes all that is known of one.
func (w *writer) route(r *service.Route, as string) {
	corrected := ""
	if r.Corrected {
		corrected = "  path corrected by hand"
	}
	w.line("%s  %s%s", routeName(r), plural(r.Exchanges, "exchange"), corrected)
	if r.Probed {
		w.line("set apart: requested only by hand or by a replay, all answered 404, 405, or a page that says so. Nothing is left to test there")
	}
	for _, m := range r.Methods {
		apart := ""
		if m.Probed {
			apart = "  only tries, nothing there"
		}
		w.line("other method: %s  %s%s", inline(m.Method), m.Example, apart)
	}
	for _, c := range r.Called {
		w.line("called as %s: %s", c.As, statuses(c.Statuses))
	}
	if r.Leads != "" {
		w.line("every answer redirects to %s: a login, or a site that moved", inline(r.Leads))
	}
	if r.Empty {
		w.line("a success without a body, for tries only: some servers answer so for any path. Send a made-up name beside it to know")
	}
	if len(r.NotCalled) > 0 {
		w.line("never called as: %s", strings.Join(r.NotCalled, ", "))
	}
	if len(r.Formats) > 0 {
		w.line("bodies sent: %s", inline(strings.Join(r.Formats, ", ")))
	}
	if len(r.Types) > 0 {
		w.line("answers: %s", inline(strings.Join(r.Types, ", ")))
	}
	by := ""
	if as != "" {
		by = " as " + as
	}
	if r.ParameterCount == 0 {
		w.line("no parameter")
	}
	for i := range r.Parameters {
		p := &r.Parameters[i]
		line := parameter(p) + ": NOT TRIED" + by
		if r.Probed {
			line = parameter(p)
		}
		if p.Tried > 0 {
			line = fmt.Sprintf("%s: tried by %s%s", parameter(p), tries(p, as), by)
		}
		if len(p.As) > 0 {
			var each []string
			for _, name := range slices.Sorted(maps.Keys(p.As)) {
				each = append(each, fmt.Sprintf("%s %d", name, p.As[name]))
			}
			line += "  (" + strings.Join(each, ", ") + ")"
		}
		if p.Added {
			line += "  only replays have it"
		}
		w.line("%s", line)
	}
	if left := r.ParameterCount - len(r.Parameters); left > 0 {
		w.line("cut: %d more parameters, and those not tried come first. Read them with: sitemap %s --limit %d", left, r.Example, r.ParameterCount)
	}
	if r.Replays == 0 && !r.Probed {
		w.line("NOT REPLAYED%s", by)
	}
	for _, one := range r.Replayed {
		w.line("replayed by %s: %s%s", one.Actor, plural(one.Count, "time"), changed(&one))
	}
	for _, one := range r.Written {
		w.line("%s wrote %s to it, which are no replay", one.Actor, plural(one.Count, "request"))
	}
	if r.Exchange != nil {
		w.line("example: %s", Exchange(r.Exchange))
	}
	w.line("its exchanges: search --route %s", r.Example)
}

// tries says how many requests tried a parameter, and how. As one identity, only their
// number is known.
func tries(p *service.Parameter, as string) string {
	switch replays := p.Tried - p.Sent; {
	case p.Sent == 0:
		return plural(p.Tried, "replay")
	case as != "":
		return plural(p.Tried, "request")
	case replays == 0:
		return plural(p.Sent, "send")
	default:
		return plural(replays, "replay") + " and " + plural(p.Sent, "send")
	}
}

// maxChanged bounds the names of a line.
const maxChanged = 30

func changed(r *service.Replayed) string {
	var parts []string
	for i, c := range r.Changed {
		if i == maxChanged {
			parts = append(parts, fmt.Sprintf("%d more", len(r.Changed)-i))
			break
		}
		name := parameter(&service.Parameter{Part: c.Part, Name: c.Name})
		if c.Count > 1 {
			name += fmt.Sprintf(" (%d)", c.Count)
		}
		parts = append(parts, name)
	}
	line := ""
	if len(parts) > 0 {
		line = ", changed " + strings.Join(parts, ", ")
	}
	if r.Same > 0 {
		line += fmt.Sprintf(", %d with no other value", r.Same)
	}
	return line
}
