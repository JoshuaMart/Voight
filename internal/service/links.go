package service

import (
	"cmp"
	"context"
	"net"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/mask"
	"github.com/JoshuaMart/voight/internal/scope"
	"github.com/JoshuaMart/voight/internal/sitemap"
	"github.com/JoshuaMart/voight/internal/store"
)

// Links is where a page leads, and what of it was requested already. Nothing is sent to
// know it: it is read in the page and in the history.
type Links struct {
	// Origin is that of the page, such as https://lab.test.
	Origin string `json:"origin"`
	// Forms are there from the start only. MoreForms is how many are not.
	Forms     []Form `json:"forms,omitempty"`
	MoreForms int    `json:"more_forms,omitzero"`
	// Loose are the fields that no form has.
	Loose     []FormField `json:"loose,omitempty"`
	MoreLoose int         `json:"more_loose,omitzero"`
	// Shown are the links to the host of the page and to the others in scope, one for the
	// addresses that look alike: those never requested first. Count is how many there are,
	// Never how many of them nobody requested, and Next what to give as from to read on.
	Shown []Link `json:"shown"`
	Count int    `json:"count"`
	Never int    `json:"never"`
	Next  int    `json:"next,omitzero"`
	// Assets counts the images, the styles and the fonts, which are not listed.
	Assets int `json:"assets,omitzero"`
	// Outside are the hosts out of scope, which are only counted.
	Outside     []OutsideHost `json:"outside,omitempty"`
	MoreOutside int           `json:"more_outside,omitzero"`
	// Unread counts the addresses that cannot be read, and Left those that are too many.
	Unread int `json:"unread,omitzero"`
	Left   int `json:"left,omitzero"`
	// Scripts is how many scripts the page holds, whose addresses are not looked for.
	Scripts int `json:"scripts,omitzero"`
	// Problem says why the page may not be whole.
	Problem string `json:"problem,omitzero"`
}

// A Link is an address of a page.
type Link struct {
	Address string `json:"address"`
	// Alike is how many other addresses of the page have the same Path, such as /users/{id}.
	Alike int    `json:"alike,omitzero"`
	Path  string `json:"path,omitzero"`
	Seen
	// Comment is true when only comments of the page have it.
	Comment bool `json:"comment,omitzero"`
}

// Seen is what the history has of an address.
type Seen struct {
	// Exchange is one of its route, or empty when nobody requested it.
	Exchange string `json:"exchange,omitzero" mask:"-"`
	// Methods are the other ones that were, when this one was not.
	Methods []string `json:"methods,omitempty"`
	// New are the parameters that no request of the route had.
	New []string `json:"new,omitempty"`
	// Hidden is true for an address with a secret in its path: nobody knows if it was.
	Hidden bool `json:"hidden,omitzero"`
}

// A Form is one of a page.
type Form struct {
	Method   string `json:"method"`
	Address  string `json:"address"`
	Encoding string `json:"encoding,omitzero"`
	Seen
	Fields     []FormField `json:"fields"`
	MoreFields int         `json:"more_fields,omitzero"`
	Comment    bool        `json:"comment,omitzero"`
	OutOfScope bool        `json:"out_of_scope,omitzero"`
}

// A FormField is a value that a form sends, with what the page puts there.
type FormField struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"` // the type of an input, "select", "textarea" or "meta"
	Value string `json:"value,omitzero"`
	// Unchecked is true for a box that a browser would not send.
	Unchecked bool `json:"unchecked,omitzero"`
	// Comment is true for one of a comment, outside any form.
	Comment bool `json:"comment,omitzero"`
}

// OutsideHost is a host out of scope that a page names.
type OutsideHost struct {
	Host  string `json:"host"`
	Count int    `json:"count"`
}

const (
	viewLinks = "links"

	// maxAddresses bounds the addresses of a page that are looked at.
	maxAddresses = 20_000
	// maxFields bounds the fields of a form, maxOutside the hosts out of scope, and
	// maxAddress and maxFieldValue what is shown of a text.
	maxFields     = 60
	maxNames      = 100 // of the parameters of an address, and of those new to a route
	maxOutside    = 15
	maxAddress    = 300
	maxFieldValue = 80
)

// assets are the files that only change how a page looks.
var assets = []string{
	".css", ".png", ".jpg", ".jpeg", ".gif", ".svg", ".ico", ".webp", ".avif", ".bmp", ".woff", ".woff2", ".ttf", ".otf", ".eot",
}

// links reads the addresses and the forms of a response. What the reader may not see is
// masked before anything is taken from the page.
func (p *reader) links(ctx context.Context, e store.Exchange, m *message, from, length int) (*Links, error) {
	if m == nil {
		return nil, invalid("%s has no response", exchangeID(e.ID))
	}
	content, _, problem := p.body(m)
	kind := strings.ToLower(contentType(m))
	if !strings.Contains(kind, "html") && (kind != "x-unknown" || !strings.HasPrefix(strings.TrimSpace(string(content[:min(len(content), 512)])), "<")) {
		return nil, invalid("%s is no page: only HTML has links to list, and this is %s. Look for its addresses with a text to find", exchangeID(e.ID), kind)
	}
	view, _, err := p.routes(ctx)
	if err != nil {
		return nil, err
	}
	if !m.Complete && problem == "" {
		problem = "the page is not complete"
	}
	r := &linkReader{reader: p, find: view.Finder(), known: map[string]int{}}
	doc := readPage(r.hide(content))
	r.page = &url.URL{Scheme: e.Scheme, Host: hostPort(e.Scheme, e.Host, e.Port), Path: "/"}
	if own, err := url.Parse(string(r.hide(p.text([]byte(e.Path), false)))); err == nil {
		r.page = r.page.ResolveReference(own)
		r.page.Scheme, r.page.Host = e.Scheme, hostPort(e.Scheme, e.Host, e.Port) // of the connection
	}
	r.base = r.page
	if doc.base != "" {
		if base, err := r.page.Parse(clean(doc.base)); err == nil {
			r.base = base
		}
	}
	v := &Links{Origin: r.page.Scheme + "://" + r.page.Host, Shown: []Link{}, Scripts: doc.scripts, Problem: problem}
	left := length
	if from == 0 {
		left -= r.forms(v, doc, length/2)
	}
	r.addresses(v, doc, from, left)
	return v, nil
}

// hostPort writes a host as in a URL.
func hostPort(scheme, host string, port int) string {
	if port == defaultPort(scheme) {
		if strings.Contains(host, ":") {
			return "[" + host + "]"
		}
		return host
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func defaultPort(scheme string) int {
	if scheme == "https" {
		return 443
	}
	return 80
}

// clean removes what a browser ignores in an address.
func clean(address string) string {
	return strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(strings.TrimSpace(address))
}

// A linkReader finds what the addresses of a page are.
type linkReader struct {
	*reader
	find       func(sitemap.Origin, string) []*sitemap.Route
	page, base *url.URL
	labels     []string // the ones that hide a secret in the page
	known      map[string]int
}

// A label has characters that end an address or a part of it: a word takes its place while
// the address is read.
const (
	labelStart = "voight0hidden"
	labelEnd   = "z"
)

var labelWord = regexp.MustCompile(labelStart + `([0-9]{1,9})` + labelEnd)

func (r *linkReader) hide(text []byte) []byte {
	if r.secrets.Empty() {
		return text
	}
	return mask.Label.ReplaceAllFunc(text, func(label []byte) []byte {
		at, known := r.known[string(label)]
		if !known {
			at = len(r.labels)
			r.labels, r.known[string(label)] = append(r.labels, string(label)), at
		}
		return []byte(labelStart + strconv.Itoa(at) + labelEnd)
	})
}

// show puts the labels back, and cuts what is too long.
func (r *linkReader) show(text string, most int) string {
	if len(r.labels) > 0 && strings.Contains(text, labelStart) {
		text = labelWord.ReplaceAllStringFunc(text, func(word string) string {
			if at, err := strconv.Atoi(word[len(labelStart) : len(word)-len(labelEnd)]); err == nil && at < len(r.labels) {
				return r.labels[at]
			}
			return word // the page wrote it
		})
	}
	if len(text) <= most {
		return text
	}
	for most > 0 && !utf8.RuneStart(text[most]) {
		most--
	}
	return text[:most] + "..."
}

func (r *linkReader) address(u *url.URL) string {
	shown := *u
	shown.Fragment, shown.RawFragment = "", ""
	return r.show(shown.String(), maxAddress)
}

func originOf(u *url.URL) sitemap.Origin {
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		port = defaultPort(u.Scheme)
	}
	return sitemap.Origin{Scheme: u.Scheme, Host: scope.Host(u.Hostname()), Port: port}
}

func pathOf(u *url.URL) string { return cmp.Or(u.EscapedPath(), "/") }

// seen says what the history has of a request. names are its parameters in a part.
func (r *linkReader) seen(u *url.URL, method, part string, names []string) (s Seen, template string) {
	target := pathOf(u)
	template = sitemap.Shape(target).String()
	if len(r.labels) > 0 && strings.Contains(target, labelStart) {
		return Seen{Hidden: true}, template
	}
	var route *sitemap.Route
	for _, one := range r.find(originOf(u), target) {
		if one.Method == method {
			route = one
		} else if !slices.Contains(s.Methods, one.Method) {
			s.Methods = append(s.Methods, one.Method)
		}
		template = one.Template.String()
	}
	if route == nil {
		return s, template
	}
	s.Exchange, s.Methods = exchangeID(route.Example), nil
	for _, name := range names {
		known := slices.ContainsFunc(route.Params, func(p *sitemap.Tried) bool { return p.Part == part && unescape(p.Name) == name })
		if !known && !slices.Contains(s.New, name) {
			s.New = append(s.New, name)
		}
	}
	return s, template
}

// queryNames returns the first names of a query, in their order.
func queryNames(u *url.URL) (names []string) {
	for pair := range strings.SplitSeq(u.RawQuery, "&") {
		name, _, _ := strings.Cut(pair, "=")
		if len(names) == maxNames {
			break
		}
		if name = unescape(name); name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

func (r *linkReader) addresses(v *Links, doc *document, from, budget int) {
	type group struct {
		Link
		own  bool // on the host of the page
		page map[string]bool
	}
	type key struct {
		origin   sitemap.Origin
		template string
	}
	groups, known := []*group{}, map[key]*group{}
	outside, seen, static := map[string]int{}, map[string]*group{}, map[string]bool{}
	for i, l := range doc.links {
		if len(seen)+len(static) >= maxAddresses {
			v.Left = len(doc.links) - i
			break
		}
		address := clean(l.address)
		if strings.HasPrefix(address, "#") {
			continue
		}
		u, err := r.base.Parse(address)
		if err != nil {
			v.Unread++
			continue
		}
		if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
			continue // mailto:, javascript:, data:
		}
		host := scope.Host(u.Hostname())
		if r.refusal(host) != "" {
			outside[r.show(host, maxAddress)]++
			continue
		}
		full := u.Scheme + "://" + u.Host + pathOf(u) + "?" + u.RawQuery
		if g := seen[full]; g != nil {
			g.Comment = g.Comment && l.comment
			continue
		}
		if slices.Contains(assets, strings.ToLower(path.Ext(u.Path))) {
			static[full] = true
			continue
		}
		names := queryNames(u)
		found, template := r.seen(u, "GET", "query", names)
		at := key{originOf(u), template}
		g := known[at]
		if g == nil {
			g = &group{Link: Link{Address: r.address(u), Path: r.show(template, maxAddress), Seen: found, Comment: l.comment}, own: host == scope.Host(r.page.Hostname())}
			for i, name := range g.New {
				g.New[i] = r.show(name, maxFieldValue)
			}
			known[at] = g
			groups = append(groups, g)
		} else {
			g.Alike++
			g.Comment = g.Comment && l.comment
			for _, name := range found.New {
				if name = r.show(name, maxFieldValue); len(g.New) < maxNames && !slices.Contains(g.New, name) {
					g.New = append(g.New, name)
				}
			}
		}
		seen[full] = g
	}
	v.Assets, v.Count = len(static), len(groups)
	rank := func(g *group) int {
		at := 0
		switch {
		case g.Exchange != "" && len(g.New) == 0:
			at = 2
		case g.Exchange != "" || g.Hidden:
			at = 1
		}
		if !g.own {
			at += 3
		}
		return at
	}
	slices.SortStableFunc(groups, func(a, b *group) int { return rank(a) - rank(b) })
	for i, g := range groups {
		if g.Exchange == "" && !g.Hidden {
			v.Never++
		}
		if i < from || v.Next > 0 {
			continue
		}
		size := len(g.Address) + 30
		if g.Alike == 0 {
			g.Path = ""
		} else {
			size += len(g.Path) + 20
		}
		for _, name := range g.New {
			size += len(name) + 2
		}
		if budget -= size; budget < 0 && len(v.Shown) > 0 {
			v.Next = i
			continue
		}
		v.Shown = append(v.Shown, g.Link)
	}
	if from > 0 {
		return
	}
	for host, count := range outside {
		v.Outside = append(v.Outside, OutsideHost{host, count})
	}
	slices.SortFunc(v.Outside, func(a, b OutsideHost) int { return cmp.Or(b.Count-a.Count, strings.Compare(a.Host, b.Host)) })
	if more := len(v.Outside) - maxOutside; more > 0 {
		v.Outside, v.MoreOutside = v.Outside[:maxOutside], more
	}
}

// forms describes those of a page, and returns the room that they take.
func (r *linkReader) forms(v *Links, doc *document, budget int) (used int) {
	fields := make([][]control, len(doc.forms))
	var loose []control
	for _, c := range doc.controls {
		switch {
		case c.form >= 0:
			fields[c.form] = append(fields[c.form], c)
		case c.kind != kindMeta, edit.Credential{Kind: store.CredentialToken, Name: c.name}.Forgery():
			loose = append(loose, c)
		}
	}
	list := func(all []control) (shown []FormField, more int) {
		shown = []FormField{}
		for i, c := range all {
			if i == maxFields || i > 0 && used > budget {
				return shown, len(all) - i
			}
			f := FormField{Name: r.show(c.name, maxFieldValue), Kind: r.show(c.kind, maxFieldValue), Value: r.show(c.value, maxFieldValue), Unchecked: c.unchecked, Comment: c.comment && c.form < 0}
			used += len(f.Name) + len(f.Kind) + len(f.Value) + 6
			shown = append(shown, f)
		}
		return shown, 0
	}
	for i, f := range doc.forms {
		if i > 0 && used > budget {
			v.MoreForms = len(doc.forms) - i
			break
		}
		to, err := r.base.Parse(clean(f.action))
		if clean(f.action) == "" {
			to, err = r.page, nil // the page itself, whatever its base
		}
		if err != nil {
			v.Unread++
			continue
		}
		one := Form{Method: r.show(cmp.Or(f.method, "GET"), maxFieldValue), Address: r.address(to), Encoding: r.show(f.encoding, maxFieldValue), Comment: f.comment}
		if to.Scheme == "http" || to.Scheme == "https" {
			one.Seen, _ = r.seen(to, one.Method, "", nil)
			one.OutOfScope = r.refusal(scope.Host(to.Hostname())) != ""
		}
		used += len(one.Address) + 60
		one.Fields, one.MoreFields = list(fields[i])
		v.Forms = append(v.Forms, one)
	}
	if len(loose) > 0 {
		v.Loose, v.MoreLoose = list(loose)
	}
	return used
}
