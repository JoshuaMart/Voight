package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/scope"
	"github.com/JoshuaMart/voight/internal/sitemap"
	"github.com/JoshuaMart/voight/internal/store"
)

// A SitemapRequest asks for the routes of the history, or for one of them. A route has the
// name of any of its exchanges.
type SitemapRequest struct {
	// ID is an exchange: the answer is its route, with all that is known of it.
	ID string `json:"id,omitzero"`
	// Host, Path, Method and Type are as in a [SearchRequest]. The path is the one of the
	// route: "users/{id}" finds it.
	Host   string `json:"host,omitzero"`
	Path   string `json:"path,omitzero"`
	Method string `json:"method,omitzero"`
	Type   string `json:"type,omitzero"`
	// NotTried keeps the routes with something left: "route" for those that no replay
	// tested, "parameter" for those with a parameter that no replay changed, and
	// "identity" for those that an identity never called.
	NotTried string `json:"not_tried,omitzero"`
	// Probed lists the routes set apart instead: see [Route.Probed].
	Probed bool `json:"probed,omitzero"`
	// As counts what was tried as this identity only, or as "anonymous".
	As string `json:"as,omitzero"`
	// From is the first route to show, to read on, and Limit how many. For one route, Limit
	// is how many parameters. Without it, an answer stays short.
	From  int `json:"from,omitzero"`
	Limit int `json:"limit,omitzero"` // 30 routes by default

	// Merge makes one route of those of some exchanges. Split takes the path of an
	// exchange out of its route, and with All it gives a route to each path of it. Undo
	// forgets the correction of the route of an exchange. The answer is the new route.
	Merge []string `json:"merge,omitempty"`
	Split string   `json:"split,omitzero"`
	All   bool     `json:"all,omitzero"`
	Undo  string   `json:"undo,omitzero"`
}

// The values of [SitemapRequest.NotTried].
const (
	leftRoute     = "route"
	leftParameter = "parameter"
	leftIdentity  = "identity"
)

// A Sitemap is what the history knows of the targets, and what was tried. It only has
// what went through Voight. "Tried" says that a value was sent, and nothing more.
type Sitemap struct {
	// Route is the one asked for. The rest is then empty.
	Route *Route `json:"route,omitzero"`
	// Routes are in the order of their path. Count is how many match, and Next what to
	// give as from to read on, 0 at the end.
	Routes []Route `json:"routes"`
	Count  int     `json:"count"`
	From   int     `json:"from,omitzero"`
	Next   int     `json:"next,omitzero"`
	// Coverage is that of all the routes that the other filters keep, whatever NotTried
	// and Probed.
	Coverage Coverage `json:"coverage"`
	// As is the identity that the coverage is about, or empty for all together.
	As string `json:"as,omitzero" mask:"-"`
	// NotSent is how many requests did not leave, for sure or not: they count nowhere.
	NotSent int `json:"not_sent,omitzero"`
	// Unwritten and Recording are as in a [SearchResult]: what may be missing here.
	Unwritten []string  `json:"unwritten,omitempty" mask:"-"`
	Recording Recording `json:"recording,omitzero"`
}

// A Coverage counts what is left.
type Coverage struct {
	Routes int `json:"routes"`
	// Probed are the routes set apart, which no other number counts.
	Probed int `json:"probed,omitzero"`
	// NotReplayed are the routes without a replay, and NotCalled those that an identity
	// of their host, or nobody signed in, never called.
	NotReplayed int `json:"not_replayed"`
	NotCalled   int `json:"not_called"`
	Parameters  int `json:"parameters"`
	NotTried    int `json:"not_tried"`
}

// A Route is one method on the paths that look alike.
type Route struct {
	// Example is an exchange of the route, to read or to replay.
	Example string `json:"example" mask:"-"`
	Scheme  string `json:"scheme" mask:"-"`
	Host    string `json:"host" mask:"-"`
	Port    int    `json:"port"`
	Method  string `json:"method"`
	Path    string `json:"path"` // /users/{id}
	// Corrected is true when its path was given by hand.
	Corrected bool `json:"corrected,omitzero"`
	// Probed is true when only tries made it up, and every answer was a 404 or a 405.
	// Nothing is left to test there, and it has no NotCalled.
	Probed    bool `json:"probed,omitzero"`
	Exchanges int  `json:"exchanges"`
	// Called counts the exchanges by identity and status, and NotCalled has the
	// identities of the host that made none. "undeclared" is somebody that no identity
	// declares.
	Called    []Called `json:"called" mask:"-"`
	NotCalled []string `json:"not_called,omitempty" mask:"-"`
	// Replays is how many replays it has, as the identity asked for if there is one.
	Replays int `json:"replays"`
	// Parameters has those not tried first in a list, where only some are shown.
	// ParameterCount and NotTried count them all.
	Parameters     []Parameter `json:"parameters"`
	ParameterCount int         `json:"parameter_count"`
	NotTried       int         `json:"not_tried"`

	// The rest is only there for one route. Formats are the types of the bodies sent, and
	// Types those of the responses.
	Formats []string `json:"formats,omitempty"`
	Types   []string `json:"types,omitempty"`
	// Methods are the other ones seen on this path.
	Methods []MethodSeen `json:"methods,omitempty"`
	// Replayed says who replayed it, and Written who sent requests that are no replay:
	// these are not counted as tries, since they have no original to differ from.
	Replayed []Replayed `json:"replayed,omitempty"`
	Written  []Written  `json:"written,omitempty"`
	// Exchange is the example.
	Exchange *Exchange `json:"exchange,omitzero"`
}

// Called is what an identity got from a route.
type Called struct {
	As       string      `json:"as"`
	Statuses map[int]int `json:"statuses"` // 0 stands for no response
}

// A Parameter is a value that the requests of a route have.
type Parameter struct {
	// Part is "path", "query", "form", "json", or "body" for one that is not made of
	// fields.
	Part string `json:"part" mask:"-"`
	Name string `json:"name,omitzero"`
	// Tried is how many replays sent a value that the original does not have there, and
	// As counts them by identity.
	Tried int            `json:"tried"`
	As    map[string]int `json:"as,omitempty" mask:"-"`
	// Added is true when only replays have it.
	Added bool `json:"added,omitzero"`
}

// MethodSeen is another method of a path.
type MethodSeen struct {
	Method  string `json:"method"`
	Example string `json:"example" mask:"-"`
	Probed  bool   `json:"probed,omitzero"` // as for a [Route]
}

// Replayed is what somebody replayed.
type Replayed struct {
	Actor string `json:"actor" mask:"-"`
	Count int    `json:"count"`
	// Changed counts the replays by what they changed: parameters, headers and cookies.
	Changed []Changed `json:"changed,omitempty"`
	// Same counts those that changed no value, such as one as another identity.
	Same int `json:"same,omitzero"`
}

// Changed is a place that replays changed.
type Changed struct {
	Part  string `json:"part" mask:"-"`
	Name  string `json:"name,omitzero"`
	Count int    `json:"count"`
}

// Written counts requests that somebody made up.
type Written struct {
	Actor string `json:"actor" mask:"-"`
	Count int    `json:"count"`
}

const (
	// maxRoutes bounds the routes of an answer.
	maxRoutes = 1000
	// routeParameters is how many parameters the line of a route has, and
	// detailParameters how many a whole route has by default.
	routeParameters  = 8
	detailParameters = 60
	// routesBudget bounds about the text of a list whose limit nobody gave, in bytes, and
	// detailBudget the names of the parameters of a route.
	routesBudget = 6000
	detailBudget = 3000
	// hiddenName stands for a name that is a part of a secret.
	hiddenName = "(hidden)"
)

// Asks implements [Asker].
func (r SitemapRequest) Asks() (about, what string) {
	var w words
	w.value("host", r.Host)
	w.value("path", r.Path)
	w.value("method", r.Method)
	w.value("type", r.Type)
	w.value("not tried", r.NotTried)
	w.flag("probed", r.Probed)
	w.value("as", r.As)
	w.number("from", int64(r.From))
	w.number("limit", int64(r.Limit))
	w.list("merge", r.Merge)
	if r.Split != "" {
		w.add("split %s", brief(r.Split))
	}
	w.flag("all", r.All)
	if r.Undo != "" {
		w.add("undo %s", brief(r.Undo))
	}
	return r.ID, w.String()
}

// correction reads what the call changes, if anything. shown is the exchange whose route
// is then the answer.
func (r *SitemapRequest) correction() (c *correction, shown int64, err error) {
	given := 0
	for _, one := range []bool{len(r.Merge) > 0, r.Split != "", r.Undo != ""} {
		if one {
			given++
		}
	}
	switch {
	case given == 0 && r.All:
		return nil, 0, invalid(`"all" goes with "split"`)
	case given == 0:
		return nil, 0, nil
	case given > 1:
		return nil, 0, invalid(`give one of "merge", "split" and "undo"`)
	case r.ID != "" || r.Host+r.Path+r.Method+r.Type+r.NotTried != "" || r.Probed:
		return nil, 0, invalid("a correction goes alone: it says itself which routes it changes")
	case r.All && r.Split == "":
		return nil, 0, invalid(`"all" goes with "split"`)
	}
	c = &correction{all: r.All}
	for _, id := range r.Merge {
		number, err := parseExchangeID(id)
		if err != nil {
			return nil, 0, err
		}
		c.merge, shown = append(c.merge, number), number
	}
	for id, into := range map[string]*int64{r.Split: &c.split, r.Undo: &c.undo} {
		if id == "" {
			continue
		}
		if *into, err = parseExchangeID(id); err != nil {
			return nil, 0, err
		}
		shown = *into
	}
	return c, shown, nil
}

// Sitemap returns the routes of the history with what was tried on them.
func (s *Service) Sitemap(ctx context.Context, actor string, r SitemapRequest) (answer *Sitemap, err error) {
	change, shown, err := r.correction()
	if err != nil {
		return nil, err
	}
	if r.ID != "" {
		if r.Host+r.Path+r.Method+r.Type+r.NotTried != "" || r.Probed || r.From != 0 {
			return nil, invalid("the filters are for a list, and %s is the route of one exchange", r.ID)
		}
		if shown, err = parseExchangeID(r.ID); err != nil {
			return nil, err
		}
	}
	host := ""
	if r.Host != "" {
		hosts, err := scope.New([]string{r.Host}, nil)
		if err != nil {
			return nil, invalid("%s", err)
		}
		host = hosts.Allowed[0]
	}
	switch {
	case !slices.Contains([]string{"", leftRoute, leftParameter, leftIdentity}, r.NotTried):
		return nil, invalid(`"not_tried" is "route", "parameter" or "identity"`)
	case r.Probed && r.NotTried != "":
		return nil, invalid(`nothing is left to try on the routes of "probed": give it without "not_tried"`)
	case r.From < 0:
		return nil, invalid("the first route to show is 0 or after")
	case r.Limit < 0 || r.Limit > maxRoutes:
		return nil, invalid("the limit is between 1 and %d", maxRoutes)
	}
	ctx, v, release, err := s.useFor(ctx, actor)
	if err != nil {
		return nil, err
	}
	defer release()
	defer show(v, &answer, &err)
	if change != nil {
		if err := v.fix(ctx, actor, *change); err != nil {
			return nil, err
		}
	}
	unwritten := v.store.Unwritten()
	view, unsent, err := v.routes(ctx)
	if err != nil {
		return nil, err
	}
	m := &mapped{reader: v, view: view, as: r.As, names: map[int64]map[sitemap.Param]bool{}}
	if m.identities, err = v.store.Identities(ctx); err != nil {
		return nil, wrap(err, "")
	}
	if r.As != "" {
		if err := knownAccount(r.As, m.identities); err != nil {
			return nil, err
		}
	}
	answer = &Sitemap{Routes: []Route{}, As: r.As, NotSent: unsent, From: r.From}
	for _, id := range unwritten {
		answer.Unwritten = append(answer.Unwritten, sequenceID(id))
	}
	if answer.Recording, err = v.recording(ctx, time.Time{}, time.Now()); err != nil {
		return nil, v.failure(ctx, err)
	}
	if shown != 0 {
		route := view.Of(shown)
		if route == nil {
			return nil, v.noRoute(ctx, shown)
		}
		if answer.Route, err = m.detail(ctx, route, r.Limit); err != nil {
			return nil, v.failure(ctx, err)
		}
		return answer, nil
	}
	return answer, v.failure(ctx, m.list(ctx, answer, r, host))
}

// knownAccount refuses a name that no request can be from.
func knownAccount(name string, identities []store.Identity) error {
	if name == Anonymous || name == sitemap.Undeclared || slices.ContainsFunc(identities, func(i store.Identity) bool { return i.Name == name }) {
		return nil
	}
	return invalid("no identity is named %q", name)
}

// noRoute says why an exchange has none.
func (v *reader) noRoute(ctx context.Context, id int64) error {
	e, err := v.store.Exchange(ctx, id)
	switch {
	case err != nil:
		return wrap(err, exchangeID(id))
	case e.Unsent != "":
		return invalid("%s has no route: it did not leave", exchangeID(id))
	case e.Method == "":
		return invalid("%s has no route: it has no request", exchangeID(id))
	}
	return invalid("%s has no route: nothing says that its request left whole", exchangeID(id))
}

// mapped writes the routes of a view for a reader.
type mapped struct {
	*reader
	view       *sitemap.View
	identities []store.Identity
	as         string
	// names are the parameters that the reader may see in an exchange.
	names map[int64]map[sitemap.Param]bool
}

func (m *mapped) list(ctx context.Context, answer *Sitemap, r SitemapRequest, host string) error {
	has := func(value, part string) bool {
		return strings.Contains(strings.ToLower(m.secrets.String(value)), strings.ToLower(part))
	}
	accounts := map[string][]string{} // by host
	budget := routesBudget
	limit := cmp.Or(r.Limit, defaultLimit)
	full := false
	for _, route := range m.view.Routes {
		if err := ctx.Err(); err != nil {
			return err
		}
		if host != "" && !scope.Match(host, route.Origin.Host) || r.Method != "" && !strings.EqualFold(m.secrets.String(route.Method), r.Method) {
			continue
		}
		if r.Type != "" && !slices.ContainsFunc(route.Types, func(t string) bool { return has(t, r.Type) }) {
			continue
		}
		path := ""
		if r.Path != "" { // compared with what the reader sees
			if path = strings.Join(m.path(route), "/"); !strings.Contains(strings.ToLower(path), strings.ToLower(r.Path)) {
				continue
			}
		}
		if accounts[route.Origin.Host] == nil {
			accounts[route.Origin.Host] = m.accounts(route.Origin.Host)
		}
		all := accounts[route.Origin.Host]
		replays, untried, uncalled := m.replays(route), route.Untried(m.as), route.Uncalled(all)
		if m.as != "" {
			uncalled = route.Uncalled([]string{m.as})
			if m.as != sitemap.Undeclared && !slices.Contains(all, m.as) {
				uncalled = nil // its secrets do not go to this host
			}
		}
		if c := &answer.Coverage; route.Probed() {
			c.Probed++
		} else {
			c.Routes++
			c.Parameters += len(route.Params)
			c.NotTried += len(untried)
			if replays == 0 {
				c.NotReplayed++
			}
			if len(uncalled) > 0 {
				c.NotCalled++
			}
		}
		if route.Probed() != r.Probed {
			continue
		}
		if r.NotTried == leftRoute && replays > 0 || r.NotTried == leftParameter && len(untried) == 0 || r.NotTried == leftIdentity && len(uncalled) == 0 {
			continue
		}
		if answer.Count++; answer.Count <= r.From || full {
			continue
		}
		if len(answer.Routes) == limit || r.Limit == 0 && budget < 0 {
			full, answer.Next = true, r.From+len(answer.Routes)
			continue
		}
		line, err := m.route(ctx, route, all, routeParameters)
		if err != nil {
			return err
		}
		budget -= line.size()
		answer.Routes = append(answer.Routes, *line)
	}
	return nil
}

// size is about how long the line of a route is in the text.
func (r *Route) size() int {
	n := 80 + len(r.Host) + min(len(r.Path), 200)
	for _, c := range r.Called {
		n += len(c.As) + 12*len(c.Statuses)
	}
	for _, name := range r.NotCalled {
		n += len(name) + 2
	}
	for _, p := range r.Parameters {
		n += len(p.Part) + min(len(p.Name), 200) + 3
	}
	return n
}

func (m *mapped) replays(r *sitemap.Route) int {
	if m.as != "" {
		return r.ReplaysAs[m.as]
	}
	return r.Replayed
}

// accounts are the identities whose secrets may go to a host, and nobody.
func (m *mapped) accounts(host string) []string {
	all := []string{}
	for i := range m.identities {
		if belongs(&m.identities[i], host) == nil {
			all = append(all, m.identities[i].Name)
		}
	}
	return append(all, Anonymous)
}

// path returns the segments of a route. For an agent, one that a secret covers, even in
// part, is its label: a secret may have a slash, and half of one would not be recognized.
func (m *mapped) path(r *sitemap.Route) []string {
	shown := make([]string, len(r.Template))
	for i, s := range r.Template {
		shown[i] = s.String()
	}
	if m.secrets.Empty() {
		return shown
	}
	for c := range m.view.Calls(r) {
		text := m.secrets.Mask([]byte(c.Target), false)
		if !text.Changed() {
			continue
		}
		at, end := sitemap.Path(c.Target)
		for i, segment := range strings.Split(c.Target[at:end], "/") {
			if to := at + len(segment); i < len(shown) && r.Template[i].Kind == sitemap.Literal && text.Hides(at, to) {
				shown[i] = string(text.Part(at, to))
			}
			at += len(segment) + 1
		}
	}
	return shown
}

// name returns the name of a parameter. A name can be a piece of a secret, that a
// character such as & cut: an agent sees those that the masked request still has.
func (m *mapped) name(ctx context.Context, p sitemap.Param, seen int64) (string, error) {
	if m.secrets == nil || p.Name == "" {
		return p.Name, nil
	}
	known, read := m.names[seen]
	if !read {
		stored, err := m.store.Request(ctx, seen)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
		known = map[sitemap.Param]bool{}
		if err == nil {
			fields := edit.Fields(m.form(stored, false), stored.Listing)
			for i := range fields {
				p, _ := param(&fields[i])
				known[p] = true
			}
		}
		m.names[seen] = known
	}
	if !known[p] {
		return hiddenName, nil
	}
	return p.Name, nil
}

// places names the parameters of a path: {id}, or orders/{id} when there are several.
func places(path []string, r *sitemap.Route) map[int]string {
	names, count, several := map[int]string{}, map[string]int{}, 0
	for _, s := range r.Template {
		if s.Kind != sitemap.Literal {
			several++
		}
	}
	for i, s := range r.Template {
		if s.Kind == sitemap.Literal {
			continue
		}
		name := path[i]
		if several > 1 && i > 0 {
			name = path[i-1] + "/" + name
		}
		if count[name]++; count[name] > 1 {
			name = fmt.Sprintf("%s (%d)", name, count[name])
		}
		names[i] = name
	}
	return names
}

// route describes a route in a line of a list, with some of its parameters: those that are
// left to try first.
func (m *mapped) route(ctx context.Context, r *sitemap.Route, accounts []string, limit int) (*Route, error) {
	path := m.path(r)
	line := &Route{
		Example: exchangeID(r.Example), Scheme: r.Origin.Scheme, Host: r.Origin.Host, Port: r.Origin.Port, Method: r.Method,
		Path: strings.Join(path, "/"), Corrected: r.Fix != 0, Exchanges: r.Exchanges(), NotCalled: r.Uncalled(accounts),
		Replays: m.replays(r), Called: []Called{}, Parameters: []Parameter{}, ParameterCount: len(r.Params), NotTried: len(r.Untried(m.as)),
	}
	if line.Probed = r.Probed(); line.Probed {
		line.NotCalled = nil
	}
	// The identities in the order that they are listed in, then the others.
	names := slices.Clone(accounts)
	for _, name := range slices.Sorted(maps.Keys(r.Statuses)) {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for _, name := range names {
		if statuses := r.Statuses[name]; len(statuses) > 0 {
			line.Called = append(line.Called, Called{As: name, Statuses: maps.Clone(statuses)})
		}
	}
	params := slices.Clone(r.Params)
	tried := func(p *sitemap.Tried) int {
		if m.as != "" {
			return p.As[m.as]
		}
		return p.Count
	}
	if len(params) > limit {
		slices.SortStableFunc(params, func(a, b *sitemap.Tried) int { return min(tried(a), 1) - min(tried(b), 1) })
		params = params[:limit]
	}
	named := places(path, r)
	for _, p := range params {
		name, err := named[p.At], error(nil)
		if p.Part != sitemap.PartPath {
			if name, err = m.name(ctx, p.Param, p.Seen); err != nil {
				return nil, err
			}
		}
		line.Parameters = append(line.Parameters, Parameter{Part: p.Part, Name: name, Tried: tried(p), As: maps.Clone(p.As), Added: p.Added})
	}
	return line, nil
}

func (m *mapped) detail(ctx context.Context, r *sitemap.Route, limit int) (*Route, error) {
	v, err := m.route(ctx, r, m.accounts(r.Origin.Host), cmp.Or(limit, detailParameters))
	if err != nil {
		return nil, err
	}
	if limit == 0 {
		size := 0
		for _, p := range v.Parameters {
			size += min(len(p.Name), 200)
		}
		if size > detailBudget { // those left to try come first in what is cut
			slices.SortStableFunc(v.Parameters, func(a, b Parameter) int { return min(a.Tried, 1) - min(b.Tried, 1) })
		}
		for n := len(v.Parameters); size > detailBudget; n-- {
			size -= min(len(v.Parameters[n-1].Name), 200)
			v.Parameters = v.Parameters[:n-1]
		}
	}
	v.Formats, v.Types = r.Formats, r.Types
	for _, other := range m.view.Methods(r) {
		v.Methods = append(v.Methods, MethodSeen{Method: other.Method, Example: exchangeID(other.Example), Probed: other.Probed()})
	}
	named := places(m.path(r), r)
	for _, actor := range r.Actors() {
		by := r.Replays[actor]
		replayed := Replayed{Actor: actor, Count: by.Count, Same: by.Same}
		params := slices.SortedFunc(maps.Keys(by.Changed), func(a, b sitemap.Param) int {
			return cmp.Or(by.Changed[b].Count-by.Changed[a].Count, strings.Compare(a.Part, b.Part), a.At-b.At, strings.Compare(a.Name, b.Name))
		})
		for _, p := range params[:min(len(params), cmp.Or(limit, detailParameters))] {
			name := named[p.At]
			if p.Part != sitemap.PartPath {
				if name, err = m.name(ctx, p, by.Changed[p].Seen); err != nil {
					return nil, err
				}
			}
			replayed.Changed = append(replayed.Changed, Changed{Part: p.Part, Name: name, Count: by.Changed[p].Count})
		}
		v.Replayed = append(v.Replayed, replayed)
	}
	for _, actor := range slices.Sorted(maps.Keys(r.Written)) {
		v.Written = append(v.Written, Written{Actor: actor, Count: r.Written[actor]})
	}
	e, err := m.store.Exchange(ctx, r.Example)
	if err != nil {
		return nil, err
	}
	example := newExchange(e)
	v.Exchange = &example
	return v, nil
}

// exchanges are those of the route of an exchange, for a search.
func (v *reader) exchanges(ctx context.Context, id int64) ([]int64, error) {
	view, _, err := v.routes(ctx)
	if err != nil {
		return nil, err
	}
	route := view.Of(id)
	if route == nil {
		return nil, v.noRoute(ctx, id)
	}
	all := []int64{}
	for c := range view.Calls(route) {
		all = append(all, c.ID)
	}
	return all, nil
}
