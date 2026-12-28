package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/JoshuaMart/voight/internal/store"
)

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
	ctx, v, done, err := enter(ctx, s, actor, &raw, &err)
	if err != nil {
		return raw, err
	}
	defer done()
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

// Body returns the whole decoded body of a request or of a response, the response without a
// side.
func (s *Service) Body(ctx context.Context, actor, id, side string) (raw Raw, err error) {
	if side != "" && side != sideRequest && side != sideResponse {
		return raw, invalid("the side %q is bytes: it has no body of its own", side)
	}
	exchange, err := parseExchangeID(id)
	if err != nil {
		return raw, err
	}
	ctx, v, done, err := enter(ctx, s, actor, &raw, &err)
	if err != nil {
		return raw, err
	}
	defer done()
	all, err := v.sides(ctx, exchange)
	if err != nil {
		return raw, wrap(err, id)
	}
	m := all.response
	if side == sideRequest {
		m = all.request
	} else {
		side = sideResponse
	}
	if m == nil {
		return raw, &Error{Kind: KindNotFound, Message: fmt.Sprintf("%s has no %s in this project", id, side)}
	}
	content, _, problem := m.content()
	raw.Data, raw.Note, raw.Cut = v.text(content, problem != "" || !m.Complete), problem, m.size > m.kept
	if !bytes.Equal(raw.Data, content) {
		raw.Note = strings.TrimSuffix(noteMasked+"; "+raw.Note, "; ")
	}
	return raw, nil
}
