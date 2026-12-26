package proxy

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/decode"
	"github.com/JoshuaMart/voight/internal/scope"
)

// A Rule changes one thing in the requests or the responses that go through the
// proxy.
type Rule struct {
	ID string `json:"id,omitzero" mask:"-"`
	// On is "request" or "response".
	On string `json:"on" mask:"-"`
	// Part is "line" for the start line, "header", or "body" for the body without
	// its chunks and its compression.
	Part string `json:"part" mask:"-"`
	// Action is "replace", "add" or "remove".
	Action string `json:"action" mask:"-"`
	// Name is that of the headers concerned, whatever its case.
	Name string `json:"name,omitzero"`
	// Find is the text to replace or remove. Every occurrence is. For a header, no
	// text stands for the whole value, or for the whole header to remove.
	Find string `json:"find,omitzero"`
	// Regexp makes Find a regular expression, whose groups are $1, $2 in With.
	Regexp bool `json:"regexp,omitzero"`
	// With is the text to put or add.
	With string `json:"with,omitzero"`
	If   When   `json:"if,omitzero"`
}

// When is what a message must be for a rule to apply. Its fields add up, and
// those absent accept all. They look at the message as it came, before any rule.
type When struct {
	Host   string `json:"host,omitzero"` // exact, or *.lab.test for its subdomains
	Method string `json:"method,omitzero"`
	Path   string `json:"path,omitzero"`   // a part of it, that of the request for a response
	Status string `json:"status,omitzero"` // 403 or 4xx, for a response
	Type   string `json:"type,omitzero"`   // a part of the content type
}

const (
	onRequest  = "request"
	onResponse = "response"

	partLine   = "line"
	partHeader = "header"
	partBody   = "body"

	actionReplace = "replace"
	actionAdd     = "add"
	actionRemove  = "remove"
)

// maxRuleBody is the largest body that a rule reads, as on the wire, and
// maxRuleContent the same once decompressed.
const (
	maxRuleBody    = 10 << 20
	maxRuleContent = 32 << 20
)

// A compiled rule is ready to apply.
type compiled struct {
	Rule
	find *regexp.Regexp // nil for the whole value
	with []byte
}

// A Ruleset is a list of rules, applied in this order.
type Ruleset struct{ rules []compiled }

// Compile checks rules and prepares them. It returns them in their usual form.
func Compile(rules []Rule) (*Ruleset, []Rule, error) {
	set := &Ruleset{}
	var all []Rule
	for _, r := range rules {
		c, err := r.compile()
		if err != nil {
			if r.ID != "" {
				err = fmt.Errorf("%s: %w", r.ID, err)
			}
			return nil, nil, err
		}
		set.rules, all = append(set.rules, c), append(all, c.Rule)
	}
	return set, all, nil
}

func (r Rule) compile() (compiled, error) {
	c := compiled{Rule: r, with: []byte(r.With)}
	switch {
	case r.On != onRequest && r.On != onResponse:
		return c, errors.New(`"on" is "request" or "response"`)
	case r.Part != partLine && r.Part != partHeader && r.Part != partBody:
		return c, errors.New(`"part" is "line", "header" or "body"`)
	case r.Action != actionReplace && r.Action != actionAdd && r.Action != actionRemove:
		return c, errors.New(`"action" is "replace", "add" or "remove"`)
	case r.Part == partHeader && r.Name == "":
		return c, errors.New(`a rule on a header needs its "name"`)
	case r.Part != partHeader && r.Name != "":
		return c, errors.New(`only a rule on a header has a "name"`)
	case r.Action == actionAdd && (r.Find != "" || r.Regexp):
		return c, errors.New(`nothing is looked for to add: give "with" alone, or replace`)
	case r.Action == actionAdd && r.Part == partLine:
		return c, errors.New("nothing is added to the start line: replace a part of it")
	case r.Action == actionAdd && r.Part == partBody && r.With == "":
		return c, errors.New(`give in "with" what to add`)
	case r.Action == actionRemove && r.With != "":
		return c, errors.New(`nothing takes the place of what is removed: give "find" alone, or replace`)
	case r.Action != actionAdd && r.Part != partHeader && r.Find == "":
		return c, errors.New(`give in "find" the text to look for`)
	case r.Regexp && r.Find == "":
		return c, errors.New(`a regular expression goes in "find"`)
	case r.On == onRequest && r.If.Status != "":
		return c, errors.New("a request has no status")
	}
	if r.Find != "" {
		pattern := r.Find
		if !r.Regexp {
			pattern = regexp.QuoteMeta(pattern)
			c.with = bytes.ReplaceAll(c.with, []byte("$"), []byte("$$"))
		}
		var err error
		if c.find, err = regexp.Compile(pattern); err != nil {
			return c, err
		}
	}
	if r.If.Host != "" {
		hosts, err := scope.New([]string{r.If.Host}, nil)
		if err != nil {
			return c, err
		}
		c.If.Host = hosts.Allowed[0]
	}
	if s := strings.ToLower(r.If.Status); s != "" {
		if n, err := strconv.Atoi(strings.Replace(s, "xx", "00", 1)); len(s) != 3 || err != nil || n < 100 {
			return c, fmt.Errorf("%q is not a status: give 403 or 4xx", r.If.Status)
		}
		c.If.Status = s
	}
	return c, nil
}

// asked is what the conditions know of the request of an exchange.
type asked struct{ host, method, path string }

// matching returns the rules that apply to a message, those on its body apart.
func (s *Ruleset) matching(on string, to asked, m *engine.Message, status int) (head, body []compiled) {
	if s == nil {
		return nil, nil
	}
	for _, r := range s.rules {
		if r.On != on || !r.If.accepts(to, m, status) {
			continue
		}
		if r.Part == partBody {
			body = append(body, r)
		} else {
			head = append(head, r)
		}
	}
	return head, body
}

func (w *When) accepts(to asked, m *engine.Message, status int) bool {
	switch {
	case w.Host != "" && !scope.Match(w.Host, to.host),
		w.Method != "" && !strings.EqualFold(w.Method, to.method),
		!strings.Contains(to.path, w.Path):
		return false
	}
	if w.Status != "" {
		s := strconv.Itoa(status)
		if s != w.Status && (!strings.HasSuffix(w.Status, "xx") || s[0] != w.Status[0] || len(s) != 3) {
			return false
		}
	}
	return w.Type == "" || strings.Contains(contentType(m), strings.ToLower(w.Type))
}

func contentType(m *engine.Message) string {
	if types := m.Lookup("Content-Type"); len(types) > 0 {
		return strings.ToLower(types[0].Value.String())
	}
	return ""
}

func (r *compiled) replace(text []byte) []byte {
	if r.find == nil {
		return []byte(r.With)
	}
	return r.find.ReplaceAll(text, r.with)
}

// noteChanged and noteFailed are what the history keeps of a rule.
func (r *compiled) noteChanged() string { return fmt.Sprintf("%s changed the %s", r.ID, r.On) }

// failedOn tells the second from the first.
const failedOn = " failed on the "

func (r *compiled) noteFailed(err error) string {
	return fmt.Sprintf("%s%s%s, which passed without it: %s", r.ID, failedOn, r.On, err)
}

// allFailed is noteFailed for rules that fail together.
func allFailed(rules []compiled, err error) (notes []string) {
	for i := range rules {
		notes = append(notes, rules[i].noteFailed(err))
	}
	return notes
}

// endless tells why a body cannot be waited for, or nil when nothing says so.
func endless(m *engine.Message) error {
	if strings.HasPrefix(contentType(m), "text/event-stream") {
		return errors.New("a stream of events has no end")
	}
	return nil
}

// rewrite applies rules to a message of HTTP/1.1, those on its body first. data starts
// with its head, of headSize bytes. The body is whole, or problem says why it is not
// and the rules on it fail. The result starts with a head of outHead bytes.
func rewrite(first, body []compiled, data []byte, headSize int, method string, problem error) (out []byte, outHead int, bodyChanged bool, notes []string) {
	out, outHead = data, headSize
	switch {
	case problem != nil:
		notes = allFailed(body, problem)
	case len(body) > 0:
		if out, notes = applyBody(body, data, method, false); !bytes.Equal(out, data) {
			outHead, bodyChanged = headSizeOf(body[0].On, out, method), true
		}
	}
	head, more := applyHead(first, out[:outHead], false)
	if !bytes.Equal(head, out[:outHead]) {
		out, outHead = append(slices.Clip(head), out[outHead:]...), len(head)
	}
	return out, outHead, bodyChanged, append(notes, more...)
}

// headSizeOf is the size of the head of a whole message.
func headSizeOf(on string, raw []byte, method string) int {
	return len(raw) - len(wholeMessage(on, raw, method).Body.Bytes)
}

// wholeMessage reads a message of HTTP/1.1. method is that of the request, for a
// response.
func wholeMessage(on string, raw []byte, method string) *engine.Message {
	if on == onRequest {
		req, _ := engine.ParseRequest(raw)
		return &req.Message
	}
	resp, _ := engine.ParseResponse(raw, method)
	return &resp.Message
}

// applyHead applies rules to a head, each to what the one before left. It returns
// the head as given when none changed it. That of a message in HTTP/2 is a listing.
func applyHead(rules []compiled, head []byte, listed bool) (changed []byte, notes []string) {
	for i := range rules {
		r := &rules[i]
		after, err := r.applyHead(head, listed)
		if err != nil {
			notes = append(notes, r.noteFailed(err))
		} else if !bytes.Equal(after, head) {
			head, notes = after, append(notes, r.noteChanged())
		}
	}
	return head, notes
}

func (r *compiled) applyHead(head []byte, listed bool) ([]byte, error) {
	var m *engine.Message
	var line engine.Part
	if listed {
		m = listedMessage(r.On, head, "")
		if r.Part == partLine {
			return r.applyLine(m)
		}
	} else if r.On == onRequest {
		req, _ := engine.ParseRequest(head)
		m, line = &req.Message, between(head, req.Method.Offset, req.Version.End())
	} else {
		resp, _ := engine.ParseResponse(head, "")
		m, line = &resp.Message, between(head, resp.Version.Offset, resp.Reason.End())
	}
	patch := m.Patch()
	if r.Part == partLine {
		return patch.Replace(line, r.replace(line.Bytes)).Bytes()
	}
	if r.Action == actionAdd {
		name := r.Name
		if listed {
			name = strings.ToLower(name) // HTTP/2 has no other
		}
		return patch.AddHeader(name, r.With).Bytes()
	}
	found := m.Lookup(r.Name)
	if listed && len(found) == 0 && strings.EqualFold(r.Name, "Host") {
		found = m.Lookup(":authority")
	}
	for _, h := range found {
		switch {
		case r.Action == actionReplace:
			patch.Replace(h.Value, r.replace(h.Value.Bytes))
		case r.find == nil || r.find.Match(h.Value.Bytes):
			patch.Replace(h.Line, nil)
		}
	}
	return patch.Bytes()
}

func listedMessage(on string, listing []byte, method string) *engine.Message {
	if on == onRequest {
		return &engine.ParseListedRequest(listing, true).Message
	}
	return &engine.ParseListedResponse(listing, method, true).Message
}

// applyLine applies a rule to the first line that a message of HTTP/2 would have:
// "GET /path HTTP/2", or "HTTP/2 200". Its parts go back to the pseudo-headers.
func (r *compiled) applyLine(m *engine.Message) ([]byte, error) {
	const version = "HTTP/2"
	value := func(name string) engine.Part {
		if found := m.Lookup(name); len(found) > 0 {
			return found[0].Value
		}
		return engine.Part{}
	}
	patch := m.Patch()
	set := func(name string, to string) {
		if part := value(name); part.String() != to {
			patch.Replace(part, []byte(to))
		}
	}
	if r.On == onResponse {
		after := string(r.replace([]byte(version + " " + value(":status").String())))
		start, rest, _ := strings.Cut(after, " ")
		status, _, _ := strings.Cut(rest, " ") // HTTP/2 has no reason phrase
		if start != version || status == "" || len(m.Lookup(":status")) == 0 {
			return nil, fmt.Errorf("the first line would be %q, and HTTP/2 needs %q", after, version+" 200")
		}
		set(":status", status)
		return patch.Bytes()
	}
	after := string(r.replace([]byte(value(":method").String() + " " + value(":path").String() + " " + version)))
	method, rest, found := strings.Cut(after, " ")
	path, whole := strings.CutSuffix(rest, " "+version)
	if !found || !whole || len(m.Lookup(":method")) == 0 || len(m.Lookup(":path")) == 0 {
		return nil, fmt.Errorf("the first line would be %q, and HTTP/2 needs %q", after, "GET /path "+version)
	}
	set(":method", method)
	set(":path", path)
	return patch.Bytes()
}

func between(raw []byte, from, to int) engine.Part {
	return engine.Part{Offset: from, Bytes: raw[from:to:to]}
}

// applyBody applies rules to the body of a whole message, whose lengths follow. A
// body that was compressed no longer is once changed. The message is returned as
// given when nothing changed.
func applyBody(rules []compiled, raw []byte, method string, listed bool) (changed []byte, notes []string) {
	read := wholeMessage
	if listed {
		read = listedMessage
	}
	m := read(rules[0].On, raw, method)
	var codings []string
	for _, h := range m.Lookup("Content-Encoding") {
		codings = append(codings, h.Value.String())
	}
	content, err := decode.Body(m.Content(), strings.Join(codings, ","), maxRuleContent)
	if err != nil {
		return raw, allFailed(rules, err)
	}
	before := content
	for i := range rules {
		r := &rules[i]
		var after []byte
		if r.Action == actionAdd {
			after = append(content[:len(content):len(content)], r.With...)
		} else {
			after = r.replace(content)
		}
		if len(after) > maxRuleContent {
			notes = append(notes, r.noteFailed(fmt.Errorf("the body would be larger than %d MB", maxRuleContent>>20)))
			continue
		}
		if !bytes.Equal(after, content) {
			content, notes = after, append(notes, r.noteChanged())
		}
	}
	if bytes.Equal(before, content) {
		return raw, notes
	}
	patch := m.Patch().SetBody(content)
	for _, h := range m.Lookup("Content-Encoding") {
		patch.Replace(h.Line, nil)
	}
	if changed, err = patch.Bytes(); err != nil {
		return raw, allFailed(rules, errors.New(why(err)))
	}
	return changed, notes
}
