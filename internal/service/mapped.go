package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/scope"
	"github.com/JoshuaMart/voight/internal/sitemap"
	"github.com/JoshuaMart/voight/internal/store"
)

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
		if !m.asked(route.Origin.Host, route.Method, host, r.Method) {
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
		} else if r.Path == "" && r.Type == "" && route.Static() {
			c.Static++
			continue
		} else {
			c.Routes++
			if route.Leads() != "" {
				c.Elsewhere++
			}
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

// asked reports whether the filters on the host and the method, when given, keep a request.
func (m *mapped) asked(host, method, wantedHost, wantedMethod string) bool {
	return (wantedHost == "" || scope.Match(wantedHost, host)) &&
		(wantedMethod == "" || strings.EqualFold(m.secrets.String(method), wantedMethod))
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
		Path: strings.Join(path, "/"), Corrected: r.Fix != 0, Empty: r.Empty(), Exchanges: r.Exchanges(), NotCalled: r.Uncalled(accounts),
		Replays: m.replays(r), Called: []Called{}, Parameters: []Parameter{}, ParameterCount: len(r.Params), NotTried: len(r.Untried(m.as)),
	}
	if to := r.Leads(); to != "" {
		line.Leads = within(string(m.text([]byte(to), false)), maxHeaderShown)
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
		line.Parameters = append(line.Parameters, Parameter{Part: p.Part, Name: name, Tried: tried(p), Sent: p.Sent, As: maps.Clone(p.As), Added: p.Added})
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
