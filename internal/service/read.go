package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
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
	// Matches are places found by Grep, and Found the number of all.
	Matches []Match `json:"matches,omitzero"`
	Found   *int    `json:"found,omitzero"`
	// Value is the one found by JSON.
	Value *Excerpt `json:"value,omitzero"`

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

func (r *reader) webSocketMessage(m store.Message, from, length int) WebSocketMessage {
	kinds := map[int]string{1: "text", 2: "binary", 8: "close", 9: "ping", 10: "pong"}
	v := WebSocketMessage{Number: m.Number, At: m.At, Outgoing: m.Outgoing, Kind: kinds[m.Opcode], Size: m.Size, Content: excerpt(r.messageData(m), from, length)}
	if v.Kind == "" {
		v.Kind = fmt.Sprintf("opcode %d", m.Opcode)
	}
	v.Content.Problem = m.Problem
	if kept := int64(len(m.Data)); m.Size > kept {
		v.Content.Problem = strings.TrimPrefix(m.Problem+fmt.Sprintf("; only the first %d of %d bytes were kept", kept, m.Size), "; ")
	}
	return v
}

func (r *reader) messageData(m store.Message) []byte {
	return r.text(m.Data, m.Size > int64(len(m.Data)) || m.Problem != "")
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
	Actor string    `json:"actor" mask:"-"`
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
	Side   string `json:"side" mask:"-"`
	View   string `json:"view,omitzero" mask:"-"` // absent for a side without views
	Offset int    `json:"offset"`                 // in that view
	// Message is the number of the message where the text is, for that side.
	Message int   `json:"message,omitzero"`
	Around  Bytes `json:"around"`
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
	ctx, p, release, err := s.useFor(ctx, actor)
	if err != nil {
		return nil, err
	}
	defer release()
	defer show(p, &answer, &err)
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

func (p *reader) read(ctx context.Context, id int64, r ReadRequest) (*Reading, error) {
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
	interim := p.interim(responses)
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
				content, _, _ := p.body(side.message)
				v.grep(side.name, viewHead, p.head(side.message), r)
				v.grep(side.name, viewBody, content, r)
			}
		}
		if interim != nil && wanted(sideInterim) {
			v.grep(sideInterim, "", interim.bytes, r)
		}
		if leftover != nil && wanted(sideLeftover) {
			data, _ := p.leftover(leftover)
			v.grep(sideLeftover, "", data, r)
		}
		if sent != nil && wanted(sideBrowserRequest) {
			v.grep(sideBrowserRequest, "", p.form(sent, false), r)
		}
		if received != nil && wanted(sideBrowserResponse) {
			v.grep(sideBrowserResponse, "", p.form(received, true), r)
		}
		if messages == 0 || !wanted(sideMessages) {
			return v, nil
		}
		return v, p.store.Messages(ctx, id, 1, func(m store.Message) bool {
			shown := len(v.Matches)
			v.grep(sideMessages, "", p.messageData(m), r)
			for i := range v.Matches[shown:] {
				v.Matches[shown+i].Message = m.Number
			}
			return ctx.Err() == nil
		})
	case r.Side == sideBrowserRequest:
		v.BrowserRequest = p.browserForm(sent, false, r.From, length)
		return v, nil
	case r.Side == sideBrowserResponse:
		v.BrowserResponse = p.browserForm(received, true, r.From, length)
		return v, nil
	case r.Side == sideMessages && r.Message > 0:
		v.Messages = &Messages{Count: messages, Shown: []WebSocketMessage{}}
		return v, p.store.Messages(ctx, id, r.Message, func(m store.Message) bool {
			v.Messages.Shown = append(v.Messages.Shown, p.webSocketMessage(m, r.From, length))
			return false
		})
	case r.Side == sideMessages:
		v.Messages, err = p.messages(ctx, id, messages, r.From, readBudget)
		return v, err
	case r.Side == sideInterim:
		v.Interim = interim.view(r.From, length)
		return v, nil
	case r.Side == sideLeftover:
		v.Leftover = p.leftoverExcerpt(leftover, r.From, length)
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
		place, err := jsonValue(content, r.JSON)
		if err != nil {
			return nil, err
		}
		// A secret may be a number, whose label is no JSON: it is masked last.
		// The content comes first: it teaches the names of the values that it has.
		whole, value := p.masked(content, false), content[place.Start:place.End]
		if !p.masked(value, false).Changed() && whole.Hides(place.Start, place.End) {
			return nil, invalid("the value at %s is a piece of a secret", r.JSON)
		}
		v.Value = excerpt(p.text(value, false), r.From, length)
		v.Value.Problem = problem
		return v, nil
	case r.View != "":
		for _, side := range sides {
			asked := r.Side == side.name || r.Side == "" && (r.View == viewHead || side.name == sideResponse)
			if side.message != nil && asked {
				*side.view = p.view(side.message, r.View, r.From, length)
			}
		}
		return v, nil
	}

	if v.Hooks, v.MoreHooks, err = p.hooksOf(ctx, store.HookFilter{Exchange: id}); err != nil {
		return nil, err
	}
	if v.Secrets, _, err = p.named(ctx, id); err != nil {
		return nil, err
	}
	for base := exchange.Base; base != 0 && len(v.Chain) < maxChain; {
		e, err := p.store.Exchange(ctx, base)
		if err != nil {
			return nil, err
		}
		v.Chain = append(v.Chain, newExchange(e))
		base = e.Base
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
			v.BrowserRequest = p.browserForm(sent, false, 0, headBudget/2)
		}
		if received != nil {
			v.BrowserResponse = p.browserForm(received, true, 0, headBudget/2)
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
			v.Leftover = p.leftoverExcerpt(leftover, 0, minExcerpt)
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
		view := p.view(side.message, viewHead, 0, headBudget)
		view.Body = p.view(side.message, viewBody, 0, budget).Body
		*side.view = view
	}
	return v, nil
}

// messages returns those from a number, while they fit in a budget.
func (p *reader) messages(ctx context.Context, id int64, count, from, budget int) (*Messages, error) {
	// line is what each one takes beside its content.
	const line = 60
	v := &Messages{Count: count, Shown: []WebSocketMessage{}}
	err := p.store.Messages(ctx, id, from, func(m store.Message) bool {
		shown := p.webSocketMessage(m, 0, minExcerpt)
		if budget -= shown.Content.Length() + line; budget < 0 && len(v.Shown) > 0 {
			return false
		}
		v.Shown = append(v.Shown, shown)
		return true
	})
	return v, err
}

func (v *reader) browserForm(stored *store.Request, response bool, from, length int) *BrowserForm {
	f := &BrowserForm{Excerpt: excerpt(v.form(stored, response), from, length)}
	if kept := int64(len(stored.Bytes)); stored.Size > kept {
		f.Problem = fmt.Sprintf("only the first %d of %d bytes were kept", kept, stored.Size)
	}
	if response {
		parsed := parseResponse(stored.Bytes, stored.Listing, "")
		f.BodyUnchanged = !parsed.Complete && len(parsed.Body.Bytes) == 0
	} else {
		parsed := parseRequest(stored.Bytes, stored.Listing)
		f.BodyUnchanged = !parsed.Complete && len(parsed.Body.Bytes) == 0
	}
	return f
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

func (v *reader) interim(responses []store.Response) *interimHeads {
	var all interimHeads
	for i := range responses {
		if !responses[i].Interim {
			continue
		}
		all.count++
		head := v.masked(responses[i].Head, false)
		for _, n := range newNotices(newResponse(&responses[i]).Notices) {
			n.Offset = head.Offset(n.Offset) + len(all.bytes)
			if at := slices.IndexFunc(all.notices, func(known Notice) bool { return known.Kind == n.Kind }); at >= 0 {
				all.notices[at].Count += n.Count
			} else {
				all.notices = append(all.notices, n)
			}
		}
		all.bytes = append(all.bytes, head.Bytes...)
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
		return place, invalid("%s", err)
	}
	return places[len(places)-1], nil
}

// Raw is the bytes of a side of an exchange as they were on the wire.
type Raw struct {
	Data []byte
	// Cut is true when the end was not kept.
	Cut bool
	// Note says why the bytes are not the exact ones: secrets are masked for an
	// agent, and HTTP/2 has no text form.
	Note string
}

// Raw returns the bytes of a side of an exchange. With the side "messages",
// number is that of the one to return.
func (s *Service) Raw(ctx context.Context, actor, id, side string, number int) (raw Raw, err error) {
	if (side == sideMessages) != (number > 0) {
		return raw, invalid("the side \"messages\" goes with the number of one of them, from 1")
	}
	exchange, err := parseExchangeID(id)
	if err != nil {
		return raw, err
	}
	ctx, v, release, err := s.useFor(ctx, actor)
	if err != nil {
		return raw, err
	}
	defer release()
	defer show(v, &raw, &err)
	known, err := v.store.Exchange(ctx, exchange)
	if err != nil {
		return raw, wrap(err, id)
	}
	defer func() {
		if known.Streams() && len(raw.Data) > 0 {
			raw.Note = strings.TrimSuffix(noteListing+"; "+raw.Note, "; ")
		}
	}()
	absent := func(what string) (Raw, error) {
		return Raw{}, &Error{Kind: KindNotFound, Message: fmt.Sprintf("%s has no %s in this project", id, what)}
	}
	fail := func(err error) (Raw, error) { return Raw{}, wrap(err, id) }
	one := func(m *message) (Raw, error) {
		raw.Data, raw.Note = v.raw(m)
		raw.Cut = m.size > m.kept
		return raw, nil
	}
	switch side {
	case sideRequest:
		stored, err := v.store.Request(ctx, exchange)
		if errors.Is(err, store.ErrNotFound) {
			return absent("request")
		}
		if err != nil {
			return fail(err)
		}
		m := newRequest(parseRequest(stored.Bytes, stored.Listing), stored)
		m.record = stored.Bytes // whatever the parser thinks of its end
		return one(m)
	case sideMessages:
		found := false
		err := v.store.Messages(ctx, exchange, number, func(m store.Message) bool {
			raw, found = Raw{Data: v.messageData(m), Cut: m.Size > int64(len(m.Data))}, true
			if !bytes.Equal(raw.Data, m.Data) {
				raw.Note = noteMasked
			}
			return false
		})
		if err == nil && !found {
			return absent(fmt.Sprintf("message %d", number))
		}
		return raw, wrap(err, id)
	case sideBrowserRequest, sideBrowserResponse:
		form, received, err := v.store.BrowserSide(ctx, exchange)
		if err != nil {
			return fail(err)
		}
		if side == sideBrowserResponse {
			form = received
		}
		if form == nil {
			return Raw{}, &Error{Kind: KindNotFound, Message: fmt.Sprintf("%s has no %s of its own: no rule changed it", id, side)}
		}
		raw = Raw{Data: v.form(form, side == sideBrowserResponse), Cut: form.Size > int64(len(form.Bytes))}
		if !bytes.Equal(raw.Data, form.Bytes) {
			raw.Note = noteMasked
		}
		return raw, nil
	case sideLeftover:
		leftover, err := v.store.Leftover(ctx, exchange)
		if err != nil {
			return fail(err)
		}
		if leftover == nil {
			return absent("leftover")
		}
		raw.Data, raw.Note = v.leftover(leftover)
		raw.Cut = leftover.Size > int64(len(leftover.Bytes))
		return raw, nil
	case sideResponse, sideInterim, "":
		responses, err := v.store.Responses(ctx, exchange)
		if err != nil {
			return fail(err)
		}
		if side == sideInterim {
			interim := v.interim(responses)
			if interim == nil {
				return absent("interim response")
			}
			return Raw{Data: interim.bytes}, nil
		}
		stored := finalResponse(responses)
		if stored == nil {
			return absent("response")
		}
		m := newResponse(stored)
		m.record = stored.Raw()
		return one(m)
	}
	return Raw{}, errSide
}

// A NoteRequest comments or tags an exchange.
type NoteRequest struct {
	ID    string   `json:"id"`
	Text  string   `json:"text,omitzero"`
	Tag   []string `json:"tag,omitempty"`
	Untag []string `json:"untag,omitempty"`
}

// Note adds a comment and tags to an exchange, and returns its line.
func (s *Service) Note(ctx context.Context, actor string, r NoteRequest) (answer *Exchange, err error) {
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
	ctx, p, release, err := s.useFor(ctx, actor)
	if err != nil {
		return nil, err
	}
	defer release()
	defer show(p, &answer, &err)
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
