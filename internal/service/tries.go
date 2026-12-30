package service

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/JoshuaMart/voight/internal/compare"
	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/mask"
	"github.com/JoshuaMart/voight/internal/store"

	"golang.org/x/net/html"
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
	// plainShare is the part of a replay that a reference without edits gets.
	plainShare = 4
)

// callTime is what a series aims at: many clients give up after a minute. A try only starts
// if its answer may take all its time before that.
var callTime = 58 * time.Second

// Tries are what a series found: the answers in groups, and not one by one.
type Tries struct {
	// Reference is the request with the edits, sent first: the others are compared with it.
	// When Recorded is true, it is the exchange that the call named, and nothing was sent.
	Reference *Replay `json:"reference"`
	Recorded  bool    `json:"recorded,omitzero"`
	// Total counts the values given, and Sent the tries that left in this call.
	Total int `json:"total"`
	Sent  int `json:"sent"`
	// Groups are the answers that are alike, that of the reference first.
	Groups []TryGroup `json:"groups"`
	// Next is the first try not sent, to go on from. Stopped is why the series ended, unless
	// that is its length or its time.
	Next    *int   `json:"next,omitzero"`
	Stopped string `json:"stopped,omitzero"`
	// Late is true when the time of the call ended it: a try only starts while its whole
	// timeout still fits.
	Late bool `json:"late,omitzero"`
	// Varying are the places left out of the groups, since they change between two sends of
	// the reference. Unsure is true when the reference is not like the original in another
	// way, and nothing says if that comes back at each send. With a recorded reference, it is
	// true when several answers in a row are each alone in their group.
	Varying []string `json:"varying,omitempty"`
	Unsure  bool     `json:"unsure,omitzero"`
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
	// Sent is the value as it left, when {} stood for what is there. It is absent when that
	// may be a secret.
	Sent string `json:"sent,omitzero"`
	// Echoed is true when the answer is not quite that of its group: each shows its own
	// value in the same places.
	Echoed bool `json:"echoed,omitzero"`
	// Shown says where the answer has the value sent: "the page", "the header location". A
	// short one may be there by chance, and it says so. For a value with markup or quotes, it
	// says which of them are encoded there: "the page (< encoded, \" ' as is)". One that lost
	// some of its signs is given as it is there: "the page, as zqb".
	Shown []string `json:"shown,omitempty"`
	// Edited says the same of the values of the edits, when the tries are other paths.
	Edited []string `json:"edited,omitempty"`
	// WaitMS and WholeMS are as in an [Exchange].
	WaitMS  *float64 `json:"wait_ms,omitzero"`
	WholeMS *float64 `json:"whole_ms,omitzero"`
	// Slow is true when it took far longer than the reference.
	Slow bool `json:"slow,omitzero"`
}

// checkTries refuses what does not go with a series.
func (r *ReplayRequest) checkTries() error {
	switch {
	case r.From < 0:
		return invalid("the first try is 0 or after")
	case len(r.Tries) == 0 && (r.KeepGoing || r.From > 0 || r.Against != ""):
		return invalid(`"keep_going", "from" and "against" go with "tries"`)
	case len(r.Tries) == 0:
		return nil
	case r.Raw != nil:
		return invalid("raw bytes have no place for a value: try values on a recorded request")
	case len(r.As) > 1:
		return invalid("a series is sent as one identity: make a call for each")
	case r.Responses > 1:
		return invalid("a try has one response")
	case r.Against != "" && r.Noise:
		return invalid(`"noise" sends the reference twice, and "against" does not send it: give one`)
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

// placeOf names the place of a value.
func placeOf(e *edit.Edit) string {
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
	return place
}

// labelOf is a try in the words of the caller: its place, then its value.
func labelOf(e *edit.Edit) string {
	value := string(e.Value)
	if e.Value.Kind() == '"' && e.Part != "json" {
		value = string(jsonText(e.Value))
	}
	return placeOf(e) + "=" + brief(value)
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
	var recorded *Sequence
	if r.Against != "" {
		if recorded, err = v.recorded(ctx, r.Against); err != nil {
			return nil, err
		}
	}
	next := make([]*prepared, 0, last-r.From)
	for i := r.From; i < last; i++ {
		one, err := ready(&edits[i])
		if err != nil {
			if known, ok := errors.AsType[*Error](err); ok {
				message := known.Message
				if strings.Contains(message, "none of the ") && strings.Contains(message, " is named ") {
					message += ". A try changes what is there: add it with an edit first"
				}
				return nil, &Error{Kind: known.Kind, Message: fmt.Sprintf("nothing was sent, try %d (%s): %s", i, labelOf(&edits[i]), message), Exchanges: known.Exchanges}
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
	kept := context.WithoutCancel(caller) // what was sent is told, even to a caller that left
	if recorded != nil {
		answer.Reference.Sequence, answer.Recorded = recorded, true
	} else {
		if answer.Reference.Sequence, err = send(reference); err != nil {
			return nil, err
		}
		plain, share := len(r.Edits) == 0 && as == "" && r.Target == nil, 1
		if plain { // the original again: only what differs is new
			share = plainShare
		}
		if err := v.explain(kept, answer.Reference, base, "", share); err != nil {
			return nil, err
		}
		if e := answer.Reference.Exchanges; plain && len(e) > 0 && answer.Reference.Comparison != nil {
			e[0].Reflections, e[0].ReflectionsCut = nil, ""
		}
	}
	timeout := defaultReadTimeout
	if r.TimeoutMS > 0 {
		timeout = millis(r.TimeoutMS)
	}
	end := started.Add(callTime)
	until := end.Add(-max(timeout, minOpening) - timeout)
	g := &grouper{reader: v, answer: answer, end: end, markers: markers(r.Edits)}
	if recorded == nil && len(r.Edits) == 0 && as == "" && r.Target == nil && reference.protocol == base.Protocol {
		// The original is the same request, sent another day.
		if g.before, err = g.sampleOf(kept, &Sequence{Exchanges: []Answer{{Exchange: newExchange(base)}}}, nil); err != nil {
			return nil, err
		}
	}
	if recorded != nil {
		if g.before, err = g.twinOf(kept, base, recorded); err != nil {
			return nil, err
		}
	}
	trouble := ""
	if recorded == nil {
		trouble = g.trouble(answer.Reference.Sequence, "the reference", r.KeepGoing)
	}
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
	if err := g.add(kept, answer.Reference.Sequence, nil, "", ""); err != nil {
		return nil, err
	}
	g.learn()
	at := r.From
	for ; at < last && trouble == ""; at++ {
		one, label, place := next[at-r.From], labelOf(&edits[at]), placeOf(&edits[at])
		if edits[at].Part == "path" || edits[at].Part == "method" {
			place = "" // another program, more than another value
		}
		what := fmt.Sprintf("try %d (%s)", at, label)
		if at > r.From { // the first one always leaves: the next call would be no faster
			if answer.Late = !time.Now().Before(until); answer.Late {
				break
			}
			one.how.until = until
		}
		sent, err := send(one)
		if errors.Is(err, errLate) {
			answer.Late = true
			break
		}
		if known, ok := errors.AsType[*Error](err); err != nil && !(ok && known.left) {
			trouble = what + ": " + err.Error()
			break
		}
		answer.Sent++
		if err == nil {
			trouble = g.trouble(sent, what, r.KeepGoing)
			err = g.add(kept, sent, one.placed, label, place)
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
	forgotten bool   // its body is not kept
	place     string // where its value went
}

// A grouper puts the answers that are alike together.
type grouper struct {
	*reader
	answer *Tries
	pages  []*sample // one for each group, its first one
	noise  *sample   // the reference sent again, if asked
	before *sample   // the original, when the reference is the same request
	// varying is what changes by itself in the body of the reference. When only the original
	// tells it, numbers is true: nothing else than numbers is there.
	varying *compare.Result
	numbers bool
	markers [][]byte // what the edits have that a page may show
	kept    int
	end     time.Time
	chances []*chance
}

// A chance is a short value that an answer has, maybe by itself.
type chance struct {
	group, try int    // where it is in the answer
	text       string // what Shown says of it
	sent       [][]byte
	header     string // where it is, or empty for the page
}

// maxChances bounds those that are looked for in the other answers.
const maxChances = 20

// alone reports whether an answer has the value of a chance without having been sent it.
func (c *chance) alone(p *sample) bool {
	if p.placed != nil {
		if _, sent := p.placed.Shown(); !p.placed.Known || slices.ContainsFunc(sent, func(one []byte) bool { return bytes.Contains(one, c.sent[0]) }) {
			return false
		}
	}
	text := []byte(p.headers[c.header])
	if c.header == "" {
		text = p.body.Content
	}
	return len(text) <= maxNoisyBytes && slices.ContainsFunc(c.sent, func(one []byte) bool { return standsAlone(text, one) })
}

// unlikely takes back what was said of short values, when an answer that was not sent one has
// it too: that of p, the last one, for the values before, and those before for its own.
func (g *grouper) unlikely(p *sample, own []*chance) {
	g.chances = slices.DeleteFunc(g.chances, func(c *chance) bool {
		if !c.alone(p) {
			return false
		}
		g.forget(c)
		return true
	})
	for _, c := range own {
		if slices.ContainsFunc(g.pages[1:], func(one *sample) bool { return one != p && c.alone(one) }) {
			g.forget(c)
		} else if len(g.chances) < maxChances {
			g.chances = append(g.chances, c)
		}
	}
}

func (g *grouper) forget(c *chance) {
	t := &g.answer.Groups[c.group].Tries[c.try]
	t.Shown = slices.DeleteFunc(t.Shown, func(text string) bool { return text == c.text })
}

// trouble says why the series ends after an answer, or is empty. A host that the project
// stops ends it in any case.
func (g *grouper) trouble(sent *Sequence, what string, keepGoing bool) string {
	if sent.Stopped != "" {
		return what + ": " + sent.Stopped
	}
	for i := range sent.Exchanges {
		if e := &sent.Exchanges[i]; !keepGoing && failure(&e.Exchange) != "" {
			why := fmt.Sprintf("%s got %s, as %s", what, failure(&e.Exchange), e.ID)
			if sent.Warning != "" {
				why += "; " + sent.Warning
			}
			return why
		}
	}
	return ""
}

var (
	// unsteady are headers whose presence says nothing of the request.
	unsteady = []string{":status", "age", "connection", "content-length", "date", "keep-alive", "transfer-encoding"}
	// ownValue are those with a value for each answer, or for each moment. An ETag says no more
	// than the body, which is compared.
	ownValue = []string{
		"cf-ray", "etag", "expires", "last-modified", "nel", "report-to", "server-timing", "via", "x-amz-apigw-id", "x-amz-cf-id", "x-amz-id-2", "x-amz-request-id",
		"x-amzn-remapped-date", "x-amzn-remapped-x-amzn-requestid", "x-amzn-remapped-x-forwarded-for", "x-amzn-requestid", "x-amzn-trace-id",
		"x-correlation-id", "x-request-id", "x-runtime", "x-timer", "x-trace-id", "x-varnish",
	}
)

const (
	locationHeader = "location"
	between        = " | " // the values of a header that is there several times
)

func steadyHeaders(m *message) map[string]string {
	all := map[string]string{}
	for _, h := range m.Headers {
		name, value := strings.ToLower(h.Name.String()), h.Value.String()
		if slices.Contains(unsteady, name) {
			continue
		}
		if former, found := all[name]; found {
			value = former + between + value
		}
		all[name] = value
	}
	return all
}

// recorded is an exchange in place of a reference that was sent.
func (v *reader) recorded(ctx context.Context, name string) (*Sequence, error) {
	id, err := parseExchangeID(name)
	if err != nil {
		return nil, err
	}
	a, err := v.answered(ctx, id)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, invalid("not sent: %s has no response to compare with", name)
	}
	return &Sequence{Exchanges: []Answer{{Exchange: a.exchange}}}, nil
}

// twinOf is another answer to the very request of a recorded reference, or nil: the original,
// or what one of the two replays. Both together say what changes by itself.
func (g *grouper) twinOf(ctx context.Context, base store.Exchange, recorded *Sequence) (*sample, error) {
	id, err := parseExchangeID(recorded.Exchanges[0].ID)
	if err != nil {
		return nil, err
	}
	e, err := g.store.Exchange(ctx, id)
	if err != nil {
		return nil, wrap(err, recorded.Exchanges[0].ID)
	}
	mine, err := g.whole(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, other := range []int64{base.ID, e.Base, base.Base} {
		if other == 0 || other == id {
			continue
		}
		o, err := g.store.Exchange(ctx, other)
		if err != nil {
			return nil, wrap(err, exchangeID(other))
		}
		if o.Status == 0 || o.Scheme != e.Scheme || o.Host != e.Host || o.Port != e.Port || o.Protocol != e.Protocol {
			continue
		}
		request, err := g.whole(ctx, other)
		if err != nil {
			return nil, err
		}
		if bytes.Equal(request.Bytes, mine.Bytes) {
			return g.sampleOf(ctx, &Sequence{Exchanges: []Answer{{Exchange: newExchange(o)}}}, nil)
		}
	}
	return nil, nil
}

// learn finds what changes by itself in the page of the reference. The second send of noise
// tells it whole. The original is older, and the page may have changed for good since: only
// a number is then left out, where the rest of its line is the same.
func (g *grouper) learn() {
	first, again := g.pages[0], g.noise
	if again == nil {
		again, g.numbers = g.before, true
	}
	if again == nil || again.head != first.head || again.hash == first.hash || max(len(first.body.Content), len(again.body.Content)) > maxNoisyBytes {
		return
	}
	all := compare.Bodies(first.body, again.body, g.compared)
	if g.numbers {
		var rest compare.Result
		all, rest = all.Numbers()
		g.answer.Unsure = len(rest.Differences) > 0 || len(all.Differences) == 0
	}
	if len(all.Differences) > 0 {
		g.varying = &all
	}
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
			shown = append(shown, inHeader+name)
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
	case g.varying == nil || len(a) > maxNoisyBytes || len(b) > maxNoisyBytes || time.Now().After(g.end):
		return false, nil
	}
	all, rest := compare.Bodies(first.body, p.body, g.compared), compare.Result{}
	if g.numbers {
		all, rest = all.Numbers()
	}
	left, masked := all.Without(*g.varying)
	if len(masked) == 0 {
		return false, nil
	}
	for _, d := range slices.Concat(left.Differences, rest.Differences) {
		if one, two := d.Sides(); !echoes([]byte(one), []byte(two), other, sent) {
			return false, nil
		}
		if !slices.Contains(shown, inPage) {
			shown = append(shown, inPage)
		}
	}
	if len(g.answer.Varying) == 0 {
		for _, d := range g.varying.Differences {
			g.answer.Varying = append(g.answer.Varying, d.Where)
		}
	}
	return true, shown
}

// fewAlone are the groups of one try from which the page may change by itself.
const fewAlone = 3

const (
	inPage   = "the page"
	inHeader = "the header "
)

// changes reports whether two values of a header only differ where it changes by itself, as
// two sends of the same request show. The original may be old: it says nothing of where a
// redirection leads. A session that each answer opens needs no second send to be known.
func (g *grouper) changes(name, a, b string) bool {
	if name == mask.SetCookie && renewed(a, b) {
		return true
	}
	like := func(again *sample) bool {
		if again == nil {
			return false
		}
		one, two := g.pages[0].headers[name], again.headers[name]
		return one != two && two != "" && steadyParts(one, two, a, name) && steadyParts(one, two, b, name)
	}
	return like(g.noise) || name != locationHeader && like(g.before)
}

// renewed reports whether two answers set the same cookies in the same way, but for values
// made at random. Any other value may be what a try changed.
func renewed(a, b string) bool {
	first, second := strings.Split(a, between), strings.Split(b, between)
	if len(first) != len(second) {
		return false
	}
	for i := range first {
		one, attributes, _ := strings.Cut(first[i], ";")
		two, others, _ := strings.Cut(second[i], ";")
		if undated(attributes) != undated(others) {
			return false
		}
		name, value, _ := strings.Cut(one, "=")
		other, again, _ := strings.Cut(two, "=")
		if one != two && (name != other || !random(value) || !random(again)) {
			return false
		}
	}
	return true
}

var expires = regexp.MustCompile(`(?i)expires\s*=[^;]*`)

// undated is the attributes of a cookie without the moment that it lasts until.
func undated(attributes string) string { return expires.ReplaceAllString(attributes, "expires") }

// random reports whether the value of a cookie looks drawn, as a session is: long, with
// letters and digits, and no sign that parts a text, such as those of theme=dark&size=2. A
// JSON object in base64, as in a JWT, can be read: what it says may be what a try changed.
// Only the one of Laravel is encrypted, and starts with its "iv".
func random(value string) bool {
	if plain, err := url.PathUnescape(value); err == nil {
		value = plain
	}
	value = strings.TrimRight(strings.TrimPrefix(value, "s:"), "=") // of Express, and of base64
	if strings.HasPrefix(value, "eyJ") && !strings.HasPrefix(value, "eyJpdiI6") {
		return false
	}
	seen, letters, digits := map[rune]bool{}, 0, 0
	for _, c := range value {
		switch {
		case c >= '0' && c <= '9':
			digits++
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			letters++
		case !strings.ContainsRune("._+/-", c):
			return false
		}
		seen[c] = true
	}
	const drawn, distinct = 16, 8
	return len(value) >= drawn && digits > 1 && letters > 0 && len(seen) >= distinct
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

// shows says where an answer has the value sent, more often than that of the reference. A
// short value is often there by chance: it counts where it stands alone, and the reference
// has none.
func (g *grouper) shows(p *sample) (all []reflection) {
	if p.placed == nil || !p.placed.Known {
		return nil
	}
	reference := g.pages[0]
	_, sent := p.placed.Shown()
	secret := p.placed.At < 0 || strings.HasPrefix(p.place, "cookie ") || strings.HasPrefix(p.place, "header ") ||
		g.masked(p.placed.Request, false).Hides(p.placed.At, p.placed.At+len(p.placed.After))
	look := func(place string, before, after []byte, cut bool) {
		if r, found := g.reflected(sent, before, after, cut, secret); found {
			r.place = place
			all = append(all, r)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.headers)) {
		if !slices.Contains(ownValue, name) {
			look(inHeader+name, []byte(reference.headers[name]), []byte(p.headers[name]), false)
		}
	}
	look(inPage, append([]byte{}, reference.body.Content...), p.body.Content, p.body.Cut)
	return all
}

// reflected looks for a value, in any of its forms, then for what a filter left of it.
func (g *grouper) reflected(sent [][]byte, before, after []byte, cut, secret bool) (r reflection, found bool) {
	size := len(sent[0])
	if size < 2 {
		return r, false
	}
	for i, value := range sent { // the least encoded first: it is what matters
		if i > 0 && bytes.Equal(value, sent[i-1]) {
			continue
		}
		if size >= minReflected && bytes.Count(after, value) > bytes.Count(before, value) {
			return reflection{how: written(sent[0], value)}, true
		}
		if size < minReflected && standsAlone(after, value) && !standsAlone(before, value) {
			return reflection{how: written(sent[0], value), chance: true}, true
		}
	}
	if max(len(before), len(after)) > maxNoisyBytes || time.Now().After(g.end) {
		return r, false
	}
	at, letters := leftOf(sent[0], after)
	part := ""
	if at == nil {
		if before == nil { // nothing tells a word of the value from one of the page
			return r, false
		}
		if at = partOf(sent[0], before, after); at == nil {
			return r, false
		}
		letters, part = minReflected, ", in part"
	} else if there, _ := leftOf(sent[0], before); there != nil {
		return r, false
	}
	r = reflection{how: cmp.Or(part, ", changed"), chance: letters < minReflected}
	// The mask knows a secret as it is, not without its signs.
	if text := after[at[0]:at[1]]; !secret && len(text) <= maxChanged && !g.masked(after, cut).Hides(at[0], at[1]) {
		core, beside := inner(string(text))
		if r.how = part + ", as " + core; beside != "" {
			r.how += " (beside " + beside + ", which may be of the page)"
		}
	}
	return r, true
}

const (
	// maxChanged bounds a value that is looked for without its signs, and leastLetters is
	// what it has to have beside them.
	maxChanged   = 200
	leastLetters = 3
)

var tags = regexp.MustCompile(`<[^>]*>`)

// leftOf finds what is left of a value when its signs are gone, encoded, or escaped, each
// in its own way, or when its tags are gone. letters is how many of its other characters
// are there.
func leftOf(value, text []byte) (at []int, letters int) {
	if len(value) > maxChanged || !utf8.Valid(value) {
		return nil, 0
	}
	for _, one := range []string{string(value), tags.ReplaceAllString(string(value), "")} {
		var pattern strings.Builder
		signs := one != string(value)
		letters = 0
		for _, c := range one {
			if unicode.IsLetter(c) || unicode.IsDigit(c) {
				pattern.WriteString(regexp.QuoteMeta(string(c)))
				letters++
				continue
			}
			signs = true
			pattern.WriteString(signPattern(c))
		}
		if !signs || letters < leastLetters || !bytes.Contains(text, firstWord(one)) {
			continue
		}
		if find, err := regexp.Compile(pattern.String()); err == nil {
			if at = find.FindIndex(text); at != nil {
				return at, letters
			}
		}
	}
	return nil, 0
}

// signPattern is for a sign that is there, encoded, escaped, or gone.
func signPattern(c rune) string {
	return fmt.Sprintf(`(?:\\*(?:%s|&(?:amp;)*(?:#0*%d|#[xX]0*(?i:%x)%s);|%s|\\u(?i:%04x)))?`, regexp.QuoteMeta(string(c)), c, c, entities[c], percent(c), c)
}

// valueWords are the words of a value that a page seldom has by itself.
var valueWords = regexp.MustCompile(`[A-Za-z0-9]{4,}`)

// partOf finds a part of a value that has signs, where the page has not all of it: from one
// of its words, which the reference has not, as far as the page follows the value.
func partOf(value, before, after []byte) []int {
	if len(value) > maxChanged || !utf8.Valid(value) {
		return nil
	}
	for _, word := range valueWords.FindAllIndex(value, -1) {
		if word[1]-word[0] == len(value) || !bytes.Contains(after, value[word[0]:word[1]]) || bytes.Contains(before, value[word[0]:word[1]]) {
			continue
		}
		one := func(c rune) string {
			if unicode.IsLetter(c) || unicode.IsDigit(c) {
				return regexp.QuoteMeta(string(c))
			}
			return signPattern(c)
		}
		left, right := "", ""
		for _, c := range string(value[:word[0]]) {
			left = "(?:" + left + one(c) + ")?"
		}
		for _, c := range slices.Backward([]rune(string(value[word[1]:]))) {
			right = "(?:" + one(c) + right + ")?"
		}
		if find, err := regexp.Compile(left + regexp.QuoteMeta(string(value[word[0]:word[1]])) + right); err == nil {
			return find.FindIndex(after)
		}
	}
	return nil
}

// inner is what is left of a value without the plain signs at its ends, which are beside: a
// page has some of its own there, such as the quotes of an attribute.
func inner(text string) (core, beside string) {
	var signs []string
	for text != "" {
		c, size := utf8.DecodeRuneInString(text)
		if unicode.IsLetter(c) || unicode.IsDigit(c) || escaped.MatchString(text) {
			break
		}
		signs, text = append(signs, string(c)), text[size:]
	}
	at := len(signs)
	for text != "" {
		c, size := utf8.DecodeLastRuneInString(text)
		if unicode.IsLetter(c) || unicode.IsDigit(c) || escapedEnd.MatchString(text) {
			break
		}
		signs, text = slices.Insert(signs, at, string(c)), text[:len(text)-size]
	}
	return text, strings.Join(signs, " ")
}

var (
	escaped    = regexp.MustCompile(`^(?:\\|&[#\w]+;|%[0-9A-Fa-f]{2})`)
	escapedEnd = regexp.MustCompile(`(?:\\.|&[#\w]+;)$`)
)

// firstWord is the first run of letters and digits of a text.
func firstWord(text string) []byte {
	sign := func(c rune) bool { return !unicode.IsLetter(c) && !unicode.IsDigit(c) }
	word := strings.TrimLeftFunc(text, sign)
	if end := strings.IndexFunc(word, sign); end >= 0 {
		word = word[:end]
	}
	return []byte(word)
}

var entities = map[rune]string{'<': "|lt", '>': "|gt", '&': "|amp", '"': "|quot", '\'': "|apos", ' ': "|nbsp"}

// percent is a pattern for a character as an address writes it.
func percent(c rune) string {
	if c == ' ' {
		return `\+|%20`
	}
	var b strings.Builder
	for _, one := range []byte(string(c)) {
		fmt.Fprintf(&b, "%%(?i:%02x)", one)
	}
	return b.String()
}

// markers are the values of the edits that an answer may give back. In a series that goes
// from one program to another, they are what is tried.
func markers(edits []edit.Edit) (all [][]byte) {
	add := func(text string) {
		if text != "" && !strings.Contains(text, "{{") && !slices.ContainsFunc(all, func(one []byte) bool { return string(one) == text }) {
			all = append(all, []byte(text))
		}
	}
	for i := range edits {
		e := &edits[i]
		if e.Value.Kind() != '"' {
			continue
		}
		text := string(jsonText(e.Value))
		switch e.Part {
		case "query", "form", "json":
			add(text)
		case "body":
			values, err := url.ParseQuery(text)
			if err != nil {
				continue
			}
			for _, name := range slices.Sorted(maps.Keys(values)) {
				for _, value := range values[name] {
					add(value)
				}
			}
		}
	}
	return slices.DeleteFunc(all, func(one []byte) bool {
		letters := 0
		for _, c := range string(one) {
			if unicode.IsLetter(c) || unicode.IsDigit(c) {
				letters++
			}
		}
		return letters < leastLetters || letters == utf8.RuneCount(one) // a plain word is anywhere
	})
}

// edited says how an answer has the values of the edits. The reference has them too, so it
// says nothing of what is there by chance.
func (g *grouper) edited(p *sample) (all []string) {
	for _, value := range g.markers {
		_, sent := (&edit.Placed{After: []byte(url.QueryEscape(string(value)))}).Shown()
		r, found := g.reflected(sent, nil, p.body.Content, p.body.Cut, g.masked(value, false).Changed())
		if text := inPage + r.how; found && !slices.Contains(all, text) {
			all = append(all, text)
		}
	}
	return all
}

const byChance = " (short, so maybe by chance)"

// A reflection is a place of an answer that has the value sent.
type reflection struct {
	place, how string
	chance     bool // the value is short
}

// written says how a text has the signs of a value that end a text or an attribute, or is
// empty when the value has none.
func written(value, there []byte) string {
	var encoded, plain []string
	for _, sign := range []byte("<\"'") {
		switch {
		case bytes.IndexByte(value, sign) < 0:
		case bytes.IndexByte(there, sign) < 0:
			encoded = append(encoded, string(sign))
		default:
			plain = append(plain, string(sign))
		}
	}
	var all []string
	if len(encoded) > 0 {
		all = append(all, strings.Join(encoded, " ")+" encoded")
	}
	if len(plain) > 0 {
		all = append(all, strings.Join(plain, " ")+" as is")
	}
	if len(all) == 0 {
		return ""
	}
	return " (" + strings.Join(all, ", ") + ")"
}

// standsAlone reports whether a text has a value that is no part of a longer word or
// number, nor of a longer run of the same sign.
func standsAlone(text, value []byte) bool {
	word := func(c byte) bool {
		return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= utf8.RuneSelf
	}
	joined := func(edge, beside byte) bool { return edge == beside || word(edge) && word(beside) }
	for from := 0; ; {
		at := bytes.Index(text[from:], value)
		if at < 0 {
			return false
		}
		start, end := from+at, from+at+len(value)
		if (start == 0 || !joined(value[0], text[start-1])) && (end == len(text) || !joined(value[len(value)-1], text[end])) {
			return true
		}
		from = start + 1
	}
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
			if bytes.Equal(one, two) || form > 0 && bytes.Equal(one, va[form-1]) && bytes.Equal(two, vb[form-1]) {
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

// add puts an answer in its group, or in a new one. place is where the value of label went,
// or empty when the request goes to another program.
func (g *grouper) add(ctx context.Context, sent *Sequence, placed *edit.Placed, label, place string) error {
	p, err := g.sampleOf(ctx, sent, placed)
	if err != nil {
		return err
	}
	p.place = place
	at, shown := -1, []string(nil)
	for i, first := range g.pages {
		if g.varying != nil && i >= maxNoisyGroups && first.hash != p.hash {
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
	echoed := len(shown) > 0
	var chances []*chance
	if label != "" {
		if echoed && placed != nil && placed.Known && len(placed.After) == 0 {
			shown = nil // nothing is in any page
		}
		for _, r := range g.shows(p) {
			if i := slices.Index(shown, r.place); i >= 0 {
				shown[i] += r.how
			} else if r.chance {
				shown = append(shown, r.place+r.how+byChance)
				if _, sent := placed.Shown(); len(sent[0]) < minReflected {
					header, _ := strings.CutPrefix(r.place, inHeader)
					if r.place == inPage {
						header = ""
					}
					chances = append(chances, &chance{text: r.place + r.how + byChance, sent: sent, header: header})
				}
			} else {
				shown = append(shown, r.place+r.how)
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
	t := Tried{ID: p.exchange.ID, Value: label, Sent: g.sent(placed, label), Echoed: echoed, Shown: shown, WaitMS: p.exchange.WaitMS, WholeMS: p.exchange.WholeMS}
	if place == "" {
		t.Edited = g.edited(p)
	}
	if usual, took := g.pages[0].exchange.took(), p.exchange.took(); usual != nil && took != nil {
		t.Slow = *took >= *usual+1000 && *took >= *usual*3
	}
	g.answer.Groups[at].Tries = append(g.answer.Groups[at].Tries, t)
	for _, c := range chances {
		c.group, c.try = at, len(g.answer.Groups[at].Tries)-1
	}
	g.unlikely(p, chances)
	return nil
}

// sent is a value as it left, for one that had {}. Nothing is told of a cookie, a header, or
// what is hidden in the request.
func (g *grouper) sent(placed *edit.Placed, label string) string {
	if placed == nil || !placed.Kept || !placed.Known || placed.At < 0 || strings.HasPrefix(label, "cookie ") || strings.HasPrefix(label, "header ") {
		return ""
	}
	if g.masked(placed.Request, false).Hides(placed.At, placed.At+len(placed.After)) {
		return ""
	}
	return strings.ToValidUTF8(string(placed.After), "\uFFFD")
}

// finish says what each group has that the reference has not.
func (g *grouper) finish(ctx context.Context) error {
	reference := g.pages[0]
	if g.answer.Recorded {
		alone, places := 0, map[string]int{}
		for i, p := range g.pages {
			if tries := g.answer.Groups[i].Tries; i > 0 && p.place != "" && p.head == reference.head && len(tries) == 1 && len(tries[0].Shown) == 0 {
				alone++
				places[p.place]++
			}
		}
		// An answer that names the parameter is alone too, when each one has a single value.
		g.answer.Unsure = alone >= fewAlone && len(places) < alone
	}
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
		from, text := max(0, min(offset-before/2, len(content)-groupExcerpt)), firstText(content, p.exchange.Type)
		nothing := offset <= text // it has of the reference
		switch other := g.alikeUntil(i, len(g.pages), content); {
		case p.exchange.Status != reference.exchange.Status || p.exchange.Type != reference.exchange.Type:
			if nothing {
				from = readFrom(content, text, other)
			}
		// Another group would read the same. When both leave the reference further, the first
		// one says how.
		case other >= from+groupExcerpt && (nothing || g.alikeUntil(i, i, content) >= from+groupExcerpt):
			from = readFrom(content, text, other)
		}
		for from > 0 && !utf8.RuneStart(content[from]) {
			from--
		}
		group.Body = excerpt(content, from, groupExcerpt)
		group.Body.Encoding, group.Body.Problem = encoding, problem
	}
	return nil
}

// alikeUntil is how far an answer is like another group of its kind, among the first ones,
// in what the reader sees of it.
func (g *grouper) alikeUntil(i, among int, content []byte) int {
	p, same := g.pages[i], 0
	for j, other := range g.pages[:among] {
		if j == 0 || j == i || other.hash == p.hash || other.exchange.Status != p.exchange.Status || other.exchange.Type != p.exchange.Type {
			continue
		}
		a, b := p.body.Content, other.body.Content
		n := 0
		for n < len(a) && n < len(b) && a[n] == b[n] {
			n++
		}
		same = max(same, n)
	}
	if same == 0 {
		return 0
	}
	return min(g.masked(p.body.Content, p.body.Cut).Offset(same), len(content))
}

// readFrom is where to read an answer that others are like until same: at its first text, or
// where it leaves them when that is further.
func readFrom(content []byte, text, same int) int {
	if same-text <= groupExcerpt-before/2 {
		return text
	}
	if len(bytes.TrimSpace(content[same:])) == 0 { // it ends where the other goes on
		return max(text, len(content)-groupExcerpt)
	}
	// From the start of its line, or of its element.
	near := max(0, same-groupExcerpt/2)
	if at := bytes.LastIndexAny(content[near:same], "\n>"); at >= 0 {
		return near + at + 1
	}
	return same - before/2
}

// firstText is where the first text of a page is, what its head and its scripts have left
// out, or 0.
func firstText(content []byte, kind string) int {
	const most = 64 << 10
	if !strings.Contains(kind, "html") && !strings.Contains(kind, "xml") {
		return 0
	}
	z := html.NewTokenizer(bytes.NewReader(content[:min(len(content), most)]))
	z.AllowCDATA(true)
	inside := ""
	for at := 0; ; {
		token := z.Next()
		if token == html.ErrorToken {
			return 0
		}
		raw := z.Raw()
		size, blank := len(raw), len(raw)-len(bytes.TrimLeft(raw, " \t\r\n"))
		switch token {
		case html.TextToken:
			if inside == "" && blank < size {
				return at + blank
			}
		case html.StartTagToken:
			switch name, _ := z.TagName(); {
			case string(name) == "body":
				inside = ""
			case inside == "" && slices.Contains([]string{"head", "title", "script", "style"}, string(name)):
				inside = string(name)
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); string(name) == inside {
				inside = ""
			}
		}
		at += size
	}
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
