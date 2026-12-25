package service

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/internal/store"
)

// A ReadRequest asks for a part of an exchange, or for a sequence.
//
// Without View, an exchange gives both heads and the start of the bodies.
type ReadRequest struct {
	ID string `json:"id"` // e412, or s7
	// Side is "request" or "response". Both are read without it, except where only
	// one makes sense: then it is the response.
	Side string `json:"side,omitzero"`
	// View is "head" or "body".
	View string `json:"view,omitzero"`
	// From and Length select bytes of the view.
	From   int `json:"from,omitzero"`
	Length int `json:"length,omitzero"`
	// Grep looks for a text, ignoring the case of ASCII letters.
	Grep string `json:"grep,omitzero"`
	// JSON is the path of a value in a JSON body, such as user.roles[0].
	JSON string `json:"json,omitzero"`
}

const (
	sideRequest  = "request"
	sideResponse = "response"
	viewHead     = "head"
	viewBody     = "body"
)

const (
	// readBudget is what the content of an answer may take, about 2000 tokens.
	readBudget = 6000
	// headBudget is what each head may take beside bodies.
	headBudget = 2000
	// maxLength is what a caller may ask for at once.
	maxLength = 1 << 20
	// maxMatches bounds those shown.
	maxMatches = 20
)

// A Reading is the part asked for. It has a sequence or an exchange.
type Reading struct {
	Sequence *Sequence `json:"sequence,omitzero"`
	Exchange *Exchange `json:"exchange,omitzero"`
	Times    *Times    `json:"times,omitzero"`
	Notes    []Note    `json:"notes,omitempty"`
	Request  *Message  `json:"request,omitzero"`
	Interim  []Message `json:"interim,omitempty"`
	Response *Message  `json:"response,omitzero"`
	// Matches are the places found by Grep, and Found their number.
	Matches []Match `json:"matches,omitzero"`
	Found   *int    `json:"found,omitzero"`
	// Value is the one found by JSON.
	Value *Excerpt `json:"value,omitzero"`
}

// Times dates an exchange. Those unknown are absent.
type Times struct {
	RequestStart  time.Time `json:"request_start,omitzero"`
	RequestEnd    time.Time `json:"request_end,omitzero"`
	ResponseStart time.Time `json:"response_start,omitzero"`
	ResponseEnd   time.Time `json:"response_end,omitzero"`
}

// A Note is a comment.
type Note struct {
	Actor string    `json:"actor"`
	At    time.Time `json:"at"`
	Text  string    `json:"text"`
}

// A Message is a part of a request or of a response.
type Message struct {
	Head     *Excerpt `json:"head,omitzero"`
	Body     *Excerpt `json:"body,omitzero"`
	Size     int64    `json:"size"` // on the wire
	Complete bool     `json:"complete"`
	Notices  []Notice `json:"notices,omitempty"`
}

// A Match is a place where a text was found.
type Match struct {
	Side   string `json:"side"`
	View   string `json:"view"`
	Offset int    `json:"offset"` // in that view
	Around Bytes  `json:"around"`
}

// Read returns a part of an exchange, or a sequence.
func (s *Service) Read(ctx context.Context, r ReadRequest) (*Reading, error) {
	kind, id, err := parseID(r.ID)
	if err != nil {
		return nil, err
	}
	if err := r.check(kind); err != nil {
		return nil, err
	}
	ctx, p, release, err := s.use(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	if kind == 's' {
		sequence, err := p.sequence(ctx, id)
		if err != nil {
			return nil, err
		}
		return &Reading{Sequence: sequence}, nil
	}
	reading, err := p.read(ctx, id, r)
	return reading, wrap(err, r.ID)
}

func (r *ReadRequest) check(kind byte) error {
	selects := 0
	for _, given := range []bool{r.View != "", r.Grep != "", r.JSON != ""} {
		if given {
			selects++
		}
	}
	switch {
	case kind == 's' && (r.Side != "" || selects > 0 || r.From != 0 || r.Length != 0):
		return invalid("a sequence is read whole: read one of its exchanges for a part")
	case r.Side != "" && r.Side != sideRequest && r.Side != sideResponse:
		return invalid(`the side is "request" or "response"`)
	case r.View != "" && r.View != viewHead && r.View != viewBody:
		return invalid(`the view is "head" or "body"`)
	case selects > 1:
		return invalid("give one of a view, a text to find, and a JSON path")
	case r.From < 0 || r.Length < 0 || r.Length > maxLength:
		return invalid("the range starts at 0 or after, and has at most %d bytes", maxLength)
	case (r.From > 0 || r.Length > 0) && r.View == "":
		return invalid(`a range needs a view: "head" or "body"`)
	}
	return nil
}

func (p *project) read(ctx context.Context, id int64, r ReadRequest) (*Reading, error) {
	exchange, err := p.store.Exchange(ctx, id)
	if err != nil {
		return nil, err
	}
	line := newExchange(exchange)
	v := &Reading{Exchange: &line}
	responses, err := p.store.Responses(ctx, id)
	if err != nil {
		return nil, err
	}
	resp := final(responses)
	req, err := p.request(ctx, id, resp)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	sides := []struct {
		name    string
		message *message
		view    **Message
	}{{sideRequest, req, &v.Request}, {sideResponse, resp, &v.Response}}

	switch {
	case r.Grep != "":
		v.Matches, v.Found = []Match{}, new(int)
		for _, side := range sides {
			if side.message != nil && (r.Side == "" || r.Side == side.name) {
				v.grep(side.name, side.message, r.Grep)
			}
		}
		return v, nil
	case r.JSON != "":
		from := resp
		if r.Side == sideRequest {
			from = req
		}
		if from == nil {
			return nil, invalid("%s has no such message", r.ID)
		}
		content, _, problem := from.content()
		value, err := jsonValue(content, r.JSON)
		if err != nil {
			return nil, err
		}
		v.Value = excerpt(value, 0, readBudget)
		v.Value.Problem = problem
		return v, nil
	case r.View != "":
		length := r.Length
		if length == 0 {
			length = readBudget
		}
		for _, side := range sides {
			asked := r.Side == side.name || r.Side == "" && (r.View == viewHead || side.name == sideResponse)
			if side.message != nil && asked {
				*side.view = side.message.view(r.View, r.From, length)
			}
		}
		return v, nil
	}

	v.Times = &Times{}
	if req != nil {
		v.Times.RequestStart, v.Times.RequestEnd = req.start, req.end
	}
	if resp != nil {
		v.Times.ResponseStart, v.Times.ResponseEnd = resp.start, resp.end
	}
	notes, err := p.store.Notes(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, n := range notes {
		v.Notes = append(v.Notes, Note(n))
	}
	for i := range responses {
		if responses[i].Interim && len(v.Interim) < maxMatches {
			v.Interim = append(v.Interim, *newResponse(&responses[i]).view(viewHead, 0, minExcerpt))
		}
	}
	for _, side := range sides {
		if side.message == nil || r.Side != "" && r.Side != side.name {
			continue
		}
		budget := readBudget - 2*headBudget
		if r.Side != "" {
			budget = readBudget - headBudget
		}
		view := side.message.view(viewHead, 0, headBudget)
		view.Body = side.message.view(viewBody, 0, budget).Body
		*side.view = view
	}
	return v, nil
}

func (m *message) view(name string, from, length int) *Message {
	v := &Message{Size: m.size, Complete: m.Complete, Notices: newNotices(m.Notices)}
	if name == viewHead {
		v.Head = excerpt(m.head(), from, length)
		return v
	}
	content, encoding, problem := m.content()
	if len(content) > 0 || problem != "" {
		v.Body = excerpt(content, from, length)
		v.Body.Encoding, v.Body.Problem = encoding, problem
	}
	return v
}

func (v *Reading) grep(side string, m *message, text string) {
	const around = 60
	content, _, _ := m.content()
	needle := lower([]byte(text))
	for _, view := range []struct {
		name string
		data []byte
	}{{viewHead, m.head()}, {viewBody, content}} {
		haystack := lower(view.data)
		for at := 0; ; {
			i := bytes.Index(haystack[at:], needle)
			if i < 0 {
				break
			}
			at += i
			*v.Found++
			if len(v.Matches) < maxMatches {
				part := view.data[max(at-around, 0):min(at+len(needle)+around, len(view.data))]
				v.Matches = append(v.Matches, Match{Side: side, View: view.name, Offset: at, Around: NewBytes(part)})
			}
			at += len(needle)
		}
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

// jsonValue returns the bytes of the value at a path such as user.roles[0] or
// ["a.b"].c, untouched.
func jsonValue(document []byte, path string) ([]byte, error) {
	value := jsontext.Value(document)
	rest := strings.TrimPrefix(strings.TrimPrefix(path, "$"), ".")
	for done := ""; rest != ""; done = path[:len(path)-len(rest)] {
		var name string
		index := -1
		switch {
		case strings.HasPrefix(rest, `["`):
			quoted, err := strconv.QuotedPrefix(rest[1:])
			if err != nil || !strings.HasPrefix(rest[1+len(quoted):], "]") {
				return nil, invalid("the JSON path is malformed at %q", rest)
			}
			name, _ = strconv.Unquote(quoted)
			rest = rest[len(quoted)+2:]
		case rest[0] == '[':
			digits, after, found := strings.Cut(rest[1:], "]")
			n, err := strconv.Atoi(digits)
			if !found || err != nil || n < 0 {
				return nil, invalid("the JSON path is malformed at %q", rest)
			}
			index, rest = n, after
		default:
			end := strings.IndexAny(rest, ".[")
			if end < 0 {
				end = len(rest)
			}
			if end == 0 {
				return nil, invalid("the JSON path is malformed at %q", rest)
			}
			name, rest = rest[:end], rest[end:]
		}
		rest = strings.TrimPrefix(rest, ".")
		next, err := child(value, name, index)
		if err != nil {
			return nil, invalid("%s, after %q", err, done)
		}
		value = next
	}
	if !value.IsValid(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)) {
		return nil, invalid("the body is not JSON")
	}
	return bytes.TrimSpace(value), nil
}

func child(value jsontext.Value, name string, index int) (jsontext.Value, error) {
	lenient := json.JoinOptions(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	switch value.Kind() {
	case '{':
		if index >= 0 {
			return nil, errors.New("an object, not an array")
		}
		var fields map[string]jsontext.Value
		if err := json.Unmarshal(value, &fields, lenient); err != nil {
			return nil, errors.New("the body is not valid JSON")
		}
		if field, found := fields[name]; found {
			return field, nil
		}
		return nil, errors.New("no field named " + strconv.Quote(name))
	case '[':
		if index < 0 {
			return nil, errors.New("an array: give an index such as [0]")
		}
		var items []jsontext.Value
		if err := json.Unmarshal(value, &items, lenient); err != nil {
			return nil, errors.New("the body is not valid JSON")
		}
		if index >= len(items) {
			return nil, errors.New("an array of " + strconv.Itoa(len(items)) + " items")
		}
		return items[index], nil
	}
	return nil, errors.New("not an object nor an array")
}

// Raw returns the bytes of a side of an exchange as they were on the wire. cut
// is true when the end was not kept.
func (s *Service) Raw(ctx context.Context, id, side string) (data []byte, cut bool, err error) {
	number, err := parseExchangeID(id)
	if err != nil {
		return nil, false, err
	}
	ctx, p, release, err := s.use(ctx)
	if err != nil {
		return nil, false, err
	}
	defer release()
	switch side {
	case sideRequest:
		stored, err := p.store.Request(ctx, number)
		if err != nil {
			return nil, false, wrap(err, id)
		}
		return stored.Bytes, stored.Size > int64(len(stored.Bytes)), nil
	case sideResponse, "":
		responses, err := p.store.Responses(ctx, number)
		if err != nil {
			return nil, false, wrap(err, id)
		}
		stored := finalResponse(responses)
		if stored == nil {
			return nil, false, &Error{Kind: KindNotFound, Message: id + " has no response in this project"}
		}
		return stored.Raw(), stored.BodySize > int64(len(stored.Body)), nil
	}
	return nil, false, invalid(`the side is "request" or "response"`)
}

// A NoteRequest comments or tags an exchange.
type NoteRequest struct {
	ID    string   `json:"id"`
	Text  string   `json:"text,omitzero"`
	Tag   []string `json:"tag,omitempty"`
	Untag []string `json:"untag,omitempty"`
}

// Note adds a comment and tags to an exchange, and returns its line.
func (s *Service) Note(ctx context.Context, actor string, r NoteRequest) (*Exchange, error) {
	id, err := parseExchangeID(r.ID)
	if err != nil {
		return nil, err
	}
	if r.Text == "" && len(r.Tag) == 0 && len(r.Untag) == 0 {
		return nil, invalid("give a text, or a tag to add or remove")
	}
	for _, tag := range r.Tag {
		if tag == "" || len(tag) > 100 || strings.ContainsAny(tag, " \t\r\n,") {
			return nil, invalid("%q cannot be a tag: it is one word, without a comma", tag)
		}
	}
	ctx, p, release, err := s.use(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := p.store.Annotate(id, actor, store.Annotation{Text: r.Text, Tag: r.Tag, Untag: r.Untag}); err != nil {
		return nil, wrap(err, r.ID)
	}
	e, err := p.store.Exchange(ctx, id)
	if err != nil {
		return nil, wrap(err, r.ID)
	}
	line := newExchange(e)
	return &line, nil
}
