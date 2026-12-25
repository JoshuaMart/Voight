package service

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/engine"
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
	// View is "head" or "body".
	View string `json:"view,omitzero"`
	// From and Length select bytes of the view, of a side without views, or of the
	// value found by JSON. With Grep, From is the first place to show, and with
	// messages the number of the first one.
	From   int `json:"from,omitzero"`
	Length int `json:"length,omitzero"`
	// Grep looks for a text, ignoring the case of ASCII letters.
	Grep string `json:"grep,omitzero"`
	// JSON is the path of a value in a JSON body, such as user.roles[0].
	JSON string `json:"json,omitzero"`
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
	Interim  *Interim  `json:"interim,omitzero"`
	Response *Message  `json:"response,omitzero"`
	Leftover *Excerpt  `json:"leftover,omitzero"`
	// Connection is that of an exchange of the browser. That of a sequence is read
	// with it.
	Connection *BrowserConnection `json:"connection,omitzero"`
	// BrowserRequest and BrowserResponse are what the browser sent and received,
	// when a rule changed it.
	BrowserRequest  *BrowserForm `json:"browser_request,omitzero"`
	BrowserResponse *BrowserForm `json:"browser_response,omitzero"`
	Messages        *Messages    `json:"messages,omitzero"`
	// Matches are places found by Grep, and Found the number of all.
	Matches []Match `json:"matches,omitzero"`
	Found   *int    `json:"found,omitzero"`
	// Value is the one found by JSON.
	Value *Excerpt `json:"value,omitzero"`

	// Asked is what this answers, for whoever writes how to read on.
	Asked ReadRequest `json:"-"`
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
	Outgoing bool      `json:"outgoing"` // towards the target
	Kind     string    `json:"kind"`     // "text", "binary", "close", "ping", "pong"
	Size     int64     `json:"size"`
	Content  *Excerpt  `json:"content"`
}

func newWebSocketMessage(m store.Message, from, length int) WebSocketMessage {
	kinds := map[int]string{1: "text", 2: "binary", 8: "close", 9: "ping", 10: "pong"}
	v := WebSocketMessage{Number: m.Number, At: m.At, Outgoing: m.Outgoing, Kind: kinds[m.Opcode], Size: m.Size, Content: excerpt(m.Data, from, length)}
	if v.Kind == "" {
		v.Kind = fmt.Sprintf("opcode %d", m.Opcode)
	}
	v.Content.Problem = m.Problem
	if kept := int64(len(m.Data)); m.Size > kept {
		v.Content.Problem = strings.TrimPrefix(m.Problem+fmt.Sprintf("; only the first %d of %d bytes were kept", kept, m.Size), "; ")
	}
	return v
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
	View   string `json:"view,omitzero"` // absent for a side without views
	Offset int    `json:"offset"`        // in that view
	// Message is the number of the message where the text is, for that side.
	Message int   `json:"message,omitzero"`
	Around  Bytes `json:"around"`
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
	case r.Side == sideMessages && r.Message == 0 && r.Length != 0:
		return invalid("a length needs the number of a message")
	case asBytes && (r.View != "" || r.JSON != ""):
		return invalid("the side %q is bytes: it has no view and no JSON", r.Side)
	case r.View != "" && r.View != viewHead && r.View != viewBody:
		return invalid(`the view is "head" or "body"`)
	case selects > 1:
		return invalid("give one of a view, a text to find, and a JSON path")
	case r.From < 0 || r.Length < 0 || r.Length > maxLength:
		return invalid("the range starts at 0 or after, and has at most %d bytes", maxLength)
	case r.Length > 0 && r.Grep != "":
		return invalid("a text to find goes with a first place to show, and no length")
	case (r.From > 0 || r.Length > 0) && selects == 0 && !asBytes:
		return invalid(`a range needs a view: "head" or "body"`)
	}
	return nil
}

var errSide = invalid(`the side is "request", "response", "interim", "leftover", "messages", "browser-request" or "browser-response"`)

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
	leftover, err := p.store.Leftover(ctx, id)
	if err != nil {
		return nil, err
	}
	interim := newInterim(responses)
	sent, received, err := p.store.BrowserSide(ctx, id)
	if err != nil {
		return nil, err
	}
	messages, err := p.store.CountMessages(ctx, id)
	if err != nil {
		return nil, err
	}
	sides := []struct {
		name    string
		message *message
		view    **Message
	}{{sideRequest, req, &v.Request}, {sideResponse, resp, &v.Response}}
	length := r.Length
	if length == 0 {
		length = readBudget
	}

	switch {
	case r.Side == sideInterim && interim == nil, r.Side == sideLeftover && leftover == nil, r.Side == sideMessages && messages < max(r.Message, 1):
		return nil, invalid("%s has no %s", r.ID, strings.TrimSuffix(r.Side, "s"))
	case r.Side == sideBrowserRequest && sent == nil, r.Side == sideBrowserResponse && received == nil:
		return nil, invalid("%s has no %s of its own: no rule changed it", r.ID, r.Side)
	case r.Grep != "":
		v.Matches, v.Found = []Match{}, new(int)
		wanted := func(side string) bool { return r.Side == "" || r.Side == side }
		for _, side := range sides {
			if side.message != nil && wanted(side.name) {
				content, _, _ := side.message.content()
				v.grep(side.name, viewHead, side.message.head(), r)
				v.grep(side.name, viewBody, content, r)
			}
		}
		if interim != nil && wanted(sideInterim) {
			v.grep(sideInterim, "", interim.bytes, r)
		}
		if leftover != nil && wanted(sideLeftover) {
			v.grep(sideLeftover, "", leftover.Bytes, r)
		}
		if sent != nil && wanted(sideBrowserRequest) {
			v.grep(sideBrowserRequest, "", sent.Bytes, r)
		}
		if received != nil && wanted(sideBrowserResponse) {
			v.grep(sideBrowserResponse, "", received.Bytes, r)
		}
		if messages == 0 || !wanted(sideMessages) {
			return v, nil
		}
		return v, p.store.Messages(ctx, id, 1, func(m store.Message) bool {
			shown := len(v.Matches)
			v.grep(sideMessages, "", m.Data, r)
			for i := range v.Matches[shown:] {
				v.Matches[shown+i].Message = m.Number
			}
			return ctx.Err() == nil
		})
	case r.Side == sideBrowserRequest:
		v.BrowserRequest = browserForm(sent, false, r.From, length)
		return v, nil
	case r.Side == sideBrowserResponse:
		v.BrowserResponse = browserForm(received, true, r.From, length)
		return v, nil
	case r.Side == sideMessages && r.Message > 0:
		v.Messages = &Messages{Count: messages, Shown: []WebSocketMessage{}}
		return v, p.store.Messages(ctx, id, r.Message, func(m store.Message) bool {
			v.Messages.Shown = append(v.Messages.Shown, newWebSocketMessage(m, r.From, length))
			return false
		})
	case r.Side == sideMessages:
		v.Messages, err = p.messages(ctx, id, messages, r.From, readBudget)
		return v, err
	case r.Side == sideInterim:
		v.Interim = interim.view(r.From, length)
		return v, nil
	case r.Side == sideLeftover:
		v.Leftover = leftoverExcerpt(leftover, r.From, length)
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
		v.Value = excerpt(value, r.From, length)
		v.Value.Problem = problem
		return v, nil
	case r.View != "":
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
	if exchange.Sequence == 0 && exchange.Connection != 0 {
		connection, err := p.store.Connection(ctx, exchange.Connection)
		if err != nil {
			return nil, err
		}
		v.Connection = &BrowserConnection{Remote: connection.Remote, TLS: connection.TLS}
	}
	if r.Side == "" {
		if sent != nil {
			v.BrowserRequest = browserForm(sent, false, 0, headBudget/2)
		}
		if received != nil {
			v.BrowserResponse = browserForm(received, true, 0, headBudget/2)
		}
		if messages > 0 {
			if v.Messages, err = p.messages(ctx, id, messages, 1, answerBudget); err != nil {
				return nil, err
			}
		}
	}
	if r.Side != sideRequest {
		if interim != nil {
			v.Interim = interim.view(0, minExcerpt)
		}
		if leftover != nil {
			v.Leftover = leftoverExcerpt(leftover, 0, minExcerpt)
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

// messages returns those from a number, while they fit in a budget.
func (p *project) messages(ctx context.Context, id int64, count, from, budget int) (*Messages, error) {
	// line is what each one takes beside its content.
	const line = 60
	v := &Messages{Count: count, Shown: []WebSocketMessage{}}
	err := p.store.Messages(ctx, id, from, func(m store.Message) bool {
		shown := newWebSocketMessage(m, 0, minExcerpt)
		if budget -= shown.Content.Length() + line; budget < 0 && len(v.Shown) > 0 {
			return false
		}
		v.Shown = append(v.Shown, shown)
		return true
	})
	return v, err
}

func browserForm(stored *store.Request, response bool, from, length int) *BrowserForm {
	f := &BrowserForm{Excerpt: excerpt(stored.Bytes, from, length)}
	if kept := int64(len(stored.Bytes)); stored.Size > kept {
		f.Problem = fmt.Sprintf("only the first %d of %d bytes were kept", kept, stored.Size)
	}
	if response {
		parsed, _ := engine.ParseResponse(stored.Bytes, "")
		f.BodyUnchanged = !parsed.Complete && len(parsed.Body.Bytes) == 0
	} else {
		parsed, _ := engine.ParseRequest(stored.Bytes)
		f.BodyUnchanged = !parsed.Complete && len(parsed.Body.Bytes) == 0
	}
	return f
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

// interimHeads is the heads of the interim responses, one after the other.
type interimHeads struct {
	count   int
	bytes   []byte
	notices []Notice
}

func newInterim(responses []store.Response) *interimHeads {
	var all interimHeads
	for i := range responses {
		if !responses[i].Interim {
			continue
		}
		all.count++
		for _, n := range newNotices(newResponse(&responses[i]).Notices) {
			n.Offset += len(all.bytes)
			if at := slices.IndexFunc(all.notices, func(known Notice) bool { return known.Kind == n.Kind }); at >= 0 {
				all.notices[at].Count += n.Count
			} else {
				all.notices = append(all.notices, n)
			}
		}
		all.bytes = append(all.bytes, responses[i].Head...)
	}
	if all.count == 0 {
		return nil
	}
	return &all
}

func (h *interimHeads) view(from, length int) *Interim {
	return &Interim{Count: h.count, Heads: excerpt(h.bytes, from, length), Notices: h.notices}
}

// grep adds the places where the text is. It counts them all, and keeps some from
// the first one asked for.
func (v *Reading) grep(side, view string, data []byte, r ReadRequest) {
	const around = 60
	needle, haystack := lower([]byte(r.Grep)), lower(data)
	for at := 0; ; at += len(needle) {
		i := bytes.Index(haystack[at:], needle)
		if i < 0 {
			return
		}
		at += i
		if *v.Found++; *v.Found > r.From && len(v.Matches) < maxMatches {
			part := data[max(at-around, 0):min(at+len(needle)+around, len(data))]
			v.Matches = append(v.Matches, Match{Side: side, View: view, Offset: at, Around: NewBytes(part)})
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
//
// With the side "messages", message is the number of the one to return.
func (s *Service) Raw(ctx context.Context, id, side string, message int) (data []byte, cut bool, err error) {
	if (side == sideMessages) != (message > 0) {
		return nil, false, invalid("the side \"messages\" goes with the number of one of them, from 1")
	}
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
	case sideMessages:
		found := false
		err := p.store.Messages(ctx, number, message, func(m store.Message) bool {
			data, cut, found = m.Data, m.Size > int64(len(m.Data)), true
			return false
		})
		if err == nil && !found {
			return nil, false, &Error{Kind: KindNotFound, Message: fmt.Sprintf("%s has no message %d in this project", id, message)}
		}
		return data, cut, wrap(err, id)
	case sideBrowserRequest, sideBrowserResponse:
		if _, err := p.store.Exchange(ctx, number); err != nil {
			return nil, false, wrap(err, id)
		}
		form, received, err := p.store.BrowserSide(ctx, number)
		if err != nil {
			return nil, false, wrap(err, id)
		}
		if side == sideBrowserResponse {
			form = received
		}
		if form == nil {
			return nil, false, &Error{Kind: KindNotFound, Message: fmt.Sprintf("%s has no %s of its own: no rule changed it", id, side)}
		}
		return form.Bytes, form.Size > int64(len(form.Bytes)), nil
	case sideLeftover:
		leftover, err := p.store.Leftover(ctx, number)
		if err != nil {
			return nil, false, wrap(err, id)
		}
		if leftover == nil {
			return nil, false, &Error{Kind: KindNotFound, Message: id + " has no leftover in this project"}
		}
		return leftover.Bytes, leftover.Size > int64(len(leftover.Bytes)), nil
	case sideResponse, sideInterim, "":
		responses, err := p.store.Responses(ctx, number)
		if err != nil {
			return nil, false, wrap(err, id)
		}
		if side == sideInterim {
			interim := newInterim(responses)
			if interim == nil {
				return nil, false, &Error{Kind: KindNotFound, Message: id + " has no interim response in this project"}
			}
			return interim.bytes, false, nil
		}
		stored := finalResponse(responses)
		if stored == nil {
			return nil, false, &Error{Kind: KindNotFound, Message: id + " has no response in this project"}
		}
		return stored.Raw(), stored.BodySize > int64(len(stored.Body)), nil
	}
	return nil, false, errSide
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
