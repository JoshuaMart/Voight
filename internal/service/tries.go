package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/JoshuaMart/voight/internal/compare"
	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/store"
)

// A Try is a place of the request, and the values to put there one at a time.
type Try struct {
	// Part, Name, Index, Find and Raw are as in an [edit.Edit] that sets a value.
	Part  string `json:"part"`
	Name  string `json:"name,omitzero"`
	Index *int   `json:"index,omitzero"`
	Find  string `json:"find,omitzero"`
	Raw   bool   `json:"raw,omitzero"`
	// Values are strings, or any JSON for a JSON value. In a string, {} is what is there,
	// unless the request is literal.
	Values []jsontext.Value `json:"values"`
}

const (
	// maxTries bounds those of a call.
	maxTries = 100
	// maxTriedBytes bounds the requests that are ready at once, and maxKeptBytes the pages
	// kept to compare the next ones with.
	maxTriedBytes = 64 << 20
	maxKeptBytes  = 64 << 20
	// maxNoisy bounds a page, and the groups, that are compared line by line.
	maxNoisyBytes  = 1 << 20
	maxNoisyGroups = 20
	// maxShownGroups are the groups that come with a part of their page.
	maxShownGroups = 10
	groupExcerpt   = 200
)

// callTime is what a series aims at: many clients give up after a minute. A try only starts
// if its answer may take all its time before that.
var callTime = 58 * time.Second

// Tries are what a series found: the answers in groups, and not one by one.
type Tries struct {
	// Reference is the request with the edits, sent first: the others are compared with it.
	Reference *Replay `json:"reference"`
	// Total counts the values given, and Sent the tries that left in this call.
	Total int `json:"total"`
	Sent  int `json:"sent"`
	// Groups are the answers that are alike, that of the reference first.
	Groups []TryGroup `json:"groups"`
	// Next is the first try not sent, to go on from. Stopped is why the series ended, unless
	// that is its length or its time.
	Next    *int   `json:"next,omitzero"`
	Stopped string `json:"stopped,omitzero"`
	// WaitedMS is what the rate took.
	WaitedMS float64 `json:"waited_ms,omitzero"`
}

// A TryGroup has the tries whose answers have the same status, type, headers, and body.
type TryGroup struct {
	// Same is true for the answer of the reference.
	Same bool `json:"same,omitzero"`
	// First is one of its exchanges.
	First Exchange `json:"first"`
	Tries []Tried  `json:"tries"`
	// Headers are those that the reference has not, or has with another value, and Removed
	// the names of those that it alone has.
	Headers []Field  `json:"headers,omitempty"`
	Removed []string `json:"removed,omitempty"`
	// Body starts a little before the first difference with the reference.
	Body *Excerpt `json:"body,omitzero"`
}

// A Tried is one value and its exchange.
type Tried struct {
	ID    string `json:"id" mask:"-"`
	Value string `json:"value"` // with its place: "month=13", "header X-Role=admin"
	// Shown says where the answer has the value sent: "the page", "the header location".
	Shown  []string `json:"shown,omitempty"`
	WaitMS *float64 `json:"wait_ms,omitzero"`
	// Slow is true when it took far longer than the reference.
	Slow bool `json:"slow,omitzero"`
}

// checkTries refuses what does not go with a series.
func (r *ReplayRequest) checkTries() error {
	switch {
	case r.From < 0:
		return invalid("the first try is 0 or after")
	case len(r.Tries) == 0 && (r.KeepGoing || r.From > 0):
		return invalid(`"keep_going" and "from" go with "tries"`)
	case len(r.Tries) == 0:
		return nil
	case r.Raw != nil:
		return invalid("raw bytes have no place for a value: try values on a recorded request")
	case len(r.As) > 1:
		return invalid("a series is sent as one identity: make a call for each")
	case r.Responses > 1:
		return invalid("a try has one response")
	}
	return nil
}

// tryEdits are the values as edits, in the order given.
func (r *ReplayRequest) tryEdits() (all []edit.Edit, err error) {
	for i, t := range r.Tries {
		if len(t.Values) == 0 {
			return nil, invalid("try %d has no values", i+1)
		}
		for _, value := range t.Values {
			all = append(all, edit.Edit{Op: "set", Part: t.Part, Name: t.Name, Index: t.Index, Find: t.Find, Raw: t.Raw, Value: value})
		}
	}
	if r.From >= len(all) {
		return nil, invalid("there are %d tries: from goes from 0 to %d", len(all), len(all)-1)
	}
	return all, nil
}

// labelOf names a value with its place.
func labelOf(e *edit.Edit) string {
	place := e.Name
	if e.Part != "query" || e.Name == "" {
		place = strings.TrimSpace(e.Part + " " + e.Name)
	}
	if e.Index != nil {
		place += fmt.Sprintf("[%d]", *e.Index)
	}
	if e.Find != "" {
		place += ", in place of " + brief(e.Find)
	}
	value := string(e.Value)
	if e.Value.Kind() == '"' && e.Part != "json" {
		value = string(jsonText(e.Value))
	}
	return place + "=" + brief(value)
}

// tries sends the request, then once more for each value, one at a time. It ends at the
// first answer that shows a host in trouble, unless the caller said to go on.
func (s *Service) tries(ctx, caller context.Context, v *reader, actor string, r ReplayRequest, base store.Exchange, target Target, hooks []store.Hook) (*Tries, error) {
	started := time.Now()
	edits, err := r.tryEdits()
	if err != nil {
		return nil, err
	}
	last := min(len(edits), r.From+maxTries)
	if size := base.RequestSize * int64(last-r.From); size > maxTriedBytes {
		return nil, invalid("not sent: these tries take %d MB together, and %d at most: give fewer values", size>>20, maxTriedBytes>>20)
	}
	as := ""
	if len(r.As) > 0 {
		as = r.As[0]
	}
	ready := func(try *edit.Edit) (*prepared, error) {
		one, err := v.prepare(ctx, r, base, target, as, try)
		if err == nil {
			one.how.renew, one.how.unsent = hooks, !r.Literal && refused(&base)
		}
		return one, err
	}
	// All are ready before the first one leaves.
	reference, err := ready(nil)
	if err != nil {
		return nil, err
	}
	next := make([]*prepared, 0, last-r.From)
	for i := r.From; i < last; i++ {
		one, err := ready(&edits[i])
		if err != nil {
			if known, ok := errors.AsType[*Error](err); ok {
				return nil, &Error{Kind: known.Kind, Message: fmt.Sprintf("nothing was sent, try %d (%s): %s", i, labelOf(&edits[i]), known.Message), Exchanges: known.Exchanges}
			}
			return nil, err
		}
		next = append(next, one)
	}

	answer := &Tries{Total: len(edits), Groups: []TryGroup{}}
	send := func(one *prepared) (*Sequence, error) {
		sent, err := s.play(ctx, caller, v, actor, one.how, readOnce(target.engine(), one.protocol, one.step, 1, r.TimeoutMS))
		if err == nil {
			answer.WaitedMS += sent.WaitedMS
		}
		return sent, err
	}
	answer.Reference = &Replay{As: reference.applied, Lost: reference.lost}
	if answer.Reference.Sequence, err = send(reference); err != nil {
		return nil, err
	}
	kept := context.WithoutCancel(caller) // what was sent is told, even to a caller that left
	if err := v.explain(kept, answer.Reference, base, "", 1); err != nil {
		return nil, err
	}
	timeout := defaultReadTimeout
	if r.TimeoutMS > 0 {
		timeout = millis(r.TimeoutMS)
	}
	end := started.Add(callTime)
	until := end.Add(-max(timeout, minOpening) - timeout)
	g := &grouper{reader: v, answer: answer, end: end}
	if len(r.Edits) == 0 && as == "" && r.Target == nil && reference.protocol == base.Protocol {
		// The original is the same request, sent another day.
		if g.before, err = v.headersOf(kept, base.ID); err != nil {
			return nil, err
		}
	}
	trouble := g.trouble(answer.Reference.Sequence, "the reference", r.KeepGoing)
	if trouble == "" && r.Noise {
		const what = "the second send of the reference"
		if second, err := send(reference); err != nil {
			trouble = what + ": " + err.Error()
		} else if trouble = g.trouble(second, what, r.KeepGoing); trouble == "" {
			if g.noise, err = g.sampleOf(kept, second, nil); err != nil {
				return nil, err
			}
		}
	}
	if err := g.add(kept, answer.Reference.Sequence, nil, ""); err != nil {
		return nil, err
	}
	at := r.From
	for ; at < last && trouble == ""; at++ {
		one, label := next[at-r.From], labelOf(&edits[at])
		what := fmt.Sprintf("try %d (%s)", at, label)
		if at > r.From { // the first one always leaves: the next call would be no faster
			if !time.Now().Before(until) {
				break
			}
			one.how.until = until
		}
		sent, err := send(one)
		if errors.Is(err, errLate) {
			break
		}
		if known, ok := errors.AsType[*Error](err); err != nil && !(ok && known.left) {
			trouble = what + ": " + err.Error()
			break
		}
		answer.Sent++
		if err == nil {
			trouble = g.trouble(sent, what, r.KeepGoing)
			err = g.add(kept, sent, one.placed, label)
		}
		if err != nil { // it is not sent again
			trouble = what + " left, and its answer cannot be told: " + err.Error()
		}
	}
	if answer.Stopped = trouble; at < len(edits) {
		answer.Next = &at
	}
	return answer, g.finish(kept)
}

// A sample is an answer as the groups compare it.
type sample struct {
	exchange  Exchange
	head      string            // what has to be the same: the status, the type, the names of the headers
	headers   map[string]string // the values by name, in lower case
	body      compare.Body
	hash      [32]byte
	placed    *edit.Placed
	forgotten bool // its body is not kept
}

// A grouper puts the answers that are alike together.
type grouper struct {
	*reader
	answer *Tries
	pages  []*sample // one for each group, its first one
	noise  *sample   // the reference sent again, if asked
	before map[string]string
	kept   int
	end    time.Time
}

// trouble says why the series ends after an answer, or is empty. A host that the project
// stops ends it in any case.
func (g *grouper) trouble(sent *Sequence, what string, keepGoing bool) string {
	if sent.Stopped != "" {
		return what + ": " + sent.Stopped
	}
	for i := range sent.Exchanges {
		if e := &sent.Exchanges[i]; !keepGoing && failure(&e.Exchange) != "" {
			return fmt.Sprintf("%s got %s, as %s", what, failure(&e.Exchange), e.ID)
		}
	}
	return ""
}

var (
	// unsteady are headers whose presence says nothing of the request.
	unsteady = []string{":status", "age", "connection", "content-length", "date", "keep-alive", "transfer-encoding"}
	// ownValue are those with a value for each answer, or for each moment.
	ownValue = []string{
		"cf-ray", "expires", "last-modified", "nel", "report-to", "server-timing", "x-amz-cf-id", "x-amzn-requestid", "x-amzn-trace-id",
		"x-correlation-id", "x-request-id", "x-runtime", "x-trace-id", "x-varnish",
	}
)

const locationHeader = "location"

func steadyHeaders(m *message) map[string]string {
	all := map[string]string{}
	for _, h := range m.Headers {
		name, value := strings.ToLower(h.Name.String()), h.Value.String()
		if slices.Contains(unsteady, name) {
			continue
		}
		if former, found := all[name]; found {
			value = former + " | " + value
		}
		all[name] = value
	}
	return all
}

// headersOf are those of a recorded answer, or nil without one.
func (v *reader) headersOf(ctx context.Context, id int64) (map[string]string, error) {
	a, err := v.answered(ctx, id)
	if err != nil || a == nil {
		return nil, err
	}
	return steadyHeaders(a.message), nil
}

func (g *grouper) sampleOf(ctx context.Context, sent *Sequence, placed *edit.Placed) (*sample, error) {
	p := &sample{placed: placed}
	if len(sent.Exchanges) == 0 { // a value may break the request
		p.exchange = Exchange{ID: sent.ID, Outcome: "no request found in the bytes"}
		p.head = p.exchange.Outcome
		return p, nil
	}
	p.exchange = sent.Exchanges[0].Exchange
	id, err := parseExchangeID(p.exchange.ID)
	if err != nil {
		return nil, err
	}
	a, err := g.answered(ctx, id)
	if err != nil {
		return nil, err
	}
	if a == nil {
		p.head = "no response, " + p.exchange.Outcome
		return p, nil
	}
	p.headers = steadyHeaders(a.message)
	p.body, p.hash = a.body(), sha256.Sum256(a.content)
	p.head = fmt.Sprintf("%d %s %q %d", p.exchange.Status, p.exchange.Type, slices.Sorted(maps.Keys(p.headers)), len(sent.Exchanges))
	return p, nil
}

// alike reports whether two answers are the same one. shown is where they only differ by
// the values sent.
func (g *grouper) alike(first, p *sample) (same bool, shown []string) {
	if first.head != p.head || first.body.Cut != p.body.Cut {
		return false, nil
	}
	sent, other := g.values(first, p)
	for _, name := range slices.Sorted(maps.Keys(p.headers)) {
		a, b := first.headers[name], p.headers[name]
		switch {
		case a == b || slices.Contains(ownValue, name) || g.changes(name, a, b):
		case echoes([]byte(a), []byte(b), other, sent):
			shown = append(shown, "the header "+name)
		default:
			return false, nil
		}
	}
	a, b := first.body.Content, p.body.Content
	switch {
	case first.hash == p.hash:
		return true, shown
	case first.forgotten:
		return false, nil
	case first.body.Cut && min(len(a), len(b)) > 0 && bytes.Equal(a[:min(len(a), len(b))], b[:min(len(a), len(b))]): // one just got further
		return true, shown
	case echoes(a, b, other, sent):
		return true, append(shown, inPage)
	case g.noise == nil || len(a) > maxNoisyBytes || len(b) > maxNoisyBytes || time.Now().After(g.end):
		return false, nil
	}
	noise := compare.Bodies(g.pages[0].body, g.noise.body, g.compared)
	left, masked := compare.Bodies(first.body, p.body, g.compared).Without(noise)
	return len(masked) > 0 && len(left.Differences) == 0, shown
}

const inPage = "the page"

// changes reports whether two values of a header only differ where it changes by itself, as
// two sends of the same request show. The original may be old: it says nothing of where a
// redirection leads.
func (g *grouper) changes(name, a, b string) bool {
	like := func(again map[string]string) bool {
		one, two := g.pages[0].headers[name], again[name]
		return one != two && two != "" && steadyParts(one, two, a, name) && steadyParts(one, two, b, name)
	}
	return g.noise != nil && like(g.noise.headers) || name != locationHeader && like(g.before)
}

// steadyParts reports whether a value has the parts that two others have both. When these
// have not as many parts, all of it changes, unless it is a redirection.
func steadyParts(one, two, value, name string) bool {
	parts := func(s string) []string {
		return strings.FieldsFunc(s, func(c rune) bool { return strings.ContainsRune("/?&=;, ", c) })
	}
	first, second, given := parts(one), parts(two), parts(value)
	if len(first) != len(second) {
		return name != locationHeader
	}
	if len(given) != len(first) {
		return false
	}
	for i := range first {
		if first[i] == second[i] && given[i] != first[i] {
			return false
		}
	}
	return true
}

// values are what was sent for a page, and what the first one of a group had in its place:
// its own value, or for the reference the one that was replaced.
func (g *grouper) values(first, p *sample) (sent, other [][]byte) {
	if p.placed == nil || !p.placed.Known || first.placed != nil && !first.placed.Known {
		return nil, nil
	}
	other, sent = p.placed.Shown()
	if first.placed != nil {
		_, other = first.placed.Shown()
	}
	return sent, other
}

// shows says where an answer has the value sent, more often than that of the reference.
func (g *grouper) shows(p *sample) (all []string) {
	if p.placed == nil || !p.placed.Known {
		return nil
	}
	reference := g.pages[0]
	_, sent := p.placed.Shown()
	more := func(before, after []byte) bool {
		return slices.ContainsFunc(sent, func(value []byte) bool {
			return len(value) >= minReflected && bytes.Count(after, value) > bytes.Count(before, value)
		})
	}
	for _, name := range slices.Sorted(maps.Keys(p.headers)) {
		if more([]byte(reference.headers[name]), []byte(p.headers[name])) {
			all = append(all, "the header "+name)
		}
	}
	if more(reference.body.Content, p.body.Content) {
		all = append(all, inPage)
	}
	return all
}

// echoes reports whether two texts are the same but for a value, which each one shows in
// its own form.
func echoes(a, b []byte, va, vb [][]byte) bool {
	i, j, endA, endB, found := 0, 0, 0, 0, false
next:
	for i < len(a) || j < len(b) {
		if i < len(a) && j < len(b) && a[i] == b[j] {
			i, j = i+1, j+1
			continue
		}
		// The value starts here, or before, when both start alike.
		for form := range min(len(va), len(vb)) {
			one, two := va[form], vb[form]
			if bytes.Equal(one, two) {
				continue
			}
			for back := 0; back <= max(len(one), len(two)) && i-back >= endA && j-back >= endB; back++ {
				if bytes.HasPrefix(a[i-back:], one) && bytes.HasPrefix(b[j-back:], two) {
					i, j = i-back+len(one), j-back+len(two)
					endA, endB, found = i, j, true
					continue next
				}
			}
		}
		return false
	}
	return found
}

// add puts an answer in its group, or in a new one.
func (g *grouper) add(ctx context.Context, sent *Sequence, placed *edit.Placed, label string) error {
	p, err := g.sampleOf(ctx, sent, placed)
	if err != nil {
		return err
	}
	at, shown := -1, []string(nil)
	for i, first := range g.pages {
		if g.noise != nil && i >= maxNoisyGroups && first.hash != p.hash {
			continue
		}
		var same bool
		if same, shown = g.alike(first, p); same {
			at = i
			break
		}
	}
	if at < 0 {
		shown = nil // what the last group had in common
	}
	if label != "" {
		for _, place := range g.shows(p) {
			if !slices.Contains(shown, place) {
				shown = append(shown, place)
			}
		}
	}
	if at < 0 {
		at = len(g.pages)
		if g.kept += len(p.body.Content); g.kept > maxKeptBytes {
			g.kept -= len(p.body.Content)
			p.body.Content, p.forgotten = nil, true
		}
		g.pages = append(g.pages, p)
		g.answer.Groups = append(g.answer.Groups, TryGroup{Same: label == "", First: p.exchange, Tries: []Tried{}})
	}
	if label == "" {
		return nil
	}
	t := Tried{ID: p.exchange.ID, Value: label, Shown: shown, WaitMS: p.exchange.WaitMS}
	if usual := g.pages[0].exchange.WaitMS; usual != nil && t.WaitMS != nil {
		t.Slow = *t.WaitMS >= *usual+1000 && *t.WaitMS >= *usual*3
	}
	g.answer.Groups[at].Tries = append(g.answer.Groups[at].Tries, t)
	return nil
}

// finish says what each group has that the reference has not.
func (g *grouper) finish(ctx context.Context) error {
	reference := g.pages[0]
	first, err := parseExchangeID(reference.exchange.ID)
	if err != nil {
		return nil // it was no request
	}
	for i, p := range g.pages {
		if i == 0 || p.exchange.Status == 0 {
			continue
		}
		group := &g.answer.Groups[i]
		if reference.exchange.Status != 0 {
			group.Headers, group.Removed = g.differing(reference, p)
		}
		if i > maxShownGroups {
			continue
		}
		id, err := parseExchangeID(p.exchange.ID)
		if err != nil {
			return err
		}
		c, offset, err := g.compare(ctx, first, id, "", 0, 0)
		if err != nil {
			return err
		}
		if c != nil && c.SameBody {
			continue
		}
		responses, err := g.store.Responses(ctx, id)
		if err != nil {
			return wrap(err, "")
		}
		resp := final(responses)
		if resp == nil {
			continue
		}
		content, encoding, problem := g.body(resp)
		if len(content) == 0 {
			continue
		}
		from := max(0, min(offset-before/2, len(content)-groupExcerpt))
		for from > 0 && !utf8.RuneStart(content[from]) {
			from--
		}
		group.Body = excerpt(content, from, groupExcerpt)
		group.Body.Encoding, group.Body.Problem = encoding, problem
	}
	return nil
}

// differing are the headers that an answer has with another value than the reference, and
// the names of those that it lacks.
func (g *grouper) differing(reference, p *sample) (all []Field, removed []string) {
	for _, name := range slices.Sorted(maps.Keys(p.headers)) {
		value := p.headers[name]
		former, there := reference.headers[name]
		if there && (value == former || slices.Contains(ownValue, name) || g.changes(name, former, value)) {
			continue
		}
		shown := string(g.text([]byte(g.secrets.Field(name, value)), false))
		if len(shown) > maxHeader {
			shown = fmt.Sprintf("%s...(%d more bytes)", strings.ToValidUTF8(shown[:maxHeader], ""), len(shown)-maxHeader)
		}
		all = append(all, Field{Name: name, Value: shown})
	}
	for _, name := range slices.Sorted(maps.Keys(reference.headers)) {
		if _, there := p.headers[name]; !there {
			removed = append(removed, name)
		}
	}
	return all, removed
}
