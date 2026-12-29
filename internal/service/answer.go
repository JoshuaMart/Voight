package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"encoding/json/v2"

	"github.com/JoshuaMart/voight/internal/store"
)

// An Answer is an exchange just made, with the start of its response.
type Answer struct {
	Exchange
	Span *Span `json:"span,omitzero"`
	// RequestNotices are the anomalies of what was sent, ResponseNotices those of
	// what came back.
	RequestNotices  []Notice `json:"request_notices,omitempty"`
	ResponseNotices []Notice `json:"response_notices,omitempty"`
	Body            *Excerpt `json:"body,omitzero"`
	// Empty is true when the response could have a body, and has none.
	Empty bool `json:"empty,omitzero"`
	// Twin is an exchange that got the same page for another path.
	Twin *Twin `json:"twin,omitzero"`
	// Like is an earlier page that starts like this one, when Body goes on from there.
	Like *Like `json:"like,omitzero"`
	// Location is where a redirection leads: it is never followed. SetCookies are
	// the names of the cookies that the response sets.
	Location   string   `json:"location,omitzero"`
	SetCookies []string `json:"set_cookies,omitempty"`
	// Headers are those of the response that tell what serves it, as "Name: value". A
	// replay has none: its comparison gives those that changed.
	Headers []string `json:"headers,omitempty"`
	// Secrets are the names replaced by their values in what was sent, such as
	// {{e412.cookie}}. RequestBodySize is then the real one, to check a length.
	Secrets         []string `json:"secrets,omitempty"`
	RequestBodySize int64    `json:"request_body_size,omitzero"`
	// Hooks are those whose addresses are in the request, and MoreHooks how many are
	// left out.
	Hooks     []Hook `json:"hooks,omitempty"`
	MoreHooks int    `json:"more_hooks,omitzero"`
	// Reflections are the places, out of the excerpt, where a value sent comes
	// back.
	Reflections []Reflection `json:"reflections,omitempty"`
	// ReflectionsCut says what Reflections lacks, if anything.
	ReflectionsCut string `json:"reflections_cut,omitzero"`
}

// A Twin is an earlier exchange of the same server that got the same bytes: with a success,
// for another path, or with an error of the server, which it may have ready.
type Twin struct {
	ID   string `json:"id" mask:"-"`
	Path string `json:"path"`
	// Any is true when one page may be the answer to any path. It is not for an image, for
	// two files with their own dates, for a folder and its index, or for the same query.
	Any bool `json:"any,omitzero"`
}

// Like is an earlier page of the same server that starts with the same bytes, up to Until in
// the content of the body.
type Like struct {
	ID    string `json:"id" mask:"-"`
	Until int    `json:"until"`
}

// A Reflection is a value of the request found in the body of the response. The
// first ones come with what is around them.
type Reflection struct {
	Value  string `json:"value"`
	Offset int    `json:"offset"` // in the content of the body
	// Chance is why it may be of the page itself, and not what was sent: "a common word". It
	// has no Around then.
	Chance string `json:"chance,omitzero"`
	Around *Bytes `json:"around,omitzero"`
}

const (
	// answerBudget is what the bodies of an answer may take, about 500 tokens.
	answerBudget = 1600
	// minExcerpt is what each body gets however many there are.
	minExcerpt = 160
	// maxDetailed bounds the exchanges of an answer that come with their body.
	maxDetailed = 20
	// maxReflections bounds those of an answer, and maxAround those shown with
	// what is around them.
	maxReflections = 20
	maxAround      = 3
	// maxHooksShown bounds the hooks that come with an exchange.
	maxHooksShown = 10
	// maxValues bounds the values looked for in a page.
	maxValues = 200
)

func (v *reader) leftoverExcerpt(l *store.Leftover, from, length int) *Excerpt {
	data, _ := v.leftover(l)
	e := excerpt(data, from, length)
	if kept := int64(len(l.Bytes)); l.Size > kept {
		e.Problem = fmt.Sprintf("only the first %d of %d bytes were kept", kept, l.Size)
	}
	return e
}

// detail adds the notices and a part of the body: all of it when it is short, else
// from an offset.
func (p *reader) detail(ctx context.Context, a *Answer, id int64, budget, from int) error {
	a.Reflections, a.ReflectionsCut, a.Headers, a.Twin, a.Like = nil, "", nil, nil, nil
	responses, err := p.store.Responses(ctx, id)
	if err != nil {
		return err
	}
	resp := final(responses)
	req, err := p.request(ctx, id, resp)
	if err == nil {
		a.RequestNotices = p.notices(req)
		var replaced bool
		if a.Secrets, replaced, err = p.named(ctx, id); err != nil {
			return err
		}
		if a.Hooks, a.MoreHooks, err = p.hooksOf(ctx, store.HookFilter{Exchange: id}); err != nil {
			return err
		}
		if replaced {
			a.RequestBodySize = req.size - int64(len(req.head()))
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if resp == nil {
		return nil
	}
	a.ResponseNotices = p.notices(resp)
	if locations := resp.Lookup("Location"); len(locations) > 0 {
		to := string(p.text(locations[0].Value.Bytes, false))
		if a.Location = to; len(to) > maxLocation {
			a.Location = fmt.Sprintf("%s...(%d more bytes)", strings.ToValidUTF8(to[:maxLocation], ""), len(to)-maxLocation)
		}
	}
	for _, h := range resp.Lookup("Set-Cookie") {
		name, _, _ := strings.Cut(h.Value.String(), "=")
		if name = strings.TrimSpace(name); len(a.SetCookies) < maxSetCookies && !slices.Contains(a.SetCookies, name) {
			a.SetCookies = append(a.SetCookies, string(p.text([]byte(name), false)))
		}
	}
	if a.Base == "" {
		for _, name := range tellingHeaders {
			if found := resp.Lookup(name); len(found) > 0 {
				a.Headers = append(a.Headers, name+": "+within(string(p.text(found[0].Value.Bytes, false)), maxHeaderShown))
			}
		}
	}
	content, encoding, problem := p.body(resp)
	if len(content) == 0 {
		a.Empty = problem == "" && resp.Complete && a.Status != 204 && a.Status != 304 && a.Method != "HEAD"
		return nil
	}
	if a.Twin, err = p.twin(ctx, a, id, responses); err != nil {
		return err
	}
	if from == 0 && a.Base == "" && a.Twin == nil && len(content) > budget {
		if a.Like, err = p.like(ctx, a, id, content, budget); err != nil {
			return err
		}
		if a.Like != nil {
			from = a.Like.Until
		}
	}
	if from > len(content)-budget {
		from = max(0, len(content)-budget) // nothing is gained by showing less
	}
	for from > 0 && !utf8.RuneStart(content[from]) {
		from--
	}
	a.Body = excerpt(content, from, budget)
	a.Body.Encoding, a.Body.Problem, a.Body.Wire = encoding, problem, resp.onWire(encoding)
	if req != nil && a.Body.Binary == "" && a.Body.Length() < len(content) {
		a.Reflections, a.ReflectionsCut = reflections(p.sentValues(req), content, from, from+a.Body.Length())
	}
	return nil
}

// minTwin is the size from which two equal bodies mean something: many short ones are the
// same, such as "[]".
const minTwin = 100

// twin looks for the page of an exchange among the earlier ones of its server.
func (p *reader) twin(ctx context.Context, a *Answer, id int64, responses []store.Response) (*Twin, error) {
	last := &responses[len(responses)-1]
	if last.Interim || last.Blob == 0 || last.BodySize < minTwin {
		return nil, nil
	}
	found, err := p.store.SamePage(ctx, id, last.Blob)
	if err != nil || found == nil {
		return nil, err
	}
	t := &Twin{ID: exchangeID(found.ID), Path: within(string(p.text([]byte(found.Path), false)), maxHeaderShown)}
	if a.Status > 299 || strings.HasPrefix(a.Type, "image/") || samePlace(found.Path, a.Path) {
		return t, nil
	}
	others, err := p.store.Responses(ctx, found.ID)
	if err != nil {
		return nil, err
	}
	other, mine := final(others), final(responses)
	t.Any = other != nil && mine != nil && !slices.ContainsFunc([]string{"ETag", "Last-Modified"}, func(name string) bool {
		one, two := other.Lookup(name), mine.Lookup(name)
		return len(one) > 0 && len(two) > 0 && one[0].Value.String() != two[0].Value.String()
	})
	return t, nil
}

// samePlace reports whether two targets have the same page for a plain reason: they are a
// folder and its index, or two programs that got the same query.
func samePlace(a, b string) bool {
	one, first, _ := strings.Cut(a, "?")
	two, second, _ := strings.Cut(b, "?")
	folder := func(target string) string {
		at := strings.LastIndexByte(target, '/') + 1
		if name := strings.ToLower(target[at:]); strings.HasPrefix(name, "index.") || strings.HasPrefix(name, "default.") {
			return target[:at]
		}
		return target
	}
	return first != "" && first == second || folder(one) == folder(two)
}

const (
	// pagesLike is how many of the last pages of a server are compared with a new one.
	pagesLike = 3
	// maxLike bounds the pages that are.
	maxLike = 1 << 20
)

// like finds the page, among the last ones of the server, that starts like this one for
// more than what an answer shows: the pages of a site have the same menu. It reads what the
// reader may see.
func (p *reader) like(ctx context.Context, a *Answer, id int64, content []byte, budget int) (*Like, error) {
	if !strings.Contains(a.Type, "html") || a.Status < 200 || a.Status > 299 || len(content) > maxLike {
		return nil, nil
	}
	last, err := p.store.Search(ctx, store.Filter{Host: a.Host, Type: "html", Status: []store.Range{{Min: 200, Max: 299}}, Size: &store.Range{Min: int64(budget), Max: maxLike}, Before: id}, pagesLike)
	if err != nil {
		return nil, err
	}
	var best *Like
	for _, e := range last {
		if e.Port != a.Port || e.Scheme != a.Scheme {
			continue
		}
		responses, err := p.store.Responses(ctx, e.ID)
		if err != nil {
			return nil, err
		}
		resp := final(responses)
		if resp == nil {
			continue
		}
		other, _, _ := p.body(resp)
		same := 0
		for same < len(content) && same < len(other) && content[same] == other[same] {
			same++
		}
		if same == len(content) { // the same page: its start is worth more than nothing
			return nil, nil
		}
		// From the start of the line, or of the element, where they part.
		at := bytes.LastIndexAny(content[max(0, same-groupExcerpt):same], "\n>")
		if at >= 0 {
			same = max(0, same-groupExcerpt) + at + 1
		}
		if same > budget && (best == nil || same > best.Until) {
			best = &Like{ID: exchangeID(e.ID), Until: same}
		}
	}
	return best, nil
}

const (
	maxLocation    = 400
	maxSetCookies  = 20
	maxHeaderShown = 120
)

// tellingHeaders are those that say what a target is, and whom it lets in. The type, the
// redirection and the cookies are given apart.
var tellingHeaders = []string{
	"Server", "Via", "X-Powered-By", "X-AspNet-Version", "X-AspNetMvc-Version", "X-Generator", "WWW-Authenticate", "Allow",
	"Access-Control-Allow-Origin", "Access-Control-Allow-Credentials", "Content-Security-Policy",
}

// reflections finds the values that the part shown does not have, once each. cut
// says what is left out.
func reflections(values []string, content []byte, start, end int) (all []Reflection, cut string) {
	const around = 40
	var problems []string
	if n := len(values) - maxValues; n > 0 {
		problems = append(problems, fmt.Sprintf("%d of the values sent were not looked for", n))
		values = values[:maxValues]
	}
	more, detailed := 0, 0
	for _, value := range values {
		if bytes.Contains(content[start:end], []byte(value)) {
			continue
		}
		at := bytes.Index(content, []byte(value))
		if at < 0 {
			continue
		}
		if len(all) == maxReflections {
			more++
			continue
		}
		r := Reflection{Value: value, Offset: at}
		if at, r.Chance = notByChance(value, content, at); r.Chance == "" && detailed < maxAround {
			r.Offset = at
			detailed++
			end := min(at+len(value), at+4*around)
			part := NewBytes(content[max(at-around, 0):min(end+around, len(content))])
			r.Around = &part
		}
		all = append(all, r)
	}
	if more > 0 {
		problems = append(problems, fmt.Sprintf("%d more values are reflected", more))
	}
	return all, strings.Join(problems, "; ")
}

// commonWords are values that any script or data has.
var commonWords = []string{"true", "false", "null", "none", "undefined"}

// notByChance returns the first place of a value, from at, that is not only the name of an
// element, or why the value may be of the page itself.
func notByChance(value string, content []byte, at int) (int, string) {
	if slices.Contains(commonWords, strings.ToLower(value)) {
		return at, "a common word"
	}
	if !plainWord.MatchString(value) {
		return at, ""
	}
	for from := at; ; {
		if !tagBefore.Match(content[max(0, from-maxPrefix):from]) {
			return from, ""
		}
		next := bytes.Index(content[from+len(value):], []byte(value))
		if next < 0 {
			return at, "the name of an element"
		}
		from += len(value) + next
	}
}

// maxPrefix is what is read before a name to find that of its namespace.
const maxPrefix = 40

var (
	plainWord = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]*$`)
	tagBefore = regexp.MustCompile(`</?(?:[A-Za-z_][\w.-]*:)?$`)
)

// minReflected is the length from which a value found in a page means something.
const minReflected = 4

// sentValues returns the values of the query, the cookies, and the form or the
// JSON object of a request, as given and decoded: a page shows one or the other.
//
// For an agent, a secret is its label, in the request as in the page.
func (v *reader) sentValues(m *message) []string {
	req := parseRequest(v.head(m), m.listed())

	var values []string
	add := func(value string) {
		if len(value) >= minReflected && !slices.Contains(values, value) {
			values = append(values, value)
		}
	}
	form := func(fields string) {
		for field := range strings.SplitSeq(fields, "&") {
			_, value, _ := strings.Cut(field, "=")
			add(value)
			add(unescape(value))
		}
	}
	path := req.Target.String()
	if line, _, _ := bytes.Cut(req.Raw, []byte("\n")); !m.listed() {
		path = ""
		if parts := strings.Fields(string(line)); len(parts) > 1 {
			path = parts[1]
		}
	}
	if _, query, found := strings.Cut(path, "?"); found {
		form(query)
	}
	for _, h := range req.Lookup("Cookie") {
		for cookie := range strings.SplitSeq(h.Value.String(), ";") {
			_, value, _ := strings.Cut(cookie, "=")
			add(value)
			add(unescape(value))
		}
	}
	body, _, _ := v.body(m)
	if len(body) > answerBudget*10 {
		return values // an upload, not parameters
	}
	var fields map[string]any
	if json.Unmarshal(body, &fields) == nil {
		names := make([]string, 0, len(fields))
		for name := range fields {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			if value, ok := fields[name].(string); ok {
				add(value)
			}
		}
	} else if isText(body) {
		form(string(body))
	}
	return values
}

// unescape decodes %41 and +, and leaves what is malformed.
func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '+':
			b.WriteByte(' ')
		case s[i] == '%' && i+2 < len(s):
			if n, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(n))
				i += 2
				continue
			}
			fallthrough
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}
