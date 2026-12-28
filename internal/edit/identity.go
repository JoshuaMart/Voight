package edit

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/JoshuaMart/voight/engine"
)

// A Credential is what authenticates an account: a cookie, a header, or a token, which
// is a parameter of the query or of the body.
type Credential struct {
	Kind string // "cookie", "header" or "token"
	Name string
}

// The kinds of a [Credential].
const (
	Cookie = "cookie"
	Header = "header"
	Token  = "token"
)

func (c Credential) is(kind, name string) bool {
	return c.Kind == kind && (c.Name == name || kind == Header && strings.EqualFold(c.Name, name))
}

// An Authentication says what became of a request that another account sends.
type Authentication struct {
	// Removed and Added name what was taken out and put in, such as "cookie session".
	Removed []string `json:"removed"`
	Added   []string `json:"added"`
	// Cookies are the names of those that stayed.
	Cookies []string `json:"cookies,omitempty"`
	// Suspects are what stayed although its name is that of a session or of a key, and
	// CSRF what looks like a token against forged requests, which is bound to a session.
	// They stayed too.
	Suspects []string `json:"suspects,omitempty"`
	CSRF     []string `json:"csrf,omitempty"`
	// Unread is why the tokens were not looked for in the body, or empty.
	Unread string `json:"unread,omitzero"`
}

var (
	csrfName    = regexp.MustCompile(`(?i)csrf|xsrf|authenticity_?token|requestverificationtoken|forgery`)
	sessionName = regexp.MustCompile(`(?i)sess|^s?sid$|[._-]sid$|auth|token|jwt|api[_-]?key|secret|remember|credential|^connect\.sid`)
)

// analytics are the cookies that measure an audience: their names, and what their vendor
// writes in them. Both have to match. A session taken for one of these would make its
// requests anonymous, and hide that nobody tried a route without an account.
var analytics = []struct{ name, value *regexp.Regexp }{
	{regexp.MustCompile(`^_(?:ga|gid)$`), regexp.MustCompile(`^GA1\.[0-9-]+\.[0-9]+\.[0-9]+$`)},
	{regexp.MustCompile(`^_ga_[A-Z0-9]+$`), regexp.MustCompile(`^GS[12]\.[0-9-]+\.[0-9a-z$.]+$`)},
	{regexp.MustCompile(`^_parsely_session$`), regexp.MustCompile(`^(?:\{|%7B)(?:"|%22)sid(?:"|%22)`)},
	{regexp.MustCompile(`^_parsely_visitor$`), regexp.MustCompile(`^(?:\{|%7B)(?:"|%22)id(?:"|%22)`)},
}

// Analytics reports whether a cookie only measures an audience.
func Analytics(name string, value []byte) bool {
	for _, a := range analytics {
		if a.name.MatchString(name) {
			return a.value.Match(value)
		}
	}
	return false
}

// Suspect reports whether the name of a field is that of a session or of a key, so that
// it may authenticate somebody. That of a token against forged requests does not, nor a
// cookie that measures an audience.
func (f *Field) Suspect() bool {
	pseudo := f.Part == partHeader && strings.HasPrefix(f.Name, ":") // :authority is the host
	return sessionName.MatchString(f.Name) && !csrfName.MatchString(f.Name) && !pseudo && !strings.HasPrefix(strings.ToLower(f.Name), "sec-") &&
		!(f.Part == partCookie && Analytics(f.Name, f.Value))
}

// Suspect is [Field.Suspect] for the place of a credential.
func (c Credential) Suspect() bool { return (&Field{Part: c.Kind, Name: c.Name}).Suspect() }

// Forgery reports whether the name is that of a token against forged requests, which
// anybody gets, signed in or not.
func (c Credential) Forgery() bool { return csrfName.MatchString(c.Name) }

// Holds reports whether a field is a place for a credential.
func (f *Field) Holds(c Credential) bool {
	switch f.Part {
	case partCookie:
		return c.is(Cookie, f.Name)
	case partHeader:
		return c.is(Header, f.Name)
	case partQuery, partForm, partJSON:
		return c.Kind == Token && tokenNamed(*f, c.Name)
	}
	return false
}

// Authenticate makes a request the one of another account. known are the credentials
// that any account of the host has: they leave the request, and so does Authorization.
// own are those of the account, none for an anonymous request: their names, with a mark,
// take the place of what was removed. The rest stays.
func Authenticate(raw []byte, listing bool, known, own []Credential, mark, owner string) ([]byte, *Authentication, error) {
	a := &account{
		draft: draft{raw: raw, listing: listing}, known: append(slices.Clone(known), own...), own: own, mark: mark, owner: owner,
		report: &Authentication{Removed: []string{}, Added: []string{}},
	}
	for _, step := range []func(*request) error{a.cookies, a.headers} {
		r := a.parse()
		if err := step(r); err != nil {
			return nil, nil, err
		}
		if err := a.save(r); err != nil {
			return nil, nil, err
		}
	}
	if err := a.tokens(); err != nil {
		return nil, nil, err
	}
	for _, name := range a.report.Removed {
		if csrfName.MatchString(name) && !slices.Contains(a.report.Added, name) {
			a.report.CSRF = append(a.report.CSRF, name)
		}
	}
	for _, f := range Fields(a.raw, listing) {
		if bytes.Contains(f.Value, []byte("{{~"+mark)) {
			continue
		}
		if f.Part == partCookie {
			a.report.Cookies = append(a.report.Cookies, f.Name)
		}
		switch name := f.String(); {
		case f.Name == "" || slices.Contains(a.report.CSRF, name) || slices.Contains(a.report.Suspects, name):
		case csrfName.MatchString(f.Name):
			a.report.CSRF = append(a.report.CSRF, name)
		case f.Suspect():
			a.report.Suspects = append(a.report.Suspects, name)
		}
	}
	return a.raw, a.report, nil
}

type account struct {
	draft
	known, own  []Credential
	mark, owner string
	report      *Authentication
}

func (a *account) knows(kind, name string) bool {
	return slices.ContainsFunc(a.known, func(c Credential) bool { return c.is(kind, name) })
}

// take returns the credentials of the account with a name, once.
func (a *account) take(kind string, of func(Credential) bool) (taken []Credential) {
	a.own = slices.DeleteFunc(slices.Clone(a.own), func(c Credential) bool {
		if c.Kind != kind || !of(c) {
			return false
		}
		taken = append(taken, c)
		return true
	})
	for _, c := range taken {
		a.report.Added = append(a.report.Added, kind+" "+c.Name)
	}
	return taken
}

func (a *account) removed(kind, name string) {
	if name = kind + " " + name; !slices.Contains(a.report.Removed, name) {
		a.report.Removed = append(a.report.Removed, name)
	}
}

func (a *account) value(c Credential, encoding string) string {
	kind := c.Kind
	if kind == Header && strings.EqualFold(c.Name, "Authorization") {
		return marked(a.mark, encoding, a.owner+".authorization")
	}
	return marked(a.mark, encoding, a.owner+"."+kind+"."+c.Name)
}

func (a *account) cookies(r *request) error {
	headers := r.Lookup("Cookie")
	any := func(Credential) bool { return true }
	pairs := func(all []Credential) (list [][]byte) {
		for _, c := range all {
			list = append(list, []byte(" "+c.Name+"="+a.value(c, "")))
		}
		return list
	}
	first := -1 // the header where the first one was
	for i, h := range headers {
		if slices.ContainsFunc(cookiesOf(h.Value.Bytes), func(c cookie) bool { return !c.empty() && a.knows(Cookie, c.name) }) {
			first = i
			break
		}
	}
	for i, h := range headers {
		var kept [][]byte
		changed := false
		for _, old := range cookiesOf(h.Value.Bytes) {
			if old.empty() || !a.knows(Cookie, old.name) {
				kept = append(kept, h.Value.Bytes[old.from:old.to])
				continue
			}
			changed = true
			a.removed(Cookie, old.name)
			// The one of the same name first, so that the order is the same.
			kept = append(kept, pairs(a.take(Cookie, func(c Credential) bool { return c.Name == old.name }))...)
			if i == first {
				first = -1
				// Those that the request does not have come with the first one removed.
				kept = append(kept, pairs(a.take(Cookie, func(c Credential) bool { return !a.has(headers, c.Name) }))...)
			}
		}
		if changed {
			r.putCookies(h, bytes.TrimLeft(bytes.Join(kept, []byte(";")), " "), true)
		}
	}
	rest := bytes.TrimLeft(bytes.Join(pairs(a.take(Cookie, any)), []byte(";")), " ")
	switch {
	case len(rest) == 0:
	case len(headers) == 0:
		a.addHeader(r, "Cookie", string(rest), false)
	default:
		r.appendCookies(headers[len(headers)-1], string(rest))
	}
	return nil
}

func (a *account) has(headers []engine.Header, name string) bool {
	return slices.ContainsFunc(headers, func(h engine.Header) bool {
		return slices.ContainsFunc(cookiesOf(h.Value.Bytes), func(c cookie) bool { return !c.empty() && c.name == name })
	})
}

func (a *account) headers(r *request) error {
	var places []engine.Header
	for _, h := range r.Headers {
		if name := h.Name.String(); strings.EqualFold(name, "Authorization") || a.knows(Header, name) {
			places = append(places, h)
			a.removed(Header, name)
		}
	}
	free := places[:0:0]
	put := func(h engine.Header, c Credential) {
		if value := []byte(a.value(c, "")); len(h.Separator.Bytes) == 0 { // a line without a colon
			r.patch.Replace(h.Value, append([]byte(": "), value...))
		} else {
			r.patch.Replace(h.Value, value)
		}
	}
	for _, h := range places {
		if same := a.take(Header, func(c Credential) bool { return strings.EqualFold(c.Name, h.Name.String()) }); len(same) > 0 {
			put(h, same[0])
			continue
		}
		free = append(free, h)
	}
	others := a.take(Header, func(Credential) bool { return true })
	for i, h := range free {
		if i >= len(others) {
			r.patch.Replace(h.Line, nil)
			continue
		}
		name := others[i].Name
		if a.listing {
			name = strings.ToLower(name)
		}
		r.patch.Replace(h.Name, []byte(name))
		put(h, others[i])
	}
	for _, c := range others[min(len(free), len(others)):] {
		a.addHeader(r, c.Name, a.value(c, ""), false)
	}
	return nil
}

// tokens replaces the parameters that a token names, wherever they are. One that the
// request does not have is not added: nothing says where it would go.
func (a *account) tokens() error {
	names := []string{}
	for _, c := range a.known {
		if c.Kind == Token && !slices.Contains(names, c.Name) {
			names = append(names, c.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	r := a.parse()
	if _, err := r.content(); err != nil {
		a.report.Unread = err.Error()
	}
	fields := Fields(a.raw, a.listing)
	for _, name := range names {
		c := Credential{Kind: Token, Name: name}
		owned := slices.ContainsFunc(a.own, func(o Credential) bool { return o.is(Token, name) })
		// Backwards: what is removed from an array moves what follows.
		for _, f := range slices.Backward(fields) {
			if f.Part != partQuery && f.Part != partForm && f.Part != partJSON || !tokenNamed(f, name) {
				continue
			}
			field := Field{Part: f.Part, Name: f.Name}
			e := Edit{Op: opRemove, Part: f.Part, Name: f.Name, All: true}
			if owned {
				e.Op, e.Raw = opSet, true
				encoding := "u"
				if r := a.parse(); f.Part == partJSON {
					encoding = "j"
				} else if content, err := r.content(); f.Part == partForm && err == nil && r.kind(content) == kindMultipart {
					encoding = ""
				}
				text := a.value(c, encoding)
				if f.Part == partJSON {
					text = `"` + text + `"`
				}
				value, err := json.Marshal(text)
				if err != nil {
					return err
				}
				e.Value = value
			}
			if err := a.apply(e); err != nil {
				if gone := errors.Unwrap(err); gone != nil {
					err = gone
				}
				// A name given twice was changed the first time.
				if !slices.Contains(a.report.Removed, field.String()) {
					return err
				}
				continue
			}
			if !slices.Contains(a.report.Removed, field.String()) {
				a.report.Removed = append(a.report.Removed, field.String())
				if owned {
					a.report.Added = append(a.report.Added, field.String())
				}
			}
		}
	}
	return nil
}

// tokenNamed tells whether a field has the name of a token: that of the parameter, the
// path in a JSON body, or its last member.
func tokenNamed(f Field, name string) bool {
	if f.Name == name {
		return true
	}
	return f.Part == partJSON && (strings.HasSuffix(f.Name, "."+name) || strings.HasSuffix(f.Name, `["`+name+`"]`))
}
