package service

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/internal/jsonpath"
	"github.com/JoshuaMart/voight/internal/store"
)

// A ReadRequest asks for a part of an exchange, or for a sequence.
//
// Without View, an exchange gives both heads and the start of the bodies.
type ReadRequest struct {
	ID string `json:"id"` // e412, or s7
	// Side is "request" or "response". Both are read without it, except where only
	// one makes sense: then it is the response. Two others are read as bytes:
	// "interim", the heads of the interim responses one after the other, and
	// "leftover", what came after the last response asked for. So are
	// "browser-request" and "browser-response", what the browser sent or received
	// when a rule changed it. "messages" are those of a WebSocket.
	Side string `json:"side,omitzero"`
	// Message is the number of one of the messages, to read it alone.
	Message int `json:"message,omitzero"`
	// View is "head", "body", or "links" for where the page of the response leads.
	View string `json:"view,omitzero"`
	// From and Length select bytes of the view, of a side without views, or of the
	// value found by JSON. With Grep, From is the first place to show and Length how many
	// bytes to show on each side of one. With messages, From is the number of the first.
	// With links, From is the first one, and Length about how long the answer may be.
	From   int `json:"from,omitzero"`
	Length int `json:"length,omitzero"`
	// Grep looks for a text, ignoring the case of ASCII letters.
	Grep string `json:"grep,omitzero"`
	// Regexp says that Grep is a regular expression.
	Regexp bool `json:"regexp,omitzero"`
	// JSON is the path of a value in a JSON body, such as user.roles[0].
	JSON string `json:"json,omitzero"`
}

// Asks implements [Asker].
func (r ReadRequest) Asks() (about, what string) {
	var w words
	if part := strings.TrimSpace(r.Side + " " + r.View); part != "" {
		w.add("%s", brief(part))
	}
	w.number("message", int64(r.Message))
	w.value("grep", r.Grep)
	w.flag("regexp", r.Regexp)
	w.value("json", r.JSON)
	w.number("from", int64(r.From))
	w.number("length", int64(r.Length))
	return r.ID, w.String()
}

const (
	sideRequest         = "request"
	sideResponse        = "response"
	sideInterim         = "interim"
	sideLeftover        = "leftover"
	sideBrowserRequest  = "browser-request"
	sideBrowserResponse = "browser-response"
	sideMessages        = "messages"
	viewHead            = "head"
	viewBody            = "body"
)

const (
	// readBudget is what the content of an answer may take, about 2000 tokens.
	readBudget = 6000
	// headBudget is what each head may take beside bodies.
	headBudget = 2000
	// maxLength is what a caller may ask for at once.
	maxLength = 1 << 20
	// maxMatches bounds those shown, defaultAround is what is shown on each side of one, and
	// maxGrepAround what a caller may ask for. A long match is cut to maxMatched.
	maxMatches = 20
	// maxLonger is how much longer the extract of several places may be than that of one.
	maxLonger     = 600
	defaultAround = 60
	maxGrepAround = 2000
	maxMatched    = 400
	// maxChain bounds the exchanges that lead to a replay. The last one says what it
	// replays itself.
	maxChain = 10
)

// A Reading is the part asked for. It has a sequence or an exchange.
type Reading struct {
	Sequence *Sequence `json:"sequence,omitzero"`
	Exchange *Exchange `json:"exchange,omitzero"`
	Times    *Times    `json:"times,omitzero"`
	// Chain is what the exchange replays, the closest first, up to the original.
	Chain []Exchange `json:"chain,omitempty"`
	// Secrets are the names replaced by their values in the request.
	Secrets []string `json:"secrets,omitempty"`
	// Hooks are those whose addresses are in the request.
	Hooks     []Hook   `json:"hooks,omitempty"`
	MoreHooks int      `json:"more_hooks,omitzero"`
	Notes     []Note   `json:"notes,omitempty"`
	Request   *Message `json:"request,omitzero"`
	Interim   *Interim `json:"interim,omitzero"`
	Response  *Message `json:"response,omitzero"`
	Leftover  *Excerpt `json:"leftover,omitzero"`
	// Connection is that of an exchange of the browser. That of a sequence is read
	// with it.
	Connection *BrowserConnection `json:"connection,omitzero"`
	// BrowserRequest and BrowserResponse are what the browser sent and received,
	// when a rule changed it.
	BrowserRequest  *BrowserForm `json:"browser_request,omitzero"`
	BrowserResponse *BrowserForm `json:"browser_response,omitzero"`
	Messages        *Messages    `json:"messages,omitzero"`
	// Matches are places found by Grep, Found the number of all, and Next the first one
	// left when some are.
	Matches []Match `json:"matches,omitzero"`
	Found   *int    `json:"found,omitzero"`
	Next    int     `json:"next,omitzero"`
	// Value is the one found by JSON.
	Value *Excerpt `json:"value,omitzero"`
	// Links are those of a page.
	Links *Links `json:"links,omitzero"`

	// Asked is what this answers, for whoever writes how to read on.
	Asked ReadRequest `json:"-" mask:"-"`
}

// A BrowserConnection is a connection to a target opened for the browser.
type BrowserConnection struct {
	Remote string     `json:"remote"`
	TLS    *store.TLS `json:"tls,omitzero"`
}

// A BrowserForm is a message as the browser sent or received it. BodyUnchanged is
// true when only the head differs: the body is not repeated.
type BrowserForm struct {
	*Excerpt
	BodyUnchanged bool `json:"body_unchanged,omitzero"`
}

// Messages are some of those of a WebSocket.
type Messages struct {
	Count int                `json:"count"` // of all
	Shown []WebSocketMessage `json:"shown"`
}

// A WebSocketMessage is a message, or a control frame.
type WebSocketMessage struct {
	Number   int       `json:"number"`
	At       time.Time `json:"at"`
	Outgoing bool      `json:"outgoing"`      // towards the target
	Kind     string    `json:"kind" mask:"-"` // "text", "binary", "close", "ping", "pong"
	Size     int64     `json:"size"`
	Content  *Excerpt  `json:"content"`
}

// Interim is the heads of the interim responses, one after the other.
type Interim struct {
	Count   int      `json:"count"`
	Heads   *Excerpt `json:"heads"`
	Notices []Notice `json:"notices,omitempty"` // their offsets are in all the heads
}

// Times dates an exchange. Those unknown are absent.
type Times struct {
	RequestStart  time.Time `json:"request_start,omitzero"`
	RequestEnd    time.Time `json:"request_end,omitzero"`
	ResponseStart time.Time `json:"response_start,omitzero"`
	ResponseEnd   time.Time `json:"response_end,omitzero"`
}

// A Message is a part of a request or of a response.
type Message struct {
	Head     *Excerpt `json:"head,omitzero"`
	Body     *Excerpt `json:"body,omitzero"`
	Size     int64    `json:"size"` // on the wire
	Complete bool     `json:"complete"`
	// Empty is true when the body was asked for, and there is none.
	Empty   bool     `json:"empty,omitzero"`
	Notices []Notice `json:"notices,omitempty"`
}

// A Match is a place where a text was found.
type Match struct {
	Side   string `json:"side" mask:"-"`
	View   string `json:"view,omitzero" mask:"-"` // absent for a side without views
	Offset int    `json:"offset"`                 // in that view
	// Message is the number of the message where the text is, for that side.
	Message int   `json:"message,omitzero"`
	Around  Bytes `json:"around"`
	// Same is how many of the next places have the same bytes around: they are not
	// repeated.
	Same int `json:"same,omitzero"`
	// Here is how many of them are in Around, which goes on while they are close.
	Here int `json:"here,omitzero"`
}

// Read returns a part of an exchange, or a sequence.
func (s *Service) Read(ctx context.Context, actor string, r ReadRequest) (answer *Reading, err error) {
	kind, id, err := parseID(r.ID)
	if err != nil {
		return nil, err
	}
	if err := r.check(kind); err != nil {
		return nil, err
	}
	ctx, p, done, err := enter(ctx, s, actor, &answer, &err)
	if err != nil {
		return nil, err
	}
	defer done()
	if kind == 's' {
		sequence, err := p.sequence(ctx, id)
		if err != nil {
			return nil, err
		}
		return &Reading{Sequence: sequence}, nil
	}
	reading, err := p.read(ctx, id, r)
	if err != nil {
		return nil, wrap(err, r.ID)
	}
	reading.Asked = r
	return reading, nil
}

func (r *ReadRequest) check(kind byte) error {
	selects := 0
	for _, given := range []bool{r.View != "", r.Grep != "", r.JSON != ""} {
		if given {
			selects++
		}
	}
	asBytes := slices.Contains([]string{sideInterim, sideLeftover, sideBrowserRequest, sideBrowserResponse, sideMessages}, r.Side)
	switch {
	case kind == 's' && (r.Side != "" || selects > 0 || r.From != 0 || r.Length != 0):
		return invalid("a sequence is read whole: read one of its exchanges for a part")
	case r.Side != "" && r.Side != sideRequest && r.Side != sideResponse && !asBytes:
		return errSide
	case r.Message != 0 && (r.Side != sideMessages || r.Message < 0 || r.Grep != ""):
		return invalid("the number of a message, from 1, goes with the side \"messages\" and no text to find")
	case r.Regexp && r.Grep == "":
		return invalid("a regular expression goes in the text to find")
	case r.Grep != "" && r.Length > maxGrepAround:
		return invalid("%d bytes at most are shown on each side of a place", maxGrepAround)
	case r.Side == sideMessages && r.Message == 0 && r.Length != 0 && r.Grep == "":
		return invalid("a length needs the number of a message")
	case asBytes && (r.View != "" || r.JSON != ""):
		return invalid("the side %q is bytes: it has no view and no JSON", r.Side)
	case r.View != "" && r.View != viewHead && r.View != viewBody && r.View != viewLinks:
		return invalid(`the view is "head", "body" or "links"`)
	case r.View == viewLinks && r.Side == sideRequest:
		return invalid("the links are those of a response")
	case selects > 1:
		return invalid("give one of a view, a text to find, and a JSON path")
	case r.From < 0 || r.Length < 0 || r.Length > maxLength:
		return invalid("the range starts at 0 or after, and has at most %d bytes", maxLength)
	case (r.From > 0 || r.Length > 0) && selects == 0 && !asBytes:
		return invalid(`a range needs a view: "head" or "body"`)
	}
	return nil
}

var errSide = invalid(`the side is "request", "response", "interim", "leftover", "messages", "browser-request" or "browser-response"`)

// read answers a selection, or describes the whole.
func (p *reader) read(ctx context.Context, id int64, r ReadRequest) (*Reading, error) {
	s, err := p.sides(ctx, id)
	if err != nil {
		return nil, err
	}
	line := newExchange(s.exchange)
	v := &Reading{Exchange: &line}
	length := r.Length
	if length == 0 {
		length = readBudget
	}
	switch {
	case r.Side == sideInterim && s.interim == nil, r.Side == sideLeftover && s.leftover == nil, r.Side == sideMessages && s.messages < max(r.Message, 1):
		return nil, invalid("%s has no %s", r.ID, strings.TrimSuffix(r.Side, "s"))
	case r.Side == sideBrowserRequest && s.sent == nil, r.Side == sideBrowserResponse && s.received == nil:
		return nil, invalid("%s has no %s of its own: no rule changed it", r.ID, r.Side)
	case r.Grep != "":
		return v, p.grepSides(ctx, s, v, r)
	case r.Side == sideBrowserRequest:
		v.BrowserRequest = p.browserForm(s.sent, false, r.From, length)
	case r.Side == sideBrowserResponse:
		v.BrowserResponse = p.browserForm(s.received, true, r.From, length)
	case r.Side == sideMessages && r.Message > 0:
		v.Messages = &Messages{Count: s.messages, Shown: []WebSocketMessage{}}
		return v, p.store.Messages(ctx, id, r.Message, func(m store.Message) bool {
			v.Messages.Shown = append(v.Messages.Shown, p.webSocketMessage(m, r.From, length))
			return false
		})
	case r.Side == sideMessages:
		v.Messages, err = p.messages(ctx, id, s.messages, r.From, readBudget)
		return v, err
	case r.Side == sideInterim:
		v.Interim = s.interim.view(r.From, length)
	case r.Side == sideLeftover:
		v.Leftover = p.leftoverExcerpt(s.leftover, r.From, length)
	case r.JSON != "":
		from := s.response
		if r.Side == sideRequest {
			from = s.request
		}
		if from == nil {
			return nil, invalid("%s has no such message", r.ID)
		}
		if v.Value, err = p.jsonExcerpt(from, r.JSON, r.From, length); err != nil {
			return nil, err
		}
	case r.View == viewLinks:
		v.Links, err = p.links(ctx, s.exchange, s.response, r.From, length)
		return v, err
	case r.View != "":
		for _, side := range s.main(v) {
			if r.Side == side.name || r.Side == "" && (r.View == viewHead || side.name == sideResponse) {
				*side.view = p.view(side.message, r.View, r.From, length)
			}
		}
	default:
		if err := p.overview(ctx, s, v, r.Side); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// jsonExcerpt is a part of a value in the body of a message.
func (p *reader) jsonExcerpt(m *message, path string, from, length int) (*Excerpt, error) {
	content, _, problem := m.content()
	place, err := jsonValue(content, path)
	if missing := (*jsonpath.NoField)(nil); errors.As(err, &missing) {
		return nil, invalid("%s%s", err, among(missing.Children, p.masked(content, false).Hides))
	}
	if err != nil {
		return nil, err
	}
	// A secret may be a number, whose label is no JSON: it is masked last.
	// The content comes first: it teaches the names of the values that it has.
	whole, value := p.masked(content, false), content[place.Start:place.End]
	if !p.masked(value, false).Changed() && whole.Hides(place.Start, place.End) {
		return nil, invalid("the value at %s is a piece of a secret", path)
	}
	v := excerpt(p.text(value, false), from, length)
	v.Problem = problem
	return v, nil
}

// overview describes the exchange, with the start of each side, or of the one asked for.
func (p *reader) overview(ctx context.Context, s *sides, v *Reading, only string) (err error) {
	id := s.exchange.ID
	if v.Hooks, v.MoreHooks, err = p.hooksOf(ctx, store.HookFilter{Exchange: id}); err != nil {
		return err
	}
	if v.Secrets, _, err = p.named(ctx, id); err != nil {
		return err
	}
	for base := s.exchange.Base; base != 0 && len(v.Chain) < maxChain; {
		e, err := p.store.Exchange(ctx, base)
		if err != nil {
			return err
		}
		v.Chain = append(v.Chain, newExchange(e))
		base = e.Base
	}
	v.Times = &Times{}
	if s.request != nil {
		v.Times.RequestStart, v.Times.RequestEnd = s.request.start, s.request.end
	}
	if s.response != nil {
		v.Times.ResponseStart, v.Times.ResponseEnd = s.response.start, s.response.end
	}
	notes, err := p.store.Notes(ctx, id)
	if err != nil {
		return err
	}
	for _, n := range notes {
		v.Notes = append(v.Notes, Note(n))
	}
	if s.exchange.Sequence == 0 && s.exchange.Connection != 0 {
		connection, err := p.store.Connection(ctx, s.exchange.Connection)
		if err != nil {
			return err
		}
		v.Connection = &BrowserConnection{Remote: connection.Remote, TLS: connection.TLS}
	}
	if only == "" {
		if s.sent != nil {
			v.BrowserRequest = p.browserForm(s.sent, false, 0, headBudget/2)
		}
		if s.received != nil {
			v.BrowserResponse = p.browserForm(s.received, true, 0, headBudget/2)
		}
		if s.messages > 0 {
			if v.Messages, err = p.messages(ctx, id, s.messages, 1, answerBudget); err != nil {
				return err
			}
		}
	}
	if only != sideRequest {
		if s.interim != nil {
			v.Interim = s.interim.view(0, minExcerpt)
		}
		if s.leftover != nil {
			v.Leftover = p.leftoverExcerpt(s.leftover, 0, minExcerpt)
		}
	}
	for _, side := range s.main(v) {
		if only != "" && only != side.name {
			continue
		}
		budget := readBudget - 2*headBudget
		if only != "" {
			budget = readBudget - headBudget
		}
		view := p.view(side.message, viewHead, 0, headBudget)
		body := p.view(side.message, viewBody, 0, budget)
		view.Body, view.Empty = body.Body, body.Empty
		*side.view = view
	}
	return nil
}

func (r *reader) view(m *message, name string, from, length int) *Message {
	v := &Message{Size: m.size, Complete: m.Complete, Notices: r.notices(m)}
	if name == viewHead {
		v.Head = excerpt(r.head(m), from, length)
		return v
	}
	content, encoding, problem := r.body(m)
	if len(content) > 0 || problem != "" {
		v.Body = excerpt(content, from, length)
		v.Body.Encoding, v.Body.Problem, v.Body.Wire = encoding, problem, m.onWire(encoding)
	}
	v.Empty = len(content) == 0 && problem == "" && m.Complete
	return v
}

// A finder looks for a text in the parts of an exchange, one after the other. It counts
// all the places, and keeps some from the first one asked for.
type finder struct {
	to      *Reading
	from    int
	around  int
	needle  []byte
	pattern *regexp.Regexp // in place of needle
	known   map[string]int // the place of a match in Matches, by where it is and what is around
	budget  int
	full    bool
}

func newFinder(to *Reading, r ReadRequest) (*finder, error) {
	to.Matches, to.Found = []Match{}, new(int)
	f := &finder{to: to, from: r.From, around: cmp.Or(r.Length, defaultAround), needle: lower([]byte(r.Grep)), known: map[string]int{}, budget: readBudget}
	if r.Regexp {
		var err error
		if f.pattern, err = regexp.Compile("(?i)" + r.Grep); err != nil {
			return nil, invalid("the regular expression is not valid: %s", strings.TrimPrefix(err.Error(), "error parsing regexp: "))
		}
	}
	return f, nil
}

// places gives the start and the end of each match. One that is empty finds nothing.
func (f *finder) places(data []byte) iter.Seq2[int, int] {
	return func(yield func(int, int) bool) {
		if f.pattern != nil {
			for _, place := range f.pattern.FindAllIndex(data, -1) {
				if place[0] < place[1] && !yield(place[0], place[1]) {
					return
				}
			}
			return
		}
		haystack := lower(data)
		for at := 0; ; at += len(f.needle) {
			i := bytes.Index(haystack[at:], f.needle)
			if i < 0 {
				return
			}
			if at += i; !yield(at, at+len(f.needle)) {
				return
			}
		}
	}
}

// look finds the text in one part.
func (f *finder) look(side, view string, data []byte) {
	// The last extract is data[start:shown].
	last, start, shown := -1, 0, 0
	for at, end := range f.places(data) {
		number := *f.to.Found
		if *f.to.Found++; number < f.from || f.full {
			continue
		}
		from, until := max(at-f.around, 0), min(min(end, at+maxMatched)+f.around, len(data))
		key := side + " " + view + " " + string(data[from:until])
		if same, seen := f.known[key]; seen {
			f.to.Matches[same].Same++
			continue
		}
		if last >= 0 && from < shown { // it is in the last extract, or goes on from there
			more := max(until-shown, 0)
			if until-start <= 2*f.around+maxLonger && more <= f.budget {
				f.budget -= more
				shown = max(shown, until)
				f.known[key] = last
				f.to.Matches[last].Here++
				f.to.Matches[last].Around = NewBytes(data[start:shown])
				continue
			}
			from = min(shown, at)
		}
		part := data[from:until]
		if len(f.to.Matches) == maxMatches || len(f.to.Matches) > 0 && f.budget < len(part) {
			f.full, f.to.Next = true, number
			continue
		}
		f.budget -= len(part)
		f.known[key] = len(f.to.Matches)
		last, start, shown = len(f.to.Matches), from, until
		f.to.Matches = append(f.to.Matches, Match{Side: side, View: view, Offset: at, Around: NewBytes(part)})
	}
}

// lower copies bytes with the ASCII letters in lower case. It keeps the offsets.
func lower(data []byte) []byte {
	out := make([]byte, len(data))
	for i, c := range data {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		out[i] = c
	}
	return out
}

// among lists the names that an object has, in place of the one that it has not. A name that
// touches a secret is only counted, and so is a long one: a part of it would not be known as
// one.
func among(children []jsonpath.Child, hides func(start, end int) bool) string {
	const most, longest = 12, 40
	if len(children) == 0 {
		return ": the object is empty"
	}
	var names []string
	left := 0
	for _, c := range children {
		switch name := strconv.Quote(c.Name); {
		case slices.Contains(names, name):
		case len(names) == most || len(name) > longest || hides(c.From, c.Start):
			left++
		default:
			names = append(names, name)
		}
	}
	switch {
	case len(names) == 0:
		return fmt.Sprintf(": it has %d, not shown", left)
	case left > 0:
		return fmt.Sprintf(": there are %s and %d more", strings.Join(names, ", "), left)
	}
	return ": there are " + strings.Join(names, ", ")
}

// jsonValue finds the value at a path such as user.roles[0] or
// ["a.b"].c. The last one counts when a name comes twice, as for most
// parsers.
func jsonValue(document []byte, path string) (place jsonpath.Place, err error) {
	steps, err := jsonpath.Parse(path)
	if err != nil {
		return place, invalid("%s", err)
	}
	places, err := jsonpath.Find(document, steps)
	if err != nil {
		if missing := (*jsonpath.NoField)(nil); errors.As(err, &missing) {
			return place, err // the caller knows which names may be shown
		}
		return place, invalid("%s", err)
	}
	return places[len(places)-1], nil
}
