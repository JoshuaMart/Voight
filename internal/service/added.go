package service

import (
	"net/url"
	"strings"

	"github.com/JoshuaMart/voight/internal/scope"
	"github.com/JoshuaMart/voight/internal/sitemap"
)

// Many programs do something else for each value of a parameter, and their scripts write
// PAGE + "&c=list". The route says nothing then: it was requested, for another page. So
// these addresses are compared by their values too.

// maxCompared bounds the requests of a route that an address is compared with.
const maxCompared = 2000

// A call is a request of a route, with the values of its query.
type call struct {
	*sitemap.Call
	query map[string]bool // name=value
}

// A pair is a parameter of an address whose value is written there.
type pair struct{ name, value string }

func (p pair) String() string { return p.name + "=" + p.value }

// pairs reads a query: the values that are known, and the names of the others. When after
// is true, the script goes on after the last value.
func (r *linkReader) pairs(query string, after bool) (known []pair, names []string) {
	parts := strings.Split(query, "&")
	for i, part := range parts {
		name, value, _ := strings.Cut(part, "=")
		if name = unescape(name); name == "" || strings.Contains(name, valueWord) || len(known)+len(names) == maxNames {
			continue
		}
		if value == "" || strings.Contains(value, valueWord) || strings.Contains(part, labelStart) || after && i == len(parts)-1 {
			names = append(names, name)
		} else {
			known = append(known, pair{name, unescape(value)})
		}
	}
	return known, names
}

// requests are the last ones of a route.
func (r *linkReader) requests(route *sitemap.Route) []call {
	all, known := r.calls[route]
	if known {
		return all
	}
	for c := range r.view.Calls(route) {
		if len(all) == 2*maxCompared {
			all = append(all[:0], all[maxCompared:]...)
		}
		all = append(all, call{Call: c})
	}
	all = all[max(0, len(all)-maxCompared):]
	for i := range all {
		all[i].query = map[string]bool{}
		_, query, _ := strings.Cut(all[i].Target, "?")
		for part := range strings.SplitSeq(query, "&") {
			name, value, _ := strings.Cut(part, "=")
			all[i].query[unescape(name)+"="+unescape(value)] = true
		}
	}
	r.calls[route] = all
	return all
}

// has reports whether a request had a value, in its query or in its form.
func (c *call) has(p pair) bool {
	if c.query[p.String()] {
		return true
	}
	if c.Fields == nil {
		return false
	}
	for i, param := range c.Fields.Params {
		if param.Part == "form" && i < len(c.Values) && c.Values[i] != 0 && unescape(param.Name) == p.name {
			return c.Values[i] == numbers([]sitemap.Param{param}, map[sitemap.Param][]value{param: {{text: p.value}}})[0]
		}
	}
	return false
}

// closest is the request that has the most of some values, and those that it lacks.
func (r *linkReader) closest(routes []*sitemap.Route, wanted []pair) (id int64, lacks []pair) {
	lacks = wanted
	for _, route := range routes {
		for _, c := range r.requests(route) {
			var not []pair
			for _, p := range wanted {
				if !c.has(p) {
					not = append(not, p)
				}
			}
			if id == 0 || len(not) < len(lacks) {
				id, lacks = c.ID, not
			}
			if len(lacks) == 0 {
				return id, nil
			}
		}
	}
	return id, lacks
}

// additions finds the addresses that scripts put together. The variable is that of the
// same page, or of a page that has the script. When it is not known, only what a call
// starts with is kept: the rest is most often the parameters of one form, one by one.
func (r *linkReader) additions(v *Links, all []addition) {
	for _, a := range all {
		base := r.bases[a.name]
		completed := base != "" && (strings.Contains(base, "?") != strings.HasPrefix(a.text, "?"))
		if !completed && !a.called {
			continue
		}
		_, query, _ := strings.Cut(strings.Replace(a.text, "&", "?", 1), "?")
		if completed {
			_, query, _ = strings.Cut(base+a.text, "?")
		}
		query, _, _ = strings.Cut(inserted.ReplaceAllString(query, valueWord), "#")
		wanted, names := r.pairs(query, a.after)
		if len(wanted) == 0 {
			continue
		}
		if len(r.seenTexts) >= maxAddresses {
			v.CodeLeft = true
			return
		}
		own, shown := originOf(r.page), "..."+strings.ReplaceAll(a.text, aValue, "...")
		var routes []*sitemap.Route
		state, template, path, origin := Seen{}, "...", "", own
		if completed {
			u, err := r.page.Parse(inserted.ReplaceAllString(base, valueWord))
			if err != nil || u.Scheme != "http" && u.Scheme != "https" {
				v.Unread++
				continue
			}
			if r.passed(scope.Host(u.Hostname())) {
				continue
			}
			origin, path, shown = originOf(u), u.Path, strings.ReplaceAll(base+a.text, aValue, "...")
			state, template = r.seen(origin, pathOf(u), "", names, false)
			routes = r.find(origin, pathOf(u), false)
		} else {
			for _, route := range r.view.Routes {
				if route.Origin == own {
					routes = append(routes, route)
				}
			}
		}
		if a.after && !strings.HasSuffix(shown, "...") {
			shown += "..."
		}
		if r.seenTexts[" "+shown] {
			continue
		}
		r.seenTexts[" "+shown] = true
		id, lacks := r.closest(routes, wanted)
		switch {
		case state.Hidden:
		case !completed && len(lacks) == 0:
			state.Exchange = exchangeID(id)
		case completed && id != 0:
			state.Exchange, state.Methods, state.Gone = exchangeID(id), nil, false
			for _, p := range lacks {
				state.New = append(state.New, p.String())
			}
		}
		for _, p := range wanted {
			template += "&" + p.String()
		}
		g := r.grouped(r.texts, &r.inCode, groupKey{"", origin, template},
			Link{Address: r.written(shown, maxAddress), Path: r.written(template, maxAddress), Seen: state}, origin.Host == own.Host)
		if g.path == "" {
			g.path = path
		}
		g.completed = g.completed || completed
	}
}

// give tells the scripts of a page the variables that it has.
func (r *linkReader) give(to map[string]map[string]string, doc *document) {
	held := map[string]string{}
	for name, address := range r.bases {
		if address != "" {
			held[name] = address
		}
	}
	if len(held) == 0 {
		return
	}
	for _, l := range doc.links {
		u, err := r.base.Parse(clean(l.address))
		if err != nil || !strings.HasSuffix(strings.ToLower(u.Path), ".js") || len(to) > maxAddresses {
			continue
		}
		at := scriptKey(u)
		if to[at] == nil {
			to[at] = map[string]string{}
		}
		for name, address := range held {
			if former, known := to[at][name]; known && former != address {
				to[at][name] = ""
			} else {
				to[at][name] = address
			}
		}
	}
}

func scriptKey(u *url.URL) string { return u.Scheme + "://" + u.Host + u.Path + "?" + u.RawQuery }
