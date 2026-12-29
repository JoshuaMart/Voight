package service

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"net/netip"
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
	// Never how many of them nobody requested.
	Shown []Link `json:"shown"`
	Count int    `json:"count"`
	Never int    `json:"never"`
	// Code are the likely addresses that the scripts have as texts. They come after the
	// links: Next, what to give as from to read on, counts both.
	Code      []Link `json:"code,omitempty"`
	CodeCount int    `json:"code_count,omitzero"`
	CodeNever int    `json:"code_never,omitzero"`
	Next      int    `json:"next,omitzero"`
	// Assets counts the images, the styles and the fonts, which are not listed.
	Assets int `json:"assets,omitzero"`
	// Outside are the hosts out of scope, which are only counted, but for the inner ones.
	Outside     []OutsideHost `json:"outside,omitempty"`
	MoreOutside int           `json:"more_outside,omitzero"`
	// Stopped is why nothing goes to the host of the page for now, although it is in scope.
	Stopped string `json:"stopped,omitzero"`
	// Unread counts the addresses that cannot be read, and Left those that are too many.
	// CodeLeft is true when a script has too many texts.
	Unread int `json:"unread,omitzero"`
	// Mistaken are links that lack their http:// or their mailto:, such as www.example.com. A
	// browser requests them from the host of the page. MoreMistaken is how many are not there.
	Mistaken     []string `json:"mistaken,omitempty"`
	MoreMistaken int      `json:"more_mistaken,omitzero"`
	Left         int      `json:"left,omitzero"`
	CodeLeft     bool     `json:"code_left,omitzero"`
	// Problem says why the page may not be whole.
	Problem string `json:"problem,omitzero"`
}

// A Link is an address of a page. In one of a script, "..." stands for what the script puts
// before or after it, and Method is that of the call that has it, if one does.
type Link struct {
	Method  string `json:"method,omitzero"`
	Address string `json:"address"`
	// Alike is how many other addresses of the page have the same Path, such as /users/{id}.
	Alike int    `json:"alike,omitzero"`
	Path  string `json:"path,omitzero"`
	Seen
	// Comment is true when only comments of the page have it.
	Comment bool `json:"comment,omitzero"`
	// Inner is true for one of a machine that only the server reaches, such as localhost. It
	// is often a route of the program itself: what Seen says is of its path on the host of
	// the page.
	Inner bool `json:"inner,omitzero"`
}

// Seen is what the history has of an address.
type Seen struct {
	// Exchange is one of its route, or empty when nobody requested it.
	Exchange string `json:"exchange,omitzero" mask:"-"`
	// Methods are the other ones that were, when this one was not.
	Methods []string `json:"methods,omitempty"`
	// New are the parameters that no request of the route had.
	New []string `json:"new,omitempty"`
	// Gone is true when that route only ever answered that nothing is there.
	Gone bool `json:"gone,omitzero"`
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
	// Alike is how many other forms go to the same place with the same fields. Their values
	// may be others.
	Alike int `json:"alike,omitzero"`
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
	maxMistaken   = 5
)

// assets are the files that only change how a page looks.
var assets = []string{
	".css", ".png", ".jpg", ".jpeg", ".gif", ".svg", ".ico", ".webp", ".avif", ".bmp", ".woff", ".woff2", ".ttf", ".otf", ".eot",
}

// links reads the addresses and the forms of a page, or the addresses of a script or a text. What the reader may not see is
// masked before anything is taken from the page.
func (p *reader) links(ctx context.Context, e store.Exchange, m *message, from, length int) (*Links, error) {
	if m == nil {
		return nil, invalid("%s has no response", exchangeID(e.ID))
	}
	content, _, problem := p.body(m)
	kind := strings.ToLower(contentType(m))
	as := textKindOf(kind, e.Path)
	if as == noLinks && kind == "x-unknown" && strings.HasPrefix(strings.TrimSpace(string(content[:min(len(content), 512)])), "<") {
		as = isHTML
	}
	if as == noLinks {
		return nil, invalid("%s is no page: only HTML, JavaScript, JSON, XML and Markdown have links to list, and this is %s. Look for its addresses with a text to find", exchangeID(e.ID), kind)
	}
	view, _, err := p.routes(ctx)
	if err != nil {
		return nil, err
	}
	if !m.Complete && problem == "" {
		problem = "the response is not complete"
	}
	r := newLinkReader(p, view)
	doc := r.open(e, content, as)
	v := &Links{Origin: r.page.Scheme + "://" + r.page.Host, Shown: []Link{}, Problem: problem, Stopped: p.stopReason(e.Host)}
	left := length
	if from == 0 {
		left -= r.forms(v, doc, length/2)
	}
	r.addresses(v, doc)
	r.code(v, doc)
	r.show(v, from, left)
	return v, nil
}

func newLinkReader(p *reader, view *sitemap.View) *linkReader {
	return &linkReader{
		reader: p, view: view, calls: map[*sitemap.Route][]call{}, find: view.Finder(valueWord), known: map[string]int{}, refused: map[string]int{}, elsewhere: map[string]int{}, others: map[groupKey]*group{}, seenApart: map[string]bool{},
		links: map[groupKey]*group{}, texts: map[groupKey]*group{}, seenLinks: map[string]*group{}, seenTexts: map[string]bool{}, static: map[string]bool{},
	}
}

// open reads the page or the script of an exchange. What is taken from it next is
// resolved from there.
func (r *linkReader) open(e store.Exchange, content []byte, as textKind) *document {
	doc := readLinks(r.hide(content), as)
	r.by = exchangeID(e.ID)
	r.page = &url.URL{Scheme: e.Scheme, Host: hostPort(e.Scheme, e.Host, e.Port), Path: "/"}
	if own, err := url.Parse(string(r.hide(r.text([]byte(e.Path), false)))); err == nil {
		r.page = r.page.ResolveReference(own)
		r.page.Scheme, r.page.Host = e.Scheme, hostPort(e.Scheme, e.Host, e.Port) // of the connection
	}
	r.base = r.page
	if doc.base != "" {
		if base, err := r.page.Parse(clean(doc.base)); err == nil {
			r.base = base
		}
	}
	return doc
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
	find       func(origin sitemap.Origin, target string, loose bool) []*sitemap.Route
	page, base *url.URL
	labels     []string // the ones that hide a secret in the page
	known      map[string]int

	all, inCode []*group
	refused     map[string]int
	// links and texts are the groups of all and inCode, and what follows the addresses
	// that were seen, so that several pages may be read one after the other.
	links, texts map[groupKey]*group
	seenLinks    map[string]*group
	seenTexts    map[string]bool
	static       map[string]bool
	view         *sitemap.View
	calls        map[*sitemap.Route][]call // the last ones of some routes
	// bases are the variables that hold an address in what was read last. Before a script is
	// read, given are those of a page that has it.
	bases, given map[string]string
	names        map[string]string // those that hold a part of an address, in what is read
	by           string            // the exchange that is read
	// wanted keeps the addresses of some hosts, or of all when it is nil. The others in
	// scope are counted in elsewhere.
	wanted    func(host string) bool
	elsewhere map[string]int
	// apart are the programs of the hosts of elsewhere.
	apart     []*group
	others    map[groupKey]*group
	seenApart map[string]bool
	// mistaken are the links that lack their scheme, and moreMistaken those past maxMistaken.
	mistaken     []string
	moreMistaken map[string]bool
}

// inner reports whether an address out of scope is one that only the server reaches, with a
// path that is worth a look on the host of the page.
func (r *linkReader) inner(host, target, query string) bool {
	if target == "/" && query == "" || !r.outside(host) {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()
	}
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal")
}

// aside keeps a program of a host that is only counted, since the host of the page may have
// the same: a test server and the real one often do.
func (r *linkReader) aside(origin sitemap.Origin, target, query string, l Link, script bool) {
	extension := strings.ToLower(path.Ext(target))
	if r.wanted == nil || r.outside(origin.Host) || r.seenApart[l.Method+" "+l.Address] || len(r.seenApart) == maxAddresses ||
		query == "" && !program.MatchString(target) || isAsset(target) || extension == ".js" || extension == ".mjs" {
		return
	}
	r.seenApart[l.Method+" "+l.Address] = true
	var template string
	l.Seen, template = r.seen(origin, target, cmp.Or(l.Method, "GET"), queryNames(query), false)
	l.Path = r.written(strings.ReplaceAll(template, valueWord, "..."), maxAddress)
	r.grouped(r.others, &r.apart, groupKey{l.Method, origin, template}, l, false).script = script
}

// passed reports whether the addresses of a host are left out, and counts them.
func (r *linkReader) passed(host string) bool {
	switch {
	case r.outside(host):
		r.refused[r.written(host, maxAddress)]++
	case r.wanted != nil && !r.wanted(host):
		r.elsewhere[r.written(host, maxAddress)]++
	default:
		return false
	}
	return true
}

// A group is the addresses of one template, shown as one.
type group struct {
	Link
	own bool // on the host of the page
	by  string
	// path is the one of the first address, and query the first address that has one.
	path, query string
	// completed is true for an address that a script puts together from two known parts.
	completed bool
	// script is true for a program of another host that a script names.
	script bool
}

type groupKey struct {
	method   string
	origin   sitemap.Origin
	template string
}

// A label has characters that end an address or a part of it: a word takes its place while
// the address is read.
const (
	labelStart = "voight0hidden"
	labelEnd   = "z"
	// valueWord takes the place of what a script puts in an address.
	valueWord = "voight0value"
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

// written puts the labels back, and cuts what is too long.
func (r *linkReader) written(text string, most int) string {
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
	return r.written(shown.String(), maxAddress)
}

func originOf(u *url.URL) sitemap.Origin {
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		port = defaultPort(u.Scheme)
	}
	return sitemap.Origin{Scheme: u.Scheme, Host: scope.Host(u.Hostname()), Port: port}
}

func pathOf(u *url.URL) string { return cmp.Or(u.EscapedPath(), "/") }

// seen says what the history has of a request, whatever its method when it is not known.
// names are the parameters of its query, and loose is true when what comes before the path
// is not known.
func (r *linkReader) seen(origin sitemap.Origin, target, method string, names []string, loose bool) (s Seen, template string) {
	template = sitemap.Shape(target).String()
	if len(r.labels) > 0 && strings.Contains(target, labelStart) {
		return Seen{Hidden: true}, template
	}
	var route *sitemap.Route
	for _, one := range r.find(origin, target, loose) {
		if one.Method == method || method == "" && (route == nil || one.Method == "GET") {
			route = one
		} else if !slices.Contains(s.Methods, one.Method) {
			s.Methods = append(s.Methods, one.Method)
		}
		if !loose {
			template = one.Template.String()
		}
	}
	if route == nil {
		return s, template
	}
	s.Exchange, s.Methods, s.Gone = exchangeID(route.Example), nil, route.Gone()
	for _, name := range names {
		known := slices.ContainsFunc(route.Params, func(p *sitemap.Tried) bool { return p.Part == "query" && unescape(p.Name) == name })
		if !known && !slices.Contains(s.New, name) {
			s.New = append(s.New, name)
		}
	}
	return s, template
}

// queryNames returns the first names of a query, in their order.
func queryNames(query string) (names []string) {
	for pair := range strings.SplitSeq(query, "&") {
		name, _, _ := strings.Cut(pair, "=")
		if len(names) == maxNames {
			break
		}
		if name = unescape(name); name != "" && !strings.Contains(name, valueWord) && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// grouped gives an address to the group of its template, which it makes at the first one.
func (r *linkReader) grouped(known map[groupKey]*group, into *[]*group, at groupKey, l Link, own bool) *group {
	for i, name := range l.New {
		l.New[i] = r.written(name, maxFieldValue)
	}
	g := known[at]
	if g == nil {
		g = &group{Link: l, own: own, by: r.by}
		known[at] = g
		*into = append(*into, g)
		return g
	}
	g.Alike++
	g.Comment = g.Comment && l.Comment
	for _, name := range l.New {
		if len(g.New) < maxNames && !slices.Contains(g.New, name) {
			g.New = append(g.New, name)
		}
	}
	return g
}

func (r *linkReader) addresses(v *Links, doc *document) {
	seen, static := r.seenLinks, r.static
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
		inner := r.inner(host, pathOf(u), u.RawQuery)
		if !inner && r.passed(host) {
			r.aside(originOf(u), pathOf(u), u.RawQuery, Link{Address: r.address(u), Comment: l.comment}, false)
			continue
		}
		if hostAlone.MatchString(address) {
			if r.mistake(r.written(address, maxFieldValue)); r.wanted != nil {
				continue
			}
		}
		full := u.Scheme + "://" + u.Host + pathOf(u) + "?" + u.RawQuery
		if g := seen[full]; g != nil {
			g.Comment = g.Comment && l.comment
			continue
		}
		if isAsset(u.Path) {
			static[full] = true
			continue
		}
		origin := originOf(u)
		asked := origin
		if inner {
			asked = originOf(r.page)
		}
		found, template := r.seen(asked, pathOf(u), "GET", queryNames(u.RawQuery), false)
		if secure := (sitemap.Origin{Scheme: "https", Host: origin.Host, Port: 443}); r.wanted != nil && !inner && found.Exchange == "" && origin.Scheme == "http" && origin.Port == 80 {
			// An old link to what was requested since in HTTPS.
			if other, same := r.seen(secure, pathOf(u), "GET", queryNames(u.RawQuery), false); other.Exchange != "" {
				found, template, origin = other, same, secure
			}
		}
		g := r.grouped(r.links, &r.all, groupKey{"", origin, template},
			Link{Address: r.address(u), Path: r.written(template, maxAddress), Seen: found, Comment: l.comment, Inner: inner}, inner || host == scope.Host(r.page.Hostname()))
		if seen[full] = g; g.path == "" {
			g.path = u.Path
		}
		if g.query == "" && u.RawQuery != "" {
			g.query = r.address(u)
		}
	}
	v.Assets = len(static)
}

// hostAlone is a link that starts with the name of a host, or an address of mail.
var hostAlone = regexp.MustCompile(`(?i)^(?:www\.[a-z0-9-]+(?:\.[a-z0-9-]+)+(?:[/?#:]|$)|[a-z0-9._%+-]+@[a-z0-9-]+(?:\.[a-z0-9-]+)+$)`)

// mistake keeps a link that lacks its scheme.
func (r *linkReader) mistake(address string) {
	if slices.Contains(r.mistaken, address) {
		return
	}
	if len(r.mistaken) < maxMistaken {
		r.mistaken = append(r.mistaken, address)
	} else if !r.moreMistaken[address] && len(r.moreMistaken) < maxAddresses {
		if r.moreMistaken == nil {
			r.moreMistaken = map[string]bool{}
		}
		r.moreMistaken[address] = true
	}
}

func isAsset(name string) bool { return slices.Contains(assets, strings.ToLower(path.Ext(name))) }

// code finds the addresses that scripts and data have as texts. One that is relative, or that comes
// after a value, is compared with the end of the routes: its start is not known.
func (r *linkReader) code(v *Links, doc *document) {
	seen := r.seenTexts
	var added []addition
	r.bases, r.names = map[string]string{}, map[string]string{}
	for name, address := range r.given {
		r.bases[name], r.names[name] = address, address
	}
	all := [][]mention{doc.texts}
	v.CodeLeft = v.CodeLeft || doc.left
	for _, script := range doc.scripts {
		read := readScript(script.code, script.handler)
		v.CodeLeft = v.CodeLeft || read.left
		added, all = append(added, read.added...), append(all, read.found)
		for to, from := range map[*map[string]string]map[string]string{&r.bases: read.bases, &r.names: read.names} {
			for name, address := range from {
				if former, known := (*to)[name]; address == "" && known && former != "" {
					(*to)[name] = ""
				} else {
					keepBase(*to, name, address)
				}
			}
		}
	}
	for _, found := range all { // once all the variables are known
		for _, m := range found {
			m = r.lead(m)
			text := clean(m.text)
			shown, host := strings.ReplaceAll(text, aValue, "..."), scope.Host(r.page.Hostname())
			target, query, _ := strings.Cut(inserted.ReplaceAllString(text, valueWord), "?")
			target, _, _ = strings.Cut(target, "#")
			query, _, _ = strings.Cut(query, "#")
			if m.before && !strings.HasPrefix(shown, "...") {
				shown = "..." + shown
			}
			if m.after && !strings.HasSuffix(shown, "...") {
				shown += "..."
			}
			origin, loose, inner := originOf(r.page), m.before, false
			asked := origin
			switch {
			case strings.HasPrefix(target, "/") && !strings.HasPrefix(target, "//"):
			case strings.Contains(target, "//"):
				u, err := r.page.Parse(target)
				if err != nil {
					v.Unread++
					continue
				}
				host = scope.Host(u.Hostname())
				origin, target = originOf(u), pathOf(u)
				if inner = r.inner(host, target, query); !inner && r.passed(host) {
					r.aside(origin, target, query, Link{Method: m.method, Address: r.written(shown, maxAddress)}, true)
					continue
				}
				if !inner {
					asked = origin
				}
			default:
				for strings.HasPrefix(target, "./") || strings.HasPrefix(target, "../") {
					_, target, _ = strings.Cut(target, "/")
				}
				target, loose = "/"+target, true
			}
			if isAsset(target) {
				if key := cmp.Or(r.resolved(m, text), shown); len(r.static) < maxAddresses {
					r.static[key] = true
				}
				continue
			}
			if target == "/" && query == "" {
				continue
			}
			if m.after && query == "" && strings.ContainsRune("/-_.", rune(target[len(target)-1])) {
				target += valueWord // the end of the path
			}
			if seen[m.method+" "+shown] {
				continue
			}
			if len(seen) == maxAddresses {
				v.CodeLeft = true
				break
			}
			seen[m.method+" "+shown] = true
			state, template := r.seen(asked, target, m.method, queryNames(query), loose)
			at := groupKey{m.method, origin, template}
			if loose {
				at.template = "..." + template
			}
			r.grouped(r.texts, &r.inCode, at, Link{
				Method: m.method, Address: r.written(shown, maxAddress), Path: r.written(strings.ReplaceAll(template, valueWord, "..."), maxAddress), Seen: state, Inner: inner,
			}, inner || host == scope.Host(r.page.Hostname()))
		}
	}
	v.Assets = len(r.static)
	r.additions(v, added)
}

// resolved is where a text of a script leads from the page, written as in seenLinks, or is
// empty when a part of it is not known.
func (r *linkReader) resolved(m mention, text string) string {
	if m.before || m.after || strings.Contains(text, "${") {
		return ""
	}
	u, err := r.base.Parse(text)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host + pathOf(u) + "?" + u.RawQuery
}

// lead puts what the variables before a text hold in front of it, from the last one to the
// first that is not known.
func (r *linkReader) lead(m mention) mention {
	if !m.before || m.lead == "" {
		return m
	}
	names := strings.Split(m.lead, "+")
	for i, name := range slices.Backward(names) {
		part := r.names[name]
		if part == "" || len(part)+len(m.text) > maxJoined {
			return m
		}
		m.text = part + m.text
		m.before = i > 0 && !strings.Contains(part, "//")
		if at := inserted.FindStringIndex(m.text); at != nil && at[0] == 0 {
			m.text, m.before = m.text[at[1]:], true // `${origin}/api` + "/users"
			break
		}
		if !m.before {
			break
		}
	}
	return m
}

// show puts in an answer the groups that it has room for, the links first.
func (r *linkReader) show(v *Links, from, budget int) {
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
		if at *= 2; g.Method == "" {
			at++ // no call has it: it may be anything
		}
		return at
	}
	shown := 0
	list := func(groups []*group, start int) (some []Link, never int) {
		slices.SortStableFunc(groups, func(a, b *group) int { return rank(a) - rank(b) })
		for i, g := range groups {
			if g.Exchange == "" && !g.Hidden {
				never++
			}
			if start+i < from || v.Next > 0 {
				continue
			}
			size := len(g.Method) + len(g.Address) + 30
			if g.Alike == 0 {
				g.Path = ""
			} else {
				size += len(g.Path) + 20
			}
			for _, name := range g.New {
				size += len(name) + 2
			}
			if budget -= size; budget < 0 && shown > 0 {
				v.Next = start + i
				continue
			}
			shown++
			some = append(some, g.Link)
		}
		return some, never
	}
	v.Count, v.CodeCount = len(r.all), len(r.inCode)
	links, never := list(r.all, 0)
	v.Shown, v.Never = append(v.Shown, links...), never
	v.Code, v.CodeNever = list(r.inCode, len(r.all))
	if from > 0 {
		return
	}
	v.Outside, v.MoreOutside = hostsOf(r.refused)
	v.Mistaken, v.MoreMistaken = r.mistaken, len(r.moreMistaken)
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
			f := FormField{Name: r.written(c.name, maxFieldValue), Kind: r.written(c.kind, maxFieldValue), Value: r.written(c.value, maxFieldValue), Unchecked: c.unchecked, Comment: c.comment && c.form < 0}
			used += len(f.Name) + len(f.Kind) + len(f.Value) + 6
			shown = append(shown, f)
		}
		return shown, 0
	}
	known := map[string]int{} // the forms shown, by what makes them alike
	for i, f := range doc.forms {
		key := fmt.Sprintf("%q %q %q %t", f.method, clean(f.action), f.encoding, f.comment)
		for _, c := range fields[i] {
			key += fmt.Sprintf(" %q %q", c.name, c.kind)
		}
		if at, there := known[key]; there {
			v.Forms[at].Alike++
			continue
		}
		if len(v.Forms) > 0 && used > budget {
			v.MoreForms++
			continue
		}
		to, err := r.base.Parse(clean(f.action))
		if clean(f.action) == "" {
			to, err = r.page, nil // the page itself, whatever its base
		}
		if err != nil {
			v.Unread++
			continue
		}
		one := Form{Method: r.written(cmp.Or(f.method, "GET"), maxFieldValue), Address: r.address(to), Encoding: r.written(f.encoding, maxFieldValue), Comment: f.comment}
		if to.Scheme == "http" || to.Scheme == "https" {
			var names []string // a browser puts them in the query
			if strings.EqualFold(one.Method, "GET") {
				for _, c := range fields[i] {
					names = append(names, c.name)
				}
			}
			one.Seen, _ = r.seen(originOf(to), pathOf(to), one.Method, names, false)
			for i, name := range one.New {
				one.New[i] = r.written(name, maxFieldValue)
			}
			one.OutOfScope = r.outside(scope.Host(to.Hostname()))
		}
		used += len(one.Address) + 60
		one.Fields, one.MoreFields = list(fields[i])
		known[key] = len(v.Forms)
		v.Forms = append(v.Forms, one)
	}
	if len(loose) > 0 {
		v.Loose, v.MoreLoose = list(loose)
	}
	return used
}
