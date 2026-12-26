// Package sitemap finds the routes of a target in the exchanges of its history, and
// counts what was tried on each. It reads no bytes and no database: see [Call].
package sitemap

import (
	"cmp"
	"maps"
	"slices"
	"strings"
)

// Threshold is from how many values, seen at one place of a path with the same method,
// status and type, they are taken for the values of a parameter. The page of the sitemap
// in docs/agents says where it comes from.
const Threshold = 40

// An Origin is where a request goes.
type Origin struct {
	Scheme string `json:"scheme"`
	Host   string `json:"host"`
	Port   int    `json:"port"`
}

// The parts of a [Param] beside those of an edit.
const (
	PartPath   = "path"
	PartHeader = "header"
	PartCookie = "cookie"
)

// A Param is a named value of a request. In the path, it has no name: At is its segment.
type Param struct {
	Part string
	Name string
	At   int
}

// Fields are the parameters of a request, the path aside, in their order. Requests with
// the same ones share them.
type Fields struct {
	Params []Param
	// Seen is an exchange that has them.
	Seen int64
}

// A Call is an exchange whose request left.
type Call struct {
	ID     int64
	Origin Origin
	Method string
	// Target is as it was sent, with its query.
	Target string
	Status int // 0 without an answer
	// Type is that of the response, and Format that of the body of the request.
	Type, Format string
	Actor        string
	// As are the accounts whose secrets were in the request, [Anonymous] or
	// [Undeclared]. There is one at least.
	As     []string
	Fields *Fields
	// Original is what the call is a replay of, and nil for any other one. Changed are
	// then the parameters, headers and cookies that it sent with another value. Those of
	// the path are not there: they depend on the routes.
	Original *Original
	Changed  []Param
	// Written is true for a request that somebody made up: neither a replay, nor one of
	// the browser.
	Written bool
}

// An Original is the first exchange of a chain of replays.
type Original struct {
	ID     int64
	Origin Origin
	Target string
}

const (
	// Anonymous is a request without anything that authenticates.
	Anonymous = "anonymous"
	// Undeclared is one with something that seems to authenticate, and that no identity
	// declares.
	Undeclared = "undeclared"
)

// An Index has the calls of a project. It is for one goroutine at a time, and its views
// for all.
type Index struct {
	calls  []Call // by ID
	shared map[string]*Fields
	view   *View // of the calls there are, nil after a change
	lent   bool  // a view reads the array of the calls
}

// Put adds a call, or replaces the one of the same exchange.
func (x *Index) Put(c Call) {
	if n := len(x.calls); n == 0 || x.calls[n-1].ID < c.ID {
		x.calls, x.view = append(x.calls, c), nil // past the end of what a view reads
		return
	}
	at, known := find(x.calls, c.ID)
	if known && x.calls[at].same(&c) {
		return
	}
	if x.view = nil; x.lent {
		x.calls, x.lent = slices.Clone(x.calls), false
	}
	if known {
		x.calls[at] = c
	} else {
		x.calls = slices.Insert(x.calls, at, c)
	}
}

func find(calls []Call, id int64) (at int, known bool) {
	return slices.BinarySearchFunc(calls, id, func(c Call, id int64) int { return cmp.Compare(c.ID, id) })
}

// same reports whether nothing changed. A response in progress is read again each time.
func (c *Call) same(other *Call) bool {
	return c.Origin == other.Origin && c.Method == other.Method && c.Target == other.Target && c.Status == other.Status &&
		c.Type == other.Type && c.Format == other.Format && c.Actor == other.Actor && slices.Equal(c.As, other.As) &&
		c.Fields == other.Fields && slices.Equal(c.Changed, other.Changed) && c.Written == other.Written &&
		(c.Original == nil) == (other.Original == nil) && (c.Original == nil || *c.Original == *other.Original)
}

// Share returns the fields of an exchange, those of an earlier one when they are the same.
func (x *Index) Share(id int64, params []Param) *Fields {
	var b strings.Builder
	for _, p := range params {
		b.WriteString(p.Part)
		b.WriteByte(0)
		b.WriteString(p.Name)
		b.WriteByte(0)
	}
	if known := x.shared[b.String()]; known != nil {
		return known
	}
	if x.shared == nil {
		x.shared = map[string]*Fields{}
	}
	f := &Fields{Params: params, Seen: id}
	x.shared[b.String()] = f
	return f
}

// From returns the exchanges of an account, in order, and never nil.
func (x *Index) From(account string) []int64 {
	all := []int64{}
	for i := range x.calls {
		if slices.Contains(x.calls[i].As, account) {
			all = append(all, x.calls[i].ID)
		}
	}
	return all
}

// Forget makes the next view a new one, for fixes that changed.
func (x *Index) Forget() { x.view = nil }

// View returns the routes as they are now.
func (x *Index) View(fixes []Fix) *View {
	if x.view == nil {
		x.view, x.lent = newView(x.calls, fixes, Threshold), true
	}
	return x.view
}

// A View is the routes at a moment. It does not change.
type View struct {
	// Routes are in the order of their origin, then of their path.
	Routes []*Route
	calls  []Call
	of     []int32 // the route of each call
}

// Of returns the route of an exchange, or nil when it has none.
func (v *View) Of(id int64) *Route {
	at, known := find(v.calls, id)
	if !known {
		return nil
	}
	return v.Routes[v.of[at]]
}

// Methods returns the routes of the same path with other methods.
func (v *View) Methods(r *Route) (all []*Route) {
	for _, other := range v.Routes {
		if other != r && other.Origin == r.Origin && other.path == r.path {
			all = append(all, other)
		}
	}
	return all
}

// Calls gives those of a route, in their order.
func (v *View) Calls(r *Route) func(yield func(*Call) bool) {
	return func(yield func(*Call) bool) {
		for _, at := range r.calls {
			if !yield(&v.calls[at]) {
				return
			}
		}
	}
}

// A Route is the calls of one method on the paths of one template.
type Route struct {
	Origin   Origin
	Method   string
	Template Template
	// Fix is the correction that made it, or 0.
	Fix int
	// Example is an exchange to start from: the last one that is no replay and that
	// succeeded, else the best there is.
	Example int64
	// Statuses counts the calls by account and by status.
	Statuses map[string]map[int]int
	Params   []*Tried
	// Replays are by actor, and ReplaysAs by account.
	Replays   map[string]*Replays
	ReplaysAs map[string]int
	Replayed  int
	// Written counts by actor the requests that somebody made up.
	Written        map[string]int
	Types, Formats []string

	path   string // the key of the template
	calls  []int32
	rank   int // of the example
	params map[Param]*Tried
	fields map[*Fields]bool // those seen, true when something else than a replay had them
	// real is true when something says that the route is there, and absent when an answer
	// said that it is not.
	real, absent bool
}

// Probed reports whether only tries made the route up, a replay or a request that somebody
// wrote, and every answer was that the path or the method is not there.
func (r *Route) Probed() bool { return r.absent && !r.real }

// Exchanges is how many calls the route has.
func (r *Route) Exchanges() int { return len(r.calls) }

// Tried is a parameter of a route, with how many replays sent another value than the
// original's.
type Tried struct {
	Param
	Count int
	As    map[string]int
	// Added is true for one that only replays have.
	Added bool
	// Seen is an exchange that has it.
	Seen int64
}

// Replays are those of an actor.
type Replays struct {
	Count int
	// Changed counts them by what they changed, and Same those that changed nothing.
	Changed map[Param]*Changed
	Same    int
}

// Changed counts the replays that changed a value. Seen is the last one.
type Changed struct {
	Count int
	Seen  int64
}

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
}

func newView(calls []Call, fixes []Fix, threshold int) *View {
	b := &builder{places: map[placeKey]*place{}, fixes: slices.Clone(fixes), threshold: threshold}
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
				params: map[Param]*Tried{}, fields: map[*Fields]bool{},
			})
		}
		v.of[i] = at
		v.Routes[at].add(int32(i), c, p.path, original)
	}
	v.sort()
	return v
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
	if one := (answer{c.Status, c.Type}); c.Status != 0 && c.Status != 304 && !slices.Contains(a.seen, one) {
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
	if p.own || c.Original == nil || c.Status < 200 || c.Status > 299 || c.Origin != c.Original.Origin {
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

// add counts a call.
func (r *Route) add(at int32, c *Call, path []string, original *compared) {
	r.calls = append(r.calls, at)
	replay := c.Original != nil
	if absent := c.Status == 404 || c.Status == 405; absent && (replay || c.Written) {
		r.absent = true
	} else if absent || c.Status != 0 || !replay && !c.Written {
		r.real = true
	}
	success := c.Status >= 200 && c.Status < 300
	rank := 1
	switch {
	case !replay && success:
		rank = 4
	case !replay:
		rank = 3
	case success:
		rank = 2
	}
	if rank >= r.rank {
		r.Example, r.rank = c.ID, rank
	}
	for _, as := range c.As {
		if r.Statuses[as] == nil {
			r.Statuses[as] = map[int]int{}
		}
		r.Statuses[as][c.Status]++
	}
	add := func(list *[]string, value string) {
		if value != "" && !slices.Contains(*list, value) {
			*list = append(*list, value)
		}
	}
	add(&r.Types, c.Type)
	add(&r.Formats, c.Format)
	// Most of the calls have the fields of another one.
	if known, seen := r.fields[c.Fields]; !seen || !known && !replay {
		r.fields[c.Fields] = !replay
		for i, s := range r.Template {
			if s.Kind != Literal {
				r.param(Param{Part: PartPath, At: i}, c.ID, replay)
			}
		}
		if c.Fields != nil {
			for _, p := range c.Fields.Params {
				r.param(p, c.ID, replay)
			}
		}
	}
	if c.Written {
		r.Written[c.Actor]++
	}
	if !replay {
		return
	}
	r.Replayed++
	for _, as := range c.As {
		r.ReplaysAs[as]++
	}
	by := r.Replays[c.Actor]
	if by == nil {
		by = &Replays{Changed: map[Param]*Changed{}}
		r.Replays[c.Actor] = by
	}
	by.Count++
	changed := slices.Concat(r.changed(path, original), c.Changed)
	if len(changed) == 0 {
		by.Same++
	}
	for _, p := range changed {
		if by.Changed[p] == nil {
			by.Changed[p] = &Changed{}
		}
		by.Changed[p].Count++
		by.Changed[p].Seen = c.ID
		if p.Part == PartHeader || p.Part == PartCookie {
			continue // no parameter: a request has too many of them
		}
		t := r.param(p, c.ID, true)
		t.Count++
		for _, as := range c.As {
			t.As[as]++
		}
	}
}

// changed returns the places of the path with another value than the original's. One is
// compared only when what comes before it is the same: the number of an order says
// nothing of the one of an invoice.
func (r *Route) changed(path []string, original *compared) (all []Param) {
	for i, s := range r.Template {
		if i >= len(original.template) {
			break
		}
		if s.Kind != Literal {
			if i >= len(path) || path[i] != original.path[i] {
				all = append(all, Param{Part: PartPath, At: i})
			}
			continue
		}
		if original.template[i] != s {
			break
		}
	}
	return all
}

func (r *Route) param(p Param, id int64, replay bool) *Tried {
	t := r.params[p]
	if t == nil {
		t = &Tried{Param: p, As: map[string]int{}, Added: true, Seen: id}
		r.params[p] = t
		r.Params = append(r.Params, t)
	}
	t.Added = t.Added && replay
	return t
}

// sort puts the routes and their parameters in the order that a reader expects.
func (v *View) sort() {
	order := make([]int32, len(v.Routes))
	for i := range order {
		order[i] = int32(i)
	}
	parts := map[string]int{PartPath: 1, "query": 2, "form": 3, "json": 4, "body": 5}
	names := make([]string, len(v.Routes))
	for i, r := range v.Routes {
		names[i] = r.Template.String()
		slices.Sort(r.Types)
		slices.Sort(r.Formats)
		slices.SortStableFunc(r.Params, func(a, b *Tried) int { return cmp.Or(parts[a.Part]-parts[b.Part], a.At-b.At) })
	}
	slices.SortFunc(order, func(a, b int32) int {
		x, y := v.Routes[a], v.Routes[b]
		return cmp.Or(strings.Compare(x.Origin.Host, y.Origin.Host), strings.Compare(x.Origin.Scheme, y.Origin.Scheme), x.Origin.Port-y.Origin.Port,
			strings.Compare(names[a], names[b]), strings.Compare(x.path, y.path), strings.Compare(x.Method, y.Method))
	})
	routes, to := make([]*Route, len(order)), make([]int32, len(order))
	for i, from := range order {
		routes[i], to[from] = v.Routes[from], int32(i)
	}
	v.Routes = routes
	for i := range v.of {
		v.of[i] = to[v.of[i]]
	}
}

// Untried returns the parameters without a replay that changed them, as an account
// unless it is empty.
func (r *Route) Untried(as string) (all []*Tried) {
	for _, p := range r.Params {
		if as == "" && p.Count == 0 || as != "" && p.As[as] == 0 {
			all = append(all, p)
		}
	}
	return all
}

// Uncalled keeps the accounts that never called the route.
func (r *Route) Uncalled(accounts []string) (all []string) {
	for _, name := range accounts {
		if len(r.Statuses[name]) == 0 {
			all = append(all, name)
		}
	}
	return all
}

// Actors returns those that replayed the route, in order.
func (r *Route) Actors() []string { return slices.Sorted(maps.Keys(r.Replays)) }
