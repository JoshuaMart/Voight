package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"

	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/jsonpath"
	"github.com/JoshuaMart/voight/internal/mask"
	"github.com/JoshuaMart/voight/internal/scope"
	"github.com/JoshuaMart/voight/internal/sitemap"
	"github.com/JoshuaMart/voight/internal/store"
)

// Anonymous is the name to replay a request without any authentication.
const Anonymous = "anonymous"

// An IdentityRequest makes an identity, or changes the one of this name: what it gives
// takes the place of what has the same name, and the rest stays.
type IdentityRequest struct {
	Name string `json:"name"`
	// Hosts are those that its secrets may go to, in the form of the scope. That of the
	// exchange by default.
	Hosts []string `json:"hosts,omitempty"`
	// From is an exchange where the account was signed in, and Take what to take of it,
	// so that nobody has to read a value: cookie.session, or cookie for all,
	// set-cookie.session, authorization, header.X-Api-Key, response-header.X-Token, and
	// for a token query.key, form.csrf, request-json.csrf, or json.access_token in the
	// response.
	From string   `json:"from,omitzero"`
	Take []string `json:"take,omitempty"`
	// Cookies and Tokens are written "name=value", and Headers "Name: value". A value may
	// name one of an exchange: "Authorization: Bearer {{e12.json.access_token}}".
	Cookies []string `json:"cookies,omitempty"`
	Headers []string `json:"headers,omitempty"`
	Tokens  []string `json:"tokens,omitempty"`
	// Remove forgets some, such as cookie.session, header.X-Api-Key or token.csrf.
	Remove []string `json:"remove,omitempty"`
}

// An Identity is an account of the target. No answer has its values.
type Identity struct {
	Name    string   `json:"name" mask:"-"`
	Hosts   []string `json:"hosts" mask:"-"`
	Cookies []string `json:"cookies,omitempty"`
	Headers []string `json:"headers,omitempty"`
	Tokens  []string `json:"tokens,omitempty"`
	// From are the exchanges that the values come from.
	From []string `json:"from,omitempty" mask:"-"`
	// Warnings say what may surprise.
	Warnings []string `json:"warnings,omitempty"`
}

var identityName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// reserved are the names that something else has in a request, a label, or an answer.
var reserved = []string{
	Anonymous, sitemap.Undeclared, "oob", "original", "secret", "cut", "header", "token", "hookd",
	mask.Cookie, mask.SetCookie, mask.Authorization, mask.ProxyAuthorization,
}

func checkIdentityName(name string) error {
	switch _, _, err := parseID(name); {
	case !identityName.MatchString(name):
		return invalid("%q cannot name an identity: use up to 32 lower case letters, digits, dashes and underscores, a letter first", name)
	case err == nil || slices.Contains(reserved, name):
		return invalid("%q cannot name an identity: it means something else", name)
	}
	return nil
}

// source matches the name of a value of an exchange in the definition of an identity.
var source = regexp.MustCompile(`\{\{(e[0-9]+)\.(set-cookie|cookie|authorization|proxy-authorization|header|response-header|request-json|json|form|query)(?:\.([^{}\r\n]+))?\}\}`)

// settingIdentity comes before the name of an identity in the settings, which only
// have the names of what it declares: they are for the history of the changes.
const settingIdentity = "identity "

// changeIdentities makes, changes and removes identities, all or none. settle changes
// the rest once they are known to be right.
func (v *reader) changeIdentities(ctx context.Context, actor string, requests []IdentityRequest, remove []string, settle func() error) error {
	if len(requests)+len(remove) == 0 {
		return settle()
	}
	v.identities.Lock() // one change after the other
	defer v.identities.Unlock()
	known, err := v.store.Identities(ctx)
	if err != nil {
		return wrap(err, "")
	}
	settings := map[string]any{}
	for _, name := range remove {
		i := slices.IndexFunc(known, func(i store.Identity) bool { return i.Name == name })
		if i < 0 {
			return invalid("no identity is named %q", name)
		}
		known = slices.Delete(known, i, i+1)
		settings[settingIdentity+name] = nil
	}
	var changed []store.Identity
	for _, r := range requests {
		if err := checkIdentityName(r.Name); err != nil {
			return err
		}
		if slices.ContainsFunc(changed, func(i store.Identity) bool { return i.Name == r.Name }) {
			return invalid("the identity %s is given twice", r.Name)
		}
		identity := store.Identity{Name: r.Name}
		if i := slices.IndexFunc(known, func(i store.Identity) bool { return i.Name == r.Name }); i >= 0 {
			identity = known[i]
		}
		if err := v.define(ctx, &identity, r); err != nil {
			return invalid("the identity %s: %s", r.Name, err)
		}
		changed = append(changed, identity)
		view := newIdentity(&identity)
		settings[settingIdentity+r.Name] = view
	}
	if err := settle(); err != nil {
		return err
	}
	return wrap(v.store.ChangeIdentities(actor, changed, remove, settings), "")
}

// define changes an identity as a request asks.
func (v *reader) define(ctx context.Context, identity *store.Identity, r IdentityRequest) error {
	hosts, before := identity.Hosts, identity.Hosts
	if r.Hosts != nil {
		given, err := scope.New(r.Hosts, nil)
		if err != nil {
			return err
		}
		hosts = given.Allowed
	}
	if (r.From == "") != (len(r.Take) == 0) {
		return errors.New(`"from" is an exchange, and "take" what to take of it: give both`)
	}
	if len(hosts) == 0 {
		// That of the exchanges that the values come from.
		if hosts = v.sourceHosts(ctx, r); len(hosts) == 0 {
			return errors.New("give the hosts that its secrets may go to")
		}
	}
	// An agent cannot read a secret, and must not make it leave for another site either.
	site := func(from string) error {
		if v.secrets == nil {
			return nil
		}
		for _, pattern := range hosts {
			if to := strings.TrimPrefix(pattern, "*."); siteOf(to) != siteOf(from) {
				return fmt.Errorf("its values come from %s, and an agent cannot let them go to %s, which is another site: the owner can", from, pattern)
			}
		}
		return nil
	}
	for _, host := range before {
		if !slices.Equal(before, hosts) {
			if err := site(strings.TrimPrefix(host, "*.")); err != nil {
				return err
			}
		}
	}
	identity.Hosts = hosts

	for _, name := range r.Remove {
		kind, part, _ := strings.Cut(name, ".")
		if kind == mask.Authorization && part == "" {
			kind, part = store.CredentialHeader, kind
		}
		count := len(identity.Credentials)
		identity.Credentials = slices.DeleteFunc(slices.Clone(identity.Credentials), func(c store.Credential) bool { return sameCredential(c, kind, part) })
		if len(identity.Credentials) == count {
			return fmt.Errorf("it has no %s", name)
		}
	}

	add := func(kind, name string, value []byte, from string) error {
		if err := checkCredential(kind, name, value); err != nil {
			return err
		}
		c := store.Credential{Kind: kind, Name: name, Value: value, Source: from}
		i := slices.IndexFunc(identity.Credentials, func(old store.Credential) bool { return sameCredential(old, kind, name) })
		identity.Credentials = slices.Clone(identity.Credentials)
		switch {
		case i < 0:
			identity.Credentials = append(identity.Credentials, c)
		case !bytes.Equal(identity.Credentials[i].Value, value) || from != "" && identity.Credentials[i].Source != from:
			identity.Credentials[i] = c
		}
		return nil
	}
	for _, part := range r.Take {
		if err := v.take(ctx, r.From, part, site, add); err != nil {
			return err
		}
	}
	for _, list := range []struct {
		kind, separator string
		values          []string
	}{{store.CredentialCookie, "=", r.Cookies}, {store.CredentialHeader, ":", r.Headers}, {store.CredentialToken, "=", r.Tokens}} {
		for _, text := range list.values {
			name, value, found := strings.Cut(text, list.separator)
			if !found {
				return fmt.Errorf("a %s is written name%svalue", list.kind, list.separator)
			}
			if list.kind != store.CredentialToken {
				name, value = strings.TrimSpace(name), strings.TrimSpace(value)
			}
			filled, from, err := v.fillSource(ctx, value, site)
			if err != nil {
				return fmt.Errorf("%s %s: %w", list.kind, name, err)
			}
			if err := add(list.kind, name, filled, from); err != nil {
				return err
			}
		}
	}
	if len(identity.Credentials) == 0 {
		return errors.New("it has no cookie, no header and no token: remove it instead, or give some")
	}
	return nil
}

func sameCredential(c store.Credential, kind, name string) bool {
	return c.Kind == kind && (c.Name == name || kind == store.CredentialHeader && strings.EqualFold(c.Name, name))
}

func checkCredential(kind, name string, value []byte) error {
	what := kind + " " + name
	switch {
	case name == "" || strings.ContainsAny(name, "{}\r\n"):
		return fmt.Errorf("a %s has a name, without braces nor line breaks", kind)
	case len(value) == 0:
		return fmt.Errorf("the %s is empty, and an empty value authenticates nobody", what)
	case kind != store.CredentialToken && bytes.ContainsAny(value, "\r\n\x00"):
		return fmt.Errorf("the %s has a line break", what)
	case kind == store.CredentialCookie && (bytes.IndexByte(value, ';') >= 0 || strings.ContainsAny(name, "=; \t")):
		return fmt.Errorf("the %s has a character that ends a cookie", what)
	case kind == store.CredentialHeader && slices.ContainsFunc([]string{"cookie", "set-cookie", "host", "content-length", "transfer-encoding"}, func(n string) bool { return strings.EqualFold(n, name) }):
		return fmt.Errorf("the header %s does not go in an identity: give cookies as cookies", name)
	case kind == store.CredentialHeader && strings.ContainsAny(name, ": \t"):
		return fmt.Errorf("%q is not the name of a header", name)
	}
	return nil
}

// sourceHosts are those of the exchanges that a request names.
func (v *reader) sourceHosts(ctx context.Context, r IdentityRequest) (hosts []string) {
	owners := []string{r.From}
	for _, text := range slices.Concat(r.Cookies, r.Headers, r.Tokens) {
		for _, found := range source.FindAllStringSubmatch(text, -1) {
			owners = append(owners, found[1])
		}
	}
	for _, owner := range owners {
		id, err := parseExchangeID(owner)
		if err != nil {
			continue
		}
		if e, err := v.store.Exchange(ctx, id); err == nil && !slices.Contains(hosts, e.Host) {
			hosts = append(hosts, e.Host)
		}
	}
	return hosts
}

// siteOf is the domain that a host was registered under, or the host itself.
func siteOf(host string) string {
	if _, err := netip.ParseAddr(host); err == nil {
		return host
	}
	if site, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return site
	}
	return host
}

// take adds a part of an exchange to an identity.
func (v *reader) take(ctx context.Context, owner, part string, site func(string) error, add func(kind, name string, value []byte, from string) error) error {
	id, err := parseExchangeID(owner)
	if err != nil {
		return err
	}
	kind, name, _ := strings.Cut(part, ".")
	value, err := v.sourceValue(ctx, id, kind, name, site)
	if err != nil {
		return err
	}
	from := exchangeID(id)
	switch kind {
	case mask.Cookie, mask.SetCookie:
		if name != "" {
			return add(store.CredentialCookie, name, value, from)
		}
		for pair := range strings.SplitSeq(string(value), ";") {
			name, value, _ := strings.Cut(strings.TrimSpace(pair), "=")
			if value == "" {
				continue // it authenticates nobody
			}
			if err := add(store.CredentialCookie, strings.TrimSpace(name), []byte(value), from); err != nil {
				return err
			}
		}
		return nil
	case mask.Authorization, mask.ProxyAuthorization:
		return add(store.CredentialHeader, kind, value, from)
	case "header", "response-header":
		return add(store.CredentialHeader, name, value, from)
	case "json", "request-json":
		steps, err := jsonpath.Parse(name)
		if err != nil || len(steps) == 0 {
			return fmt.Errorf("%q is not the path of a value", name)
		}
		if last := steps[len(steps)-1]; last.Index < 0 {
			name = last.Name
		}
	}
	return add(store.CredentialToken, name, value, from)
}

// fillSource puts in a value those of exchanges that it names. from is the last one.
func (v *reader) fillSource(ctx context.Context, text string, site func(string) error) (value []byte, from string, err error) {
	if v.secrets != nil {
		if label := mask.Label.FindString(text); label != "" {
			return nil, "", fmt.Errorf("%s stands for a value that you cannot read: name the exchange that has it, with from and take", label)
		}
	}
	at := 0
	for _, found := range source.FindAllStringSubmatchIndex(text, -1) {
		id, err := parseExchangeID(text[found[2]:found[3]])
		if err != nil {
			return nil, "", err
		}
		name := ""
		if found[6] >= 0 {
			name = text[found[6]:found[7]]
		}
		part, err := v.sourceValue(ctx, id, text[found[4]:found[5]], name, site)
		if err != nil {
			return nil, "", err
		}
		value = append(append(value, text[at:found[0]]...), part...)
		at, from = found[1], exchangeID(id)
	}
	if value = append(value, text[at:]...); bytes.Contains(value, []byte("{{")) && from == "" {
		return nil, "", errors.New("a value of an exchange is named as {{e12.cookie.session}}, {{e12.header.X-Api-Key}} or {{e12.json.access_token}}")
	}
	return value, from, nil
}

// sourceValue returns a value of an exchange for an identity. It has more kinds than a
// name in a request, since what an identity declares is masked from then on.
func (v *reader) sourceValue(ctx context.Context, id int64, kind, name string, site func(string) error) ([]byte, error) {
	switch kind {
	case mask.Cookie, mask.SetCookie, mask.Authorization, mask.ProxyAuthorization, store.CredentialHeader:
		if kind == store.CredentialHeader && name == "" {
			return nil, errors.New("give the name of the header, as in header.X-Api-Key")
		}
		return v.exchangeSecret(ctx, id, kind, name, site)
	case "response-header", "json", "request-json", "form", "query":
	default:
		return nil, fmt.Errorf("%q is not a part of an exchange such as cookie.session, set-cookie.session, authorization, header.X-Api-Key, response-header.X-Token, query.key, form.csrf, request-json.csrf or json.access_token", kind)
	}
	if name == "" {
		return nil, fmt.Errorf("say which one, as in %s.name", kind)
	}
	e, err := v.store.Exchange(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%s does not exist in this project", exchangeID(id))
	}
	if err != nil {
		return nil, err
	}
	if err := site(e.Host); err != nil {
		return nil, err
	}
	where := fmt.Sprintf("%s of %s", kind, exchangeID(id))
	var m *message
	if kind == "json" || kind == "response-header" {
		responses, err := v.store.Responses(ctx, id)
		if err != nil {
			return nil, err
		}
		if m = final(responses); m == nil {
			return nil, fmt.Errorf("%s has no response", exchangeID(id))
		}
	} else {
		stored, err := v.store.Request(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%s has no request", exchangeID(id))
		}
		if err != nil {
			return nil, err
		}
		m = newRequest(parseRequest(stored.Bytes, stored.Listing), stored)
	}
	var values [][]byte
	switch kind {
	case "response-header":
		for _, h := range m.Lookup(name) {
			values = append(values, h.Value.Bytes)
		}
	case "json", "request-json":
		content, _, _ := m.content()
		steps, err := jsonpath.Parse(name)
		if err != nil {
			return nil, err
		}
		places, err := jsonpath.Find(content, steps)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		for _, p := range places {
			value := content[p.Start:p.End]
			if value[0] == '{' || value[0] == '[' {
				return nil, fmt.Errorf("the %s at %s is not a string", where, name)
			}
			if value[0] == '"' {
				value = jsonText(value)
			}
			values = append(values, value)
		}
	default:
		for _, f := range edit.Fields(m.record, m.listed()) {
			if f.Part == kind && f.Name == name {
				if value := f.Value; kind == "query" || !strings.HasPrefix(strings.ToLower(contentType(m)), "multipart/") {
					values = append(values, []byte(unescape(string(value))))
				} else {
					values = append(values, value)
				}
			}
		}
	}
	values = slices.CompactFunc(values, bytes.Equal)
	switch len(values) {
	case 0:
		return nil, fmt.Errorf("nothing is named %q in the %s", name, where)
	case 1:
		return bytes.Clone(values[0]), nil
	}
	return nil, fmt.Errorf("%d values are named %q in the %s", len(values), name, where)
}

func newIdentity(i *store.Identity) Identity {
	v := Identity{Name: i.Name, Hosts: i.Hosts}
	for _, c := range i.Credentials {
		switch c.Kind {
		case store.CredentialCookie:
			v.Cookies = append(v.Cookies, c.Name)
		case store.CredentialHeader:
			v.Headers = append(v.Headers, c.Name)
		default:
			v.Tokens = append(v.Tokens, c.Name)
		}
		if c.Source != "" && !slices.Contains(v.From, c.Source) {
			v.From = append(v.From, c.Source)
		}
	}
	return v
}

// listIdentities describes them, with what may surprise.
func (p *project) listIdentities(ctx context.Context) ([]Identity, error) {
	stored, err := p.store.Identities(ctx)
	if err != nil {
		return nil, err
	}
	var all []Identity
	for i := range stored {
		v := newIdentity(&stored[i])
		for _, c := range stored[i].Credentials {
			if len(c.Value) < mask.MinLength {
				v.Warnings = append(v.Warnings, fmt.Sprintf("the value of the %s %s has less than %d bytes: it is not masked", c.Kind, c.Name, mask.MinLength))
			}
			for _, other := range stored[:i] {
				if slices.ContainsFunc(other.Credentials, func(o store.Credential) bool { return bytes.Equal(o.Value, c.Value) }) {
					v.Warnings = append(v.Warnings, fmt.Sprintf("the %s %s has the same value as one of %s: its label has the name of that one", c.Kind, c.Name, other.Name))
				}
			}
		}
		all = append(all, v)
	}
	return all, nil
}

// An Applied says what a replay as another account changed in the request.
type Applied struct {
	Name string `json:"name" mask:"-"`
	edit.Authentication
	// Same is true when the request had the values of this identity already.
	Same bool `json:"same,omitzero"`
	// Doubt is why the session of the identity seems to be over, or empty.
	Doubt string `json:"doubt,omitzero"`
	// Renewed are the cookies of the identity that the response gives another value. The
	// identity keeps the old one.
	Renewed []string `json:"renewed,omitempty"`
}

// apply makes a recorded request the one of an identity, or of nobody. The values are
// not there yet: their names are, with a mark that nothing recorded has.
func (v *reader) apply(ctx context.Context, stored *store.Request, host, name, mark string) ([]byte, *Applied, error) {
	all, err := v.store.Identities(ctx)
	if err != nil {
		return nil, nil, wrap(err, "")
	}
	credentials := func(i *store.Identity) (list []edit.Credential) {
		for _, c := range i.Credentials {
			list = append(list, edit.Credential{Kind: c.Kind, Name: c.Name})
		}
		return list
	}
	var own, known []edit.Credential
	var names []string
	found := name == Anonymous
	for i := range all {
		names = append(names, all[i].Name)
		if err := belongs(&all[i], host); all[i].Name == name {
			if err != nil {
				return nil, nil, invalid("not sent: %s", err)
			}
			own, found = credentials(&all[i]), true
		} else if err == nil {
			known = append(known, credentials(&all[i])...)
		}
	}
	if !found {
		return nil, nil, invalid("not sent: no identity is named %q, there are %q: make one with configure", name, names)
	}
	request, report, err := edit.Authenticate(stored.Bytes, stored.Listing, known, own, mark, name)
	if err != nil {
		return nil, nil, invalid("not sent: the authentication cannot be changed: %s", err)
	}
	applied := &Applied{Name: name, Authentication: *report}
	if name != Anonymous {
		filled, _, _, err := v.filler(ctx, host, plan{literal: true, mark: mark}).text(request)
		if err != nil {
			return nil, nil, err
		}
		applied.Same = bytes.Equal(filled, stored.Bytes)
	}
	return request, applied, nil
}

var signIn = regexp.MustCompile(`(?i)log-?in|sign-?in|sso|oauth|/auth|session`)

// judge looks for the end of a session in the answer to an identity.
func (v *reader) judge(ctx context.Context, applied *Applied, exchange int64) error {
	if applied == nil || applied.Name == Anonymous {
		return nil
	}
	responses, err := v.store.Responses(ctx, exchange)
	if err != nil {
		return err
	}
	resp := final(responses)
	if resp == nil {
		return nil
	}
	status := parseResponse(resp.head(), resp.listed(), "HEAD").Status
	if status == 401 {
		applied.Doubt = "the status is 401"
	}
	if locations := resp.Lookup("Location"); status >= 300 && status < 400 && len(locations) > 0 && signIn.Match(locations[0].Value.Bytes) {
		applied.Doubt = "it is redirected to a page that seems to sign in"
	}
	identities, err := v.store.Identities(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(identities, func(i store.Identity) bool { return i.Name == applied.Name })
	if i < 0 {
		return nil
	}
	for _, h := range resp.Lookup(mask.SetCookie) {
		pair, attributes, _ := strings.Cut(h.Value.String(), ";")
		name, value, _ := strings.Cut(pair, "=")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		for _, c := range identities[i].Credentials {
			if c.Kind != store.CredentialCookie || c.Name != name || value == string(c.Value) {
				continue
			}
			if value == "" || strings.EqualFold(value, "deleted") || strings.Contains(strings.ToLower(strings.ReplaceAll(attributes, " ", "")), "max-age=0") {
				applied.Doubt = "it removes the cookie " + name
			} else if !slices.Contains(applied.Renewed, name) {
				applied.Renewed = append(applied.Renewed, name)
				v.secrets.Own(applied.Name, store.CredentialCookie, name, value)
			}
		}
	}
	return nil
}
