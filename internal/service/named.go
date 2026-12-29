package service

import (
	"cmp"
	"context"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/internal/scope"
	"github.com/JoshuaMart/voight/internal/sitemap"
)

// Named is what the pages and the scripts of the history name, and that nobody requested.
// Nothing is sent to know it.
type Named struct {
	// Pages and Scripts are how many were read, and Unread how many were not, for lack of
	// time.
	Pages   int `json:"pages"`
	Scripts int `json:"scripts"`
	Unread  int `json:"unread,omitzero"`
	// Shown are in the order of [NamedKinds]. Count is how many there are, by kind, Files
	// how many files they stand for, and Next what to give as from to read on.
	Shown []NamedAddress `json:"shown"`
	Count map[string]int `json:"count"`
	Files int            `json:"files,omitzero"`
	From  int            `json:"from,omitzero"`
	Next  int            `json:"next,omitzero"`
	// Assets counts the images, the styles and the fonts. Elsewhere are the other hosts in
	// scope, and Outside is how many are not.
	Assets        int           `json:"assets,omitzero"`
	Elsewhere     []OutsideHost `json:"elsewhere,omitempty"`
	MoreElsewhere int           `json:"more_elsewhere,omitzero"`
	Outside       int           `json:"outside,omitzero"`
	// Others are programs of the hosts of Elsewhere that nobody requested, a few for each,
	// and MoreOthers how many more there are.
	Others     []NamedAddress `json:"others,omitempty"`
	MoreOthers int            `json:"more_others,omitzero"`
	// Mistaken are links that lack their http:// or their mailto:, set apart. MoreMistaken is
	// how many are not there.
	Mistaken     []string `json:"mistaken,omitempty"`
	MoreMistaken int      `json:"more_mistaken,omitzero"`
	// Left is true when there were too many addresses to look at all of them.
	Left bool `json:"left,omitzero"`
}

// A NamedAddress is a form, an address, or the files of a folder with the same extension.
type NamedAddress struct {
	Kind string `json:"kind"`
	Link
	// By is the first exchange that names it.
	By string `json:"by" mask:"-"`
	// Completed is true for a program that a script names in two parts: PAGE + "&c=list".
	Completed bool `json:"completed,omitzero"`
	// Fields are the names of those of a form.
	Fields []string `json:"fields,omitempty"`
	// Files is how many there are, in Folder and with Extension, which is empty when they
	// have none. Address is then one of them.
	Files     int    `json:"files,omitzero"`
	Folder    string `json:"folder,omitzero"`
	Extension string `json:"extension,omitzero"`
}

// The values of [NamedAddress.Kind]: a form; an address with a query, or whose name is that
// of a program; one that was requested and is not there; a likely one, of a script; files.
const (
	NamedForm    = "form"
	NamedProgram = "program"
	NamedGone    = "gone"
	NamedText    = "text"
	NamedFiles   = "files"
)

// NamedKinds are in the order of what is worth a look first.
var NamedKinds = []string{NamedForm, NamedProgram, NamedGone, NamedText, NamedFiles}

const (
	// pagesOfRoute bounds the pages of a kind that are read of one route: the next ones name the same.
	pagesOfRoute = 5
	// maxNamedPages bounds those read at all, and namedTime how long it takes.
	maxNamedPages = 2000
	namedTime     = 15 * time.Second
	// defaultNamed is how many are shown when no limit is given.
	defaultNamed = 60
	// maxNamedFields bounds the fields of a form that are named.
	maxNamedFields = 20
	// maxOthers bounds the programs of other hosts, and othersOfHost those of one.
	maxOthers    = 12
	othersOfHost = 3
)

// program matches the path of what a server runs.
var program = regexp.MustCompile(`(?i)(?:\.(?:php[0-9]?|phtml|cgi|fcgi|pl|py|rb|jspx?|do|action|aspx?|asmx|ashx|svc|cfm)(?:/|$)|(?:^|/)(?:cgi-bin|cgi|servlet)/.)`)

// fileType is what an extension looks like.
var fileType = regexp.MustCompile(`^\.(?:[a-z][a-z0-9]{0,7}|7z)$`)

// named reads the pages of some hosts, or of all when host is empty.
func (m *mapped) named(ctx context.Context, r SitemapRequest, host string) (*Named, error) {
	v := &Named{Shown: []NamedAddress{}, Count: map[string]int{}, From: r.From}
	reader := newLinkReader(m.reader, m.view)
	requested := map[string]bool{}
	for _, route := range m.view.Routes {
		requested[route.Origin.Host] = true
	}
	reader.wanted = func(name string) bool {
		if host != "" {
			return scope.Match(host, name)
		}
		return requested[name]
	}
	var forms []NamedAddress
	known := map[string]bool{}
	given := map[string]map[string]string{} // to each script, the variables of its pages
	ids := m.pages(host)
	end := time.Now().Add(namedTime)
	for i, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if i == maxNamedPages || time.Now().After(end) {
			v.Unread = len(ids) - i
			break
		}
		e, err := m.store.Exchange(ctx, id)
		if err != nil {
			return nil, err
		}
		responses, err := m.store.Responses(ctx, id)
		if err != nil {
			return nil, err
		}
		resp := final(responses)
		if resp == nil {
			continue
		}
		content, _, _ := m.body(resp)
		as := textKindOf(e.Type, e.Path)
		script := as == isScript
		if script {
			v.Scripts++
		} else {
			v.Pages++
		}
		doc := reader.open(e, content, as)
		page := &Links{}
		reader.forms(page, doc, 1<<30)
		for i := range page.Forms {
			f := &page.Forms[i]
			if f.OutOfScope || f.Exchange != "" && !f.Gone && len(f.New) == 0 {
				continue
			}
			if to, err := url.Parse(f.Address); err == nil && !reader.wanted(scope.Host(to.Hostname())) {
				continue
			}
			one := NamedAddress{Kind: NamedForm, By: exchangeID(id), Link: Link{Method: f.Method, Address: f.Address, Seen: f.Seen, Comment: f.Comment}}
			for _, field := range f.Fields {
				if len(one.Fields) < maxNamedFields && !slices.Contains(one.Fields, field.Name) {
					one.Fields = append(one.Fields, field.Name)
				}
			}
			if key := f.Method + " " + f.Address + " " + strings.Join(one.Fields, " "); !known[key] {
				known[key] = true
				forms = append(forms, one)
			}
		}
		reader.addresses(page, doc)
		reader.given = nil
		if script {
			reader.given = given[scriptKey(reader.page)]
		}
		reader.code(page, doc)
		if !script {
			reader.give(given, doc)
		}
		v.Left = v.Left || page.Left > 0 || page.CodeLeft
	}
	v.Assets = len(reader.static)
	v.show(slices.Concat(forms, reader.unasked()), r)
	v.Elsewhere, v.MoreElsewhere = hostsOf(reader.elsewhere)
	v.Outside = len(reader.refused)
	v.Mistaken, v.MoreMistaken = reader.mistaken, len(reader.moreMistaken)
	v.Others, v.MoreOthers = reader.programs(r.Path)
	return v, nil
}

// programs are those of the hosts that are only counted. The ones of scripts come first:
// they are what an application calls.
func (r *linkReader) programs(path string) (some []NamedAddress, more int) {
	groups := slices.DeleteFunc(slices.Clone(r.apart), func(g *group) bool {
		return g.Exchange != "" && len(g.New) == 0 || !strings.Contains(strings.ToLower(g.Address), strings.ToLower(path))
	})
	groups = slices.Concat(slices.DeleteFunc(slices.Clone(groups), func(g *group) bool { return !g.script }), slices.DeleteFunc(slices.Clone(groups), func(g *group) bool { return g.script }))
	of := map[string]int{}
	for key, g := range r.each(groups, r.others) {
		if of[key.origin.Host]++; of[key.origin.Host] > othersOfHost || len(some) == maxOthers {
			more++
			continue
		}
		one := NamedAddress{Kind: NamedProgram, Link: g.Link, By: g.by}
		if one.Alike == 0 {
			one.Path = ""
		}
		some = append(some, one)
	}
	return some, more
}

// pages are the exchanges to read, the pages before the scripts: the last successes of each
// route. A replay is left out, since a value that it sent may be in its page.
func (m *mapped) pages(host string) []int64 {
	var pages, scripts []int64
	for _, route := range m.view.Routes {
		if host != "" && !scope.Match(host, route.Origin.Host) || route.Probed() {
			continue
		}
		// A program may answer in several kinds: one does not take the place of another.
		last := map[textKind]map[string]int64{}
		for c := range m.view.Calls(route) {
			as := textKindOf(c.Type, c.Target)
			if c.Original != nil || c.Status < 200 || c.Status > 299 || as == noLinks {
				continue
			}
			if last[as] == nil {
				last[as] = map[string]int64{}
			}
			last[as][c.Target] = c.ID
		}
		for _, as := range []textKind{isHTML, isXML, isMarkdown, isJSON, isScript} {
			ids := slices.SortedFunc(maps.Values(last[as]), func(a, b int64) int { return cmp.Compare(b, a) })
			if ids = ids[:min(len(ids), pagesOfRoute)]; as == isScript {
				scripts = append(scripts, ids...)
			} else {
				pages = append(pages, ids...)
			}
		}
	}
	return append(pages, scripts...)
}

// unasked are the addresses found that nobody requested, those that are not there, and
// those with a parameter that no request had.
func (r *linkReader) unasked() (all []NamedAddress) {
	type folder struct {
		origin          sitemap.Origin
		name, extension string
	}
	files := map[folder]*NamedAddress{}
	var folders []*NamedAddress
	left := func(g *group) bool { return g.Exchange == "" || g.Gone || len(g.New) > 0 }
	for key, g := range r.each(r.all, r.links) {
		if !left(g) {
			continue
		}
		one := NamedAddress{Kind: NamedProgram, Link: g.Link, By: g.by}
		one.Address = cmp.Or(g.query, one.Address)
		if one.Alike == 0 {
			one.Path = ""
		}
		extension := strings.ToLower(path.Ext(g.path))
		if !fileType.MatchString(extension) {
			extension = "" // of a version, or of a sentence
		}
		switch {
		case g.Gone:
			one.Kind = NamedGone
		case g.Exchange != "" && (extension == ".js" || extension == ".mjs"):
			continue // the query of a script is for the browser
		case g.Exchange != "", g.Hidden, g.query != "" && extension != ".js" && extension != ".mjs", program.MatchString(g.path):
		case extension == "" && strings.Contains(key.template, "{"):
		default:
			dir, _ := path.Split(g.path)
			at := folder{key.origin, dir, extension}
			if files[at] == nil {
				one.Kind, one.Folder, one.Extension = NamedFiles, r.written(dir, maxAddress), r.written(extension, maxFieldValue)
				files[at] = &one
				folders = append(folders, &one)
			}
			files[at].Files += 1 + g.Alike
			files[at].Comment = files[at].Comment && g.Comment
			continue
		}
		all = append(all, one)
	}
	for key, g := range r.each(r.inCode, r.texts) {
		if !left(g) || g.Gone && !g.Inner {
			continue // a guess of the script, but for an inner one: another host may have it
		}
		if key.method == "GET" {
			key.method = ""
		}
		if r.links[key] != nil {
			continue // a link has it too
		}
		one := NamedAddress{Kind: NamedText, Link: g.Link, By: g.by}
		if g.completed {
			one.Kind, one.Completed = NamedProgram, true
		} else if g.Gone {
			one.Kind = NamedGone
		}
		if one.Alike == 0 {
			one.Path = ""
		}
		all = append(all, one)
	}
	for _, one := range folders {
		one.Alike, one.Path = 0, ""
		all = append(all, *one)
	}
	return all
}

// each gives the groups of a list in its order, with their keys.
func (r *linkReader) each(list []*group, by map[groupKey]*group) func(yield func(groupKey, *group) bool) {
	keys := make(map[*group]groupKey, len(by))
	for key, g := range by {
		keys[g] = key
	}
	return func(yield func(groupKey, *group) bool) {
		for _, g := range list {
			if !yield(keys[g], g) {
				return
			}
		}
	}
}

// show keeps what an answer has room for, in order: the scripts that nobody read come first
// among the files, then the names without an extension, then the larger folders.
func (v *Named) show(all []NamedAddress, r SitemapRequest) {
	if r.Path != "" {
		all = slices.DeleteFunc(all, func(a NamedAddress) bool {
			return !strings.Contains(strings.ToLower(a.Address), strings.ToLower(r.Path)) && !strings.Contains(strings.ToLower(a.Folder), strings.ToLower(r.Path))
		})
	}
	rank := func(a *NamedAddress) int {
		at := slices.Index(NamedKinds, a.Kind) * 4
		switch {
		case a.Kind == NamedText && a.Method == "", a.Kind == NamedFiles && a.Extension == "", a.Kind == NamedProgram && !a.Completed:
			at++
		case a.Kind == NamedFiles && a.Extension != ".js" && a.Extension != ".mjs":
			at += 2
		}
		return at
	}
	slices.SortStableFunc(all, func(a, b NamedAddress) int { return cmp.Or(rank(&a)-rank(&b), b.Files-a.Files) })
	limit, budget := cmp.Or(r.Limit, defaultNamed), routesBudget
	for i := range all {
		a := &all[i]
		v.Count[a.Kind]++
		v.Files += a.Files
		if i < r.From || v.Next > 0 {
			continue
		}
		if len(v.Shown) == limit || r.Limit == 0 && budget < 0 {
			v.Next = i
			continue
		}
		budget -= len(a.Address) + len(a.Folder) + len(strings.Join(a.Fields, ", ")) + 40
		v.Shown = append(v.Shown, *a)
	}
}

// hostsOf lists the hosts that are named most, and how many more there are.
func hostsOf(count map[string]int) (all []OutsideHost, more int) {
	for host, n := range count {
		all = append(all, OutsideHost{host, n})
	}
	slices.SortFunc(all, func(a, b OutsideHost) int { return cmp.Or(b.Count-a.Count, strings.Compare(a.Host, b.Host)) })
	if more = len(all) - maxOutside; more > 0 {
		return all[:maxOutside], more
	}
	return all, 0
}
