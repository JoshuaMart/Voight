package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/JoshuaMart/voight/internal/store"
)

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

// The sides of an exchange are what was kept of it, nil for each that it does not have.
type sides struct {
	exchange          store.Exchange
	request, response *message
	interim           *interimHeads
	leftover          *store.Leftover
	sent, received    *store.Request // on the side of the browser, when a rule changed it
	messages          int
}

func (p *reader) sides(ctx context.Context, id int64) (*sides, error) {
	exchange, err := p.store.Exchange(ctx, id)
	if err != nil {
		return nil, err
	}
	responses, err := p.store.Responses(ctx, id)
	if err != nil {
		return nil, err
	}
	s := &sides{exchange: exchange, response: final(responses)}
	if s.request, err = p.request(ctx, id, s.response); err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if s.leftover, err = p.store.Leftover(ctx, id); err != nil {
		return nil, err
	}
	s.interim = p.interim(responses)
	if s.sent, s.received, err = p.store.BrowserSide(ctx, id); err != nil {
		return nil, err
	}
	s.messages, err = p.store.CountMessages(ctx, id)
	return s, err
}

// A mainSide is the request or the response, and where a reading shows it.
type mainSide struct {
	name    string
	message *message
	view    **Message
}

// main lists those that the exchange has.
func (s *sides) main(v *Reading) []mainSide {
	all := []mainSide{{sideRequest, s.request, &v.Request}, {sideResponse, s.response, &v.Response}}
	return slices.DeleteFunc(all, func(side mainSide) bool { return side.message == nil })
}

// grepSides finds a text in all of the sides, or in the one asked for.
func (p *reader) grepSides(ctx context.Context, s *sides, v *Reading, r ReadRequest) error {
	v.Matches, v.Found = []Match{}, new(int)
	wanted := func(side string) bool { return r.Side == "" || r.Side == side }
	for _, side := range s.main(v) {
		if wanted(side.name) {
			content, _, _ := p.body(side.message)
			v.grep(side.name, viewHead, p.head(side.message), r)
			v.grep(side.name, viewBody, content, r)
		}
	}
	if s.interim != nil && wanted(sideInterim) {
		v.grep(sideInterim, "", s.interim.bytes, r)
	}
	if s.leftover != nil && wanted(sideLeftover) {
		data, _ := p.leftover(s.leftover)
		v.grep(sideLeftover, "", data, r)
	}
	if s.sent != nil && wanted(sideBrowserRequest) {
		v.grep(sideBrowserRequest, "", p.form(s.sent, false), r)
	}
	if s.received != nil && wanted(sideBrowserResponse) {
		v.grep(sideBrowserResponse, "", p.form(s.received, true), r)
	}
	if s.messages == 0 || !wanted(sideMessages) {
		return nil
	}
	return p.store.Messages(ctx, s.exchange.ID, 1, func(m store.Message) bool {
		shown := len(v.Matches)
		v.grep(sideMessages, "", p.messageData(m), r)
		for i := range v.Matches[shown:] {
			v.Matches[shown+i].Message = m.Number
		}
		return ctx.Err() == nil
	})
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
