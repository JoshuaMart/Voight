package sitemap

import (
	"cmp"
	"slices"
	"strings"
)

// A place is a path of an origin.
type place struct {
	origin   Origin
	path     []string
	template Template
	fix      int
	// own is true when the path is known for itself: see [builder.route].
	own bool
	// answers are those of each method, from what is no replay when there is some.
	answers map[string]*answers
}

type answers struct {
	replay bool
	seen   []answer
}

type answer struct {
	status int
	kind   string
}

type placeKey struct {
	origin Origin
	path   string
}

type builder struct {
	places    map[placeKey]*place
	fixes     []Fix
	threshold int
	gone      map[pageKey]bool
}

func newView(calls []Call, fixes []Fix, threshold int, gone map[pageKey]bool) *View {
	b := &builder{places: map[placeKey]*place{}, fixes: slices.Clone(fixes), threshold: threshold, gone: gone}
	// The most precise fix first, then the last one made.
	slices.SortStableFunc(b.fixes, func(a, b Fix) int { return cmp.Or(b.literals()-a.literals(), b.ID-a.ID) })
	of := make([]*place, len(calls))
	for i := range calls {
		of[i] = b.see(&calls[i])
	}
	b.findValues()
	for i := range calls {
		b.discover(&calls[i], of[i])
	}

	v := &View{calls: calls, of: make([]int32, len(calls))}
	type routeKey struct {
		origin       Origin
		method, path string
	}
	routes := map[routeKey]int32{}
	keys := map[*Segment]string{} // by template: those of a form are one
	for i := range calls {
		c := &calls[i]
		p := of[i]
		template, fix := b.route(c, p)
		var original *compared
		if c.Original != nil {
			original = b.original(c)
		}
		path := keys[&template[0]]
		if path == "" {
			path = template.key()
			keys[&template[0]] = path
		}
		key := routeKey{c.Origin, c.Method, path}
		at, known := routes[key]
		if !known {
			at = int32(len(v.Routes))
			routes[key] = at
			v.Routes = append(v.Routes, &Route{
				Origin: c.Origin, Method: c.Method, Template: template, Fix: fix, path: path,
				Statuses: map[string]map[int]int{}, Replays: map[string]*Replays{}, ReplaysAs: map[string]int{}, Written: map[string]int{},
				params: map[Param]*Tried{}, fields: map[*Fields]bool{}, first: map[Param]uint64{},
			})
		}
		v.of[i] = at
		v.Routes[at].add(int32(i), c, b.status(c), p.path, original)
	}
	v.sort()
	return v
}

// status is that of a call, and 404 for a success whose page says that nothing is there.
func (b *builder) status(c *Call) int {
	if c.Page != 0 && b.gone[pageKey{c.Origin, c.Page}] {
		return 404
	}
	return c.Status
}

// see returns the place of a call, with what its answer says of it.
func (b *builder) see(c *Call) *place {
	start, end := Path(c.Target)
	key := placeKey{c.Origin, c.Target[start:end]}
	p := b.places[key]
	if p == nil {
		p = &place{origin: c.Origin, path: segments(c.Target), answers: map[string]*answers{}}
		p.template, p.fix = b.read(c.Origin, p.path)
		b.places[key] = p
	}
	p.own = p.own || c.Original == nil
	a := p.answers[c.Method]
	if replay := c.Original != nil; a == nil || a.replay && !replay {
		a = &answers{replay: replay}
		p.answers[c.Method] = a
	} else if replay && !a.replay {
		return p
	}
	// A 304 has no type, and says that the answer was another one.
	if one := (answer{b.status(c), c.Type}); c.Status != 0 && c.Status != 304 && !slices.Contains(a.seen, one) {
		a.seen = append(a.seen, one)
	}
	return p
}

// read types the segments of a path, as a fix says or by their shapes.
func (b *builder) read(origin Origin, path []string) (Template, int) {
	for i := range b.fixes {
		if t := b.fixes[i].apply(origin, path); t != nil {
			return t, b.fixes[i].ID
		}
	}
	t := make(Template, len(path))
	for i, s := range path {
		t[i] = read(s)
	}
	return t, 0
}

// A form is the paths of an origin that have one template so far. There are far fewer of
// them than of paths.
type form struct {
	origin   Origin
	template Template
	answers  map[formAnswers]bool // those that one of its paths has

	// before is what comes before the segment that is looked at, and after what follows each
	// one. Two forms with the same number have the same there: a path may have as many
	// segments as a head can hold, and their text would be written again for each.
	before int
	after  []int
}

type formAnswers struct{ method, seen string }

// A chain numbers sequences of segments, each by its last one and the number of the rest.
type chain map[link]int

type link struct {
	rest    int
	origin  Origin // of the first one only
	segment Segment
}

func (c chain) add(l link) int {
	n, known := c[l]
	if !known {
		n = len(c) + 1
		c[l] = n
	}
	return n
}

// forms groups the places that no fix has.
func (b *builder) forms() (all []*form) {
	known := map[placeKey]*form{}
	for _, p := range b.places {
		if p.fix != 0 {
			continue
		}
		key := placeKey{p.origin, p.template.key()}
		f := known[key]
		if f == nil {
			f = &form{origin: p.origin, template: p.template, answers: map[formAnswers]bool{}}
			known[key] = f
			all = append(all, f)
		}
		p.template = f.template // what is found for one is for all
		for method, a := range p.answers {
			if len(a.seen) > 0 {
				f.answers[formAnswers{method, a.String()}] = true
			}
		}
	}
	return all
}

// findValues finds the segments that are values although their shape does not say so:
// many stand at one place, with the same method, the same answers, and the same rest of
// the path.
//
// A segment with an identifier after it is the name of a collection, never a value. So
// is, at the end of a path, one that has something after it elsewhere. Else the thirty
// collections of an API would make one route.
func (b *builder) findValues() {
	forms := b.forms()
	prefixes, suffixes := chain{}, chain{}
	for _, f := range forms {
		f.before = prefixes.add(link{origin: f.origin})
		f.after = make([]int, len(f.template))
		rest := 0
		for i, s := range slices.Backward(f.template) {
			f.after[i] = rest
			rest = suffixes.add(link{rest: rest, segment: s})
		}
	}
	for at := 0; ; at++ {
		forms = slices.DeleteFunc(forms, func(f *form) bool { return at >= len(f.template) })
		if len(forms) == 0 {
			return
		}
		type name struct {
			before int
			text   string
		}
		const followed, identified = 1, 2
		names := map[name]int{}
		for _, f := range forms {
			if at+1 < len(f.template) && f.template[at].Kind == Literal && f.template[at+1] != (Segment{}) {
				n := name{f.before, f.template[at].Text}
				names[n] = max(names[n], followed)
				if f.template[at+1].Kind != Literal {
					names[n] = identified
				}
			}
		}
		type group struct {
			before int
			formAnswers
			after int
		}
		groups := map[group]map[string]bool{}
		for _, f := range forms {
			if f.template[at].Kind != Literal || f.template[at].Text == "" {
				continue
			}
			text := f.template[at].Text
			last := at == len(f.template)-1 || at == len(f.template)-2 && f.template[at+1] == (Segment{})
			if n := names[name{f.before, text}]; n == identified || last && n == followed {
				continue
			}
			for a := range f.answers {
				g := group{f.before, a, f.after[at]}
				if groups[g] == nil {
					groups[g] = map[string]bool{}
				}
				groups[g][text] = true
			}
		}
		values := map[name]bool{}
		for g, texts := range groups {
			if len(texts) >= b.threshold {
				for text := range texts {
					values[name{g.before, text}] = true
				}
			}
		}
		for _, f := range forms {
			if f.template[at].Kind == Literal && values[name{f.before, f.template[at].Text}] {
				f.template[at] = Segment{Kind: Slug}
			}
			f.before = prefixes.add(link{rest: f.before, segment: f.template[at]})
		}
	}
}

func (a *answers) String() string {
	slices.SortFunc(a.seen, func(x, y answer) int { return cmp.Or(x.status-y.status, strings.Compare(x.kind, y.kind)) })
	var b strings.Builder
	for _, one := range a.seen {
		b.WriteString(string(rune(one.status)))
		b.WriteString(one.kind)
		b.WriteByte(0)
	}
	return b.String()
}

// compared is the original of a replay, with its path.
type compared struct {
	path     []string
	template Template
	fix      int
}

// original returns what a replay is compared with. It may be no call itself, when the
// scope refused it.
func (b *builder) original(c *Call) *compared {
	start, end := Path(c.Original.Target)
	if p := b.places[placeKey{c.Original.Origin, c.Original.Target[start:end]}]; p != nil {
		return &compared{p.path, p.template, p.fix}
	}
	path := segments(c.Original.Target)
	t, fix := b.read(c.Original.Origin, path)
	return &compared{path, t, fix}
}

// discover finds the routes that a replay found: words in place of identifiers, answered
// with a success, such as /users/me after /users/12.
func (b *builder) discover(c *Call, p *place) {
	if p.own || c.Original == nil || b.status(c) < 200 || b.status(c) > 299 || c.Origin != c.Original.Origin {
		return
	}
	o := b.original(c)
	if !stands(p.path, o) || len(p.path) != len(o.path) {
		return
	}
	for i, text := range p.path {
		if text != o.path[i] && (o.template[i].Kind == Slug || !word.MatchString(text)) {
			return
		}
	}
	p.own = true
}

// route returns the template of a call, and its fix. What a replay put in place of an
// identifier is a value of it, whatever its shape: /users/1' tests /users/{id}, and is
// not another route, unless the path is known for itself.
func (b *builder) route(c *Call, p *place) (Template, int) {
	if c.Original == nil || p.own || p.fix != 0 || c.Origin != c.Original.Origin {
		return p.template, p.fix
	}
	if o := b.original(c); stands(p.path, o) {
		return o.template, o.fix
	}
	return p.template, p.fix
}

// stands reports whether a path only differs from the original by the values of its
// parameters. The one of a traversal, such as /files/../../etc/passwd, has more segments.
func stands(path []string, o *compared) bool {
	climbs := -1 // the last segment that is one of a traversal
	for i, text := range path {
		if text == "." || text == ".." {
			climbs = i
		}
	}
	for i, text := range path {
		if i >= len(o.path) {
			return false
		}
		if text == o.path[i] {
			continue
		}
		if o.template[i].Kind == Literal {
			return false
		}
		if climbs >= i {
			return true
		}
	}
	return len(path) == len(o.path)
}
