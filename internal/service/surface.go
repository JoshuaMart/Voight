package service

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"hash/maphash"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/scope"
	"github.com/JoshuaMart/voight/internal/sitemap"
	"github.com/JoshuaMart/voight/internal/store"
)

// surface is what the sitemap knows of a project, in memory. It is brought up to date
// before each answer, like [secrets], and made at the first one.
type surface struct {
	mu     sync.Mutex // held while it is brought up to date, and while a fix changes
	index  sitemap.Index
	last   int64               // the last exchange seen
	open   map[int64]bool      // those seen before their end
	kept   map[int64]kept      // those that did not leave, or not yet
	first  map[int64]int64     // of each replay, the start of its chain
	recent map[int64]*original // the originals of the last replays
	// known are the credentials of the identities, and tells how well those of each one say
	// that a request is its own: see [telling].
	known []store.Credential
	tells map[string]int
	// stale is true when the exchanges have to be read again.
	stale bool
	pages map[gotPage]string // the first path that got each one, or empty once it was read

	fixes   []sitemap.Fix
	lastFix int // the number of the last one made
}

// A kept is a request that did not leave, as far as is known, or not yet.
type kept struct {
	as           []string // who it is from
	host, method string
	open         bool
}

// An original is the request that a replay is compared with.
type original struct {
	sitemap.Original
	values map[sitemap.Param][]value
}

// A value is one of a request, decoded. In JSON, 1 and "1" are two values.
type value struct {
	text   string
	quoted bool
}

const (
	askedPage = 1000
	// originalsKept bounds those kept: the replays of an agent come in runs.
	originalsKept = 64
	// settingFix comes before the number of a correction of the routes.
	settingFix = "route "
)

// routes returns the routes with all that was recorded so far, and the requests that did
// not leave.
func (p *project) routes(ctx context.Context) (*sitemap.View, []kept, error) {
	s := &p.surface
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refresh(ctx, p.store); err != nil {
		return nil, nil, p.failure(ctx, fmt.Errorf("the requests of the project cannot be read: %w", err))
	}
	var unsent []kept
	for _, k := range s.kept {
		if !k.open {
			unsent = append(unsent, k)
		}
	}
	return s.index.View(s.fixes), unsent, nil
}

// madeAs returns the exchanges whose request is from an account, in order, those that did
// not leave included. It needs no route, which take longer to find.
func (p *project) madeAs(ctx context.Context, account string) ([]int64, error) {
	s := &p.surface
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refresh(ctx, p.store); err != nil {
		return nil, p.failure(ctx, fmt.Errorf("the requests of the project cannot be read: %w", err))
	}
	all := s.index.From(account)
	for id, k := range s.kept {
		if slices.Contains(k.as, account) {
			all = append(all, id)
		}
	}
	slices.Sort(all)
	return all, nil
}

func (s *surface) refresh(ctx context.Context, from *store.Store) error {
	credentials, err := from.CredentialsOf(ctx)
	if err != nil {
		return err
	}
	same := slices.EqualFunc(credentials, s.known, func(a, b store.Credential) bool { return a.ID == b.ID })
	if !same || s.stale || s.first == nil {
		// Who made each request has to be told again.
		s.known, s.tells = credentials, map[string]int{}
		for i := range credentials {
			c := &credentials[i]
			s.tells[c.Identity] = max(s.tells[c.Identity], telling(c))
		}
		s.index, s.last, s.stale = sitemap.Index{}, 0, false
		s.pages = map[gotPage]string{}
		s.open, s.first, s.recent, s.kept = map[int64]bool{}, map[int64]int64{}, map[int64]*original{}, map[int64]kept{}
	}
	put := func(a *store.Asked) error { return s.put(ctx, from, a) }
	if len(s.open) > 0 {
		open := make([]int64, 0, len(s.open))
		for id := range s.open {
			open = append(open, id)
		}
		if _, err := from.EachAsked(ctx, 0, 0, open, put); err != nil {
			return err
		}
	}
	for {
		count, err := from.EachAsked(ctx, s.last, askedPage, nil, func(a *store.Asked) error {
			if err := put(a); err != nil {
				return err
			}
			s.last = a.ID
			return nil
		})
		if err != nil || count < askedPage {
			return err
		}
	}
}

// put adds an exchange to the index, or completes it. One that it cannot read stays among
// those to read again.
func (s *surface) put(ctx context.Context, from *store.Store, a *store.Asked) error {
	if err := s.add(ctx, from, a); err != nil {
		return err
	}
	if delete(s.open, a.ID); a.Open {
		s.open[a.ID] = true
	}
	return nil
}

func (s *surface) add(ctx context.Context, from *store.Store, a *store.Asked) error {
	first := a.Base
	if known := s.first[first]; known != 0 {
		first = known
	}
	if first != 0 {
		s.first[a.ID] = first
	}
	if a.Method == "" && len(a.Request) == 0 {
		return nil // an answer to nothing
	}
	fields := edit.Fields(a.Request, a.Listing)
	as := s.accounts(fields, a.As)
	if !a.Left {
		s.kept[a.ID] = kept{as: as, host: a.Host, method: a.Method, open: a.Open}
		return nil
	}
	c := sitemap.Call{
		ID: a.ID, Origin: sitemap.Origin{Scheme: a.Scheme, Host: a.Host, Port: a.Port}, Method: a.Method, Target: a.Path,
		Status: a.Status, Type: a.Type, Actor: a.Actor, As: as, Written: !a.Alone && a.Base == 0, Page: a.Page, Empty: a.Empty,
	}
	err := s.look(ctx, from, a, c.Origin)
	if err != nil {
		return err
	}
	if c.To, err = leadsTo(ctx, from, a); err != nil {
		return err
	}
	params, format := parameters(fields)
	if c.Fields = s.index.Share(a.ID, params); len(format) > 0 {
		kind, _, _ := strings.Cut(format, ";")
		c.Format = strings.ToLower(strings.TrimSpace(kind))
	}
	if first != 0 {
		o, err := s.original(ctx, from, first)
		if err != nil {
			return err
		}
		if c.Original = &o.Original; o.values == nil {
			c.Original.Target = a.Path // it has no request: nothing says what changed
		} else {
			c.Changed = changes(s.values(fields), o.values)
		}
	}
	if first == 0 {
		c.Values = numbers(params, s.values(fields))
	}
	delete(s.kept, a.ID)
	s.index.Put(c)
	return nil
}

// A gotPage is one of a server, by the number of its bytes.
type gotPage struct {
	origin sitemap.Origin
	number int64
}

// nowhere is a page that says in a title that it is not there. The same words in its text
// may be about something else: an image, or an item of a list.
var nowhere = regexp.MustCompile(`(?is)<(?:title|h[12])\b[^>]*>[^<]{0,200}?(?:\b404\b|\bpage (?:(?:was|is|could|can) ?)?not (?:be )?found|\bpage introuvable)`)

// look tells a page that a server gives for any path, with a success: two paths got it, and
// it says that nothing is there. Two that only got the same page may be real, such as those
// that ask to log in.
func (s *surface) look(ctx context.Context, from *store.Store, a *store.Asked, origin sitemap.Origin) error {
	if a.Page == 0 {
		return nil
	}
	at := gotPage{origin, a.Page}
	path, _, _ := strings.Cut(a.Path, "?")
	if first, known := s.pages[at]; !known {
		s.pages[at] = path
		return nil
	} else if first == "" || first == path {
		return nil
	}
	responses, err := from.Responses(ctx, a.ID)
	if err != nil {
		return err
	}
	s.pages[at] = ""
	if resp := final(responses); resp != nil {
		if content, _, _ := resp.content(); nowhere.Match(content) {
			s.index.Gone(origin, a.Page)
		}
	}
	return nil
}

// leadsTo is the other host that a redirection leads to, or empty.
func leadsTo(ctx context.Context, from *store.Store, a *store.Asked) (string, error) {
	if a.Status < 300 || a.Status > 399 || a.Status == 304 {
		return "", nil
	}
	responses, err := from.Responses(ctx, a.ID)
	if err != nil {
		return "", err
	}
	resp := final(responses)
	if resp == nil {
		return "", nil
	}
	locations := resp.Lookup("Location")
	if len(locations) == 0 {
		return "", nil
	}
	to, err := url.Parse(strings.TrimSpace(locations[0].Value.String()))
	if err != nil || to.Hostname() == "" || scope.Host(to.Hostname()) == scope.Host(a.Host) {
		return "", nil
	}
	return scope.Host(to.Hostname()), nil
}

// original reads the request at the start of a chain of replays.
func (s *surface) original(ctx context.Context, from *store.Store, id int64) (*original, error) {
	if known := s.recent[id]; known != nil {
		return known, nil
	}
	o := &original{Original: sitemap.Original{ID: id}}
	if _, err := from.EachAsked(ctx, 0, 0, []int64{id}, func(a *store.Asked) error {
		o.Origin, o.Target = sitemap.Origin{Scheme: a.Scheme, Host: a.Host, Port: a.Port}, a.Path
		if len(a.Request) > 0 {
			o.values = s.values(edit.Fields(a.Request, a.Listing))
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if len(s.recent) >= originalsKept {
		clear(s.recent)
	}
	s.recent[id] = o
	return o, nil
}

// position matches the place of an element in the path of a JSON value: those of an
// array are one parameter.
var position = regexp.MustCompile(`\[[0-9]+\]`)

func param(f *edit.Field) (p sitemap.Param, isParameter bool) {
	switch f.Part {
	case "query", "form", "body":
		return sitemap.Param{Part: f.Part, Name: f.Name}, true
	case "json":
		return sitemap.Param{Part: f.Part, Name: position.ReplaceAllString(f.Name, "[]")}, true
	case sitemap.PartHeader:
		return sitemap.Param{Part: f.Part, Name: strings.ToLower(f.Name)}, false
	}
	return sitemap.Param{Part: f.Part, Name: f.Name}, false
}

// parameters returns those of a request, each once, and the type of its body.
func parameters(fields []edit.Field) (params []sitemap.Param, format string) {
	seen := map[sitemap.Param]bool{}
	body := false
	for i := range fields {
		p, isParameter := param(&fields[i])
		if p.Part == sitemap.PartHeader && p.Name == "content-type" {
			format = string(fields[i].Value)
		}
		if isParameter && !seen[p] {
			seen[p], body = true, body || p.Part != "query"
			params = append(params, p)
		}
	}
	if !body {
		format = ""
	}
	return params, format
}

// The answers of [telling].
const (
	tellsLittle  = iota // such as a language
	tellsMaybe          // a long value, with any name
	tellsSession        // the name of a session or of a key
)

// telling says how well a credential tells an identity from the others. One made from all
// the cookies of a request has ordinary ones too, that anybody may have.
func telling(c *store.Credential) int {
	place := edit.Credential{Kind: c.Kind, Name: c.Name}
	switch {
	case c.Kind == store.CredentialCookie && edit.Analytics(c.Name, c.Value):
		return tellsLittle
	case place.Suspect():
		return tellsSession
	case len(c.Value) >= longValue && !place.Forgery():
		return tellsMaybe
	}
	return tellsLittle
}

// holds returns the credentials whose value a field has. place is true when an identity is
// known by what it has there.
func (s *surface) holds(f *edit.Field) (of []*store.Credential, place bool) {
	for i := range s.known {
		c := &s.known[i]
		at := edit.Credential{Kind: c.Kind, Name: c.Name}
		if !f.Holds(at) {
			continue
		}
		place = place || telling(c) == s.tells[c.Identity] && !at.Forgery()
		if bytes.Equal(f.Value, c.Value) || c.Kind == store.CredentialToken && plain(f).text == string(c.Value) {
			of = append(of, c)
		}
	}
	return of, place
}

// accounts tells who a request is from: the identities whose values it has. Each one is
// known by what tells it best: one with a session is not by its language. A value that
// several have says nothing unless it seems to authenticate. asked is what a replay was
// asked as.
func (s *surface) accounts(fields []edit.Field, asked string) []string {
	var sure, shared []string
	suspect, long := false, false
	for i := range fields {
		f := &fields[i]
		if empty(f) {
			continue // a session that ended, or that somebody took out
		}
		of, place := s.holds(f)
		if len(of) == 0 {
			if f.Part == sitemap.PartCookie && edit.Analytics(f.Name, f.Value) {
				continue // it says nothing of who is there, declared or not
			}
			header := f.Part == sitemap.PartHeader || f.Part == sitemap.PartCookie
			suspect = suspect || place || header && f.Suspect()
			forgery := edit.Credential{Kind: store.CredentialCookie, Name: f.Name}.Forgery()
			long = long || f.Part == sitemap.PartCookie && len(f.Value) >= longValue && !forgery
			continue
		}
		var names []string
		most := tellsLittle
		for _, c := range of {
			if one := telling(c); one == s.tells[c.Identity] && !slices.Contains(names, c.Identity) {
				names, most = append(names, c.Identity), max(most, one)
			}
		}
		if len(names) == 1 {
			sure = append(sure, names...)
		} else if most > tellsLittle {
			shared = append(shared, names...)
		}
	}
	for _, names := range [][]string{sure, shared} {
		if len(names) > 0 {
			slices.Sort(names)
			return slices.Compact(names)
		}
	}
	if suspect || long && asked != Anonymous {
		return []string{sitemap.Undeclared}
	}
	return []string{sitemap.Anonymous}
}

// empty reports whether a field has no value.
func empty(f *edit.Field) bool {
	v := plain(f)
	return v.text == "" || f.Part == "json" && !v.quoted && v.text == "null"
}

// longValue is from what length a value with any name may be a session. A replay asked
// as nobody keeps those that no identity declares, and its answer says so.
const longValue = 16

// plain decodes the value of a field.
func plain(f *edit.Field) value {
	switch f.Part {
	case "query", "form":
		return value{text: unescape(string(f.Value))}
	case "json":
		if len(f.Value) > 0 && f.Value[0] == '"' {
			return value{string(jsonText(f.Value)), true}
		}
	}
	return value{text: string(f.Value)}
}

// values returns those of a request, without what authenticates it nor what follows from
// the rest.
func (s *surface) values(fields []edit.Field) map[sitemap.Param][]value {
	all := map[sitemap.Param][]value{}
	for i := range fields {
		f := &fields[i]
		p, _ := param(f)
		switch {
		case p.Part == sitemap.PartPath, p.Part == sitemap.PartHeader && (strings.HasPrefix(p.Name, ":") || p.Name == "host" || p.Name == "content-length"):
			continue
		}
		if of, _ := s.holds(f); len(of) == 0 {
			all[p] = append(all[p], plain(f))
		}
	}
	return all
}

// seed makes the numbers of [numbers] mean nothing out of this process.
var seed = maphash.MakeSeed()

// numbers gives one to the value of each parameter, or 0 to one without a value to compare.
func numbers(params []sitemap.Param, values map[sitemap.Param][]value) []uint64 {
	all := make([]uint64, len(params))
	for i, p := range params {
		if of := values[p]; len(of) > 0 {
			var h maphash.Hash
			h.SetSeed(seed)
			for _, v := range of {
				maphash.WriteComparable(&h, v)
			}
			all[i] = max(h.Sum64(), 1)
		}
	}
	return all
}

// changes returns what a replay sent with a value that the original does not have there. A
// conversion moves a parameter to another part, which is no other value.
func changes(sent, before map[sitemap.Param][]value) (all []sitemap.Param) {
	for p, values := range sent {
		had, moved := before[p], false
		if had == nil {
			for _, part := range []string{"query", "form", "json"} {
				if p.Part != part && p.Part != sitemap.PartHeader && p.Part != sitemap.PartCookie {
					had, moved = append(had, before[sitemap.Param{Part: part, Name: p.Name}]...), true
				}
			}
		}
		if slices.ContainsFunc(values, func(v value) bool {
			return !slices.ContainsFunc(had, func(old value) bool { return old.text == v.text && (moved || old.quoted == v.quoted) })
		}) {
			all = append(all, p)
		}
	}
	slices.SortFunc(all, func(a, b sitemap.Param) int { return strings.Compare(a.Part+" "+a.Name, b.Part+" "+b.Name) })
	return all
}

// loadFixes reads the corrections of the routes, the numbers of those removed included.
func (p *project) loadFixes() error {
	stored, err := p.store.Settings(p.ctx, settingFix)
	if err != nil {
		return err
	}
	for name, text := range stored {
		number, err := strconv.Atoi(strings.TrimPrefix(name, settingFix))
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		p.surface.lastFix = max(p.surface.lastFix, number)
		var fix *sitemap.Fix
		if err := json.Unmarshal(text, &fix); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if fix != nil {
			p.surface.fixes = append(p.surface.fixes, *fix)
		}
	}
	return nil
}

// A correction is what to change in the routes.
type correction struct {
	merge       []int64
	split, undo int64
	all         bool
}

// fix records a correction of the routes. The one it replaces goes away.
func (v *reader) fix(ctx context.Context, actor string, c correction) error {
	if _, _, err := v.routes(ctx); err != nil {
		return err
	}
	s := &v.surface
	s.mu.Lock()
	defer s.mu.Unlock()
	view := s.index.View(s.fixes)
	of := func(id int64) (*sitemap.Route, error) {
		if r := view.Of(id); r != nil {
			return r, nil
		}
		return nil, v.noRoute(ctx, id)
	}
	fixes, changed := slices.Clone(s.fixes), map[string]any{}
	remove := func(gone func(*sitemap.Fix) bool) {
		fixes = slices.DeleteFunc(fixes, func(f sitemap.Fix) bool {
			if !gone(&f) {
				return false
			}
			changed[settingFix+strconv.Itoa(f.ID)] = nil
			return true
		})
	}
	made := sitemap.Fix{ID: s.lastFix + 1}
	switch {
	case c.undo != 0:
		r, err := of(c.undo)
		if err != nil {
			return err
		}
		if r.Fix == 0 {
			return invalid("the route of %s was not corrected by hand", exchangeID(c.undo))
		}
		remove(func(f *sitemap.Fix) bool { return f.ID == r.Fix })
	case c.split != 0:
		r, err := of(c.split)
		if err != nil {
			return err
		}
		if made.Origin, made.Template = r.Origin, view.Split(c.split, c.all); made.Template == nil {
			return invalid("the path of %s has no parameter: there is nothing to split", exchangeID(c.split))
		}
	default:
		var routes []*sitemap.Route
		for _, id := range c.merge {
			r, err := of(id)
			if err != nil {
				return err
			}
			routes = append(routes, r)
		}
		template, err := sitemap.Merge(routes)
		if err != nil {
			return invalid("%s", err)
		}
		made.Origin, made.Template = routes[0].Origin, template
	}
	if made.Template != nil {
		for _, segment := range made.Template {
			if !utf8.ValidString(segment.Text) {
				return invalid("the path has bytes that are not UTF-8, and cannot be kept in a correction")
			}
		}
		remove(made.Covers)
		fixes = append(fixes, made)
		changed[settingFix+strconv.Itoa(made.ID)] = made
	}
	if err := v.store.Set(actor, changed); err != nil {
		return wrap(err, "")
	}
	if s.fixes = fixes; made.Template != nil {
		s.lastFix = made.ID
	}
	s.index.Forget()
	return nil
}
