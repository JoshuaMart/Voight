package service

import (
	"cmp"
	"context"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/store"
)

// A DraftRequest asks what a replay would send. Nothing leaves, and nothing is
// recorded.
type DraftRequest struct {
	// ID is the exchange that the request comes from. Raw are bytes in its place, in the
	// version From: "http/1.1", the default, or "h2".
	ID   string `json:"id,omitzero"`
	Raw  *Bytes `json:"raw,omitzero"`
	From string `json:"from,omitzero"`
	// Edits, Protocol and Target are as in a [ReplayRequest].
	Edits    []edit.Edit `json:"edits,omitempty"`
	Protocol string      `json:"protocol,omitzero"`
	Target   *Target     `json:"target,omitzero"`
}

// Asks implements [Asker].
func (r DraftRequest) Asks() (about, what string) {
	var w words
	w.edits(r.Edits)
	if r.Raw != nil {
		w.add("raw %s", requestLine(r.Raw, r.From))
	}
	if r.From != "" {
		w.add("from %s", spoken(r.From))
	}
	if r.Protocol != "" {
		w.add("over %s", spoken(r.Protocol))
	}
	if r.Target != nil {
		w.add("to %s", addressOf(r.Target))
	}
	return r.ID, w.String()
}

// A Draft is a request that did not leave. The names that a value replaces, such as
// {{bob.cookie}}, are still there.
type Draft struct {
	Request  Bytes  `json:"request"`
	Protocol string `json:"protocol" mask:"-"`
	Method   string `json:"method"`
	Path     string `json:"path"` // with its query, as it is written
	// Fields are the values that an edit can name, in their order. The index of an edit
	// counts those with the same part and the same name.
	Fields []DraftField `json:"fields"`
	// Lost is what the conversions could not keep.
	Lost []edit.Loss `json:"lost,omitempty"`
	Note string      `json:"note,omitzero"`
}

// A DraftField is a value as it is written in the request.
type DraftField struct {
	Part  string `json:"part" mask:"-"`
	Name  string `json:"name,omitzero"`
	Value Bytes  `json:"value"`
}

// Draft returns the request that a replay would send.
func (s *Service) Draft(ctx context.Context, actor string, r DraftRequest) (answer *Draft, err error) {
	switch {
	case (r.ID == "") == (r.Raw == nil):
		return nil, invalid(`give the "id" of an exchange or "raw" bytes, one of them`)
	case r.ID != "" && r.From != "":
		return nil, invalid(`"from" is the version of the raw bytes`)
	case !knownProtocol(r.Protocol) || !knownProtocol(r.From):
		return nil, errProtocol
	}
	ctx, v, done, err := enter(ctx, s, actor, &answer, &err)
	if err != nil {
		return nil, err
	}
	defer done()
	from, target := cmp.Or(r.From, engine.ProtocolHTTP1), Target{Scheme: "https"}
	stored := &store.Request{Listing: r.From == engine.ProtocolHTTP2}
	if r.ID != "" {
		id, err := parseExchangeID(r.ID)
		if err != nil {
			return nil, err
		}
		base, err := v.store.Exchange(ctx, id)
		if err != nil {
			return nil, wrap(err, r.ID)
		}
		if stored, err = v.whole(ctx, id); err != nil {
			return nil, err
		}
		from, target = cmp.Or(base.Protocol, engine.ProtocolHTTP1), Target{Scheme: base.Scheme, Host: base.Host, Port: base.Port}
	} else if stored.Bytes, err = r.Raw.Data(); err != nil {
		return nil, invalid("raw: %s", err)
	}
	if r.Target != nil {
		target = *r.Target
	}
	p := &prepared{protocol: cmp.Or(r.Protocol, from), how: plan{literal: true}}
	request, err := v.edited(stored, r.Edits, nil, p)
	if err != nil {
		return nil, err
	}
	if p.protocol != from {
		var lost []edit.Loss
		if request, lost, err = converted(request, p.protocol, target); err != nil {
			return nil, invalid("%s", err)
		}
		p.lost = append(p.lost, lost...)
	}
	return v.draft(request, p), nil
}

func wholeRequest(request []byte, listing bool) *message {
	m := newRequest(parseRequest(request, listing), &store.Request{Bytes: request, Size: int64(len(request)), Complete: true, Listing: listing})
	m.record = request // whatever the parser thinks of its end
	return m
}

// draft describes a request. Its fields are read in what the caller may see: a secret
// cut in several of them would not be found in each.
func (v *reader) draft(request []byte, p *prepared) *Draft {
	listing := p.protocol == engine.ProtocolHTTP2
	shown, note := v.raw(wholeRequest(request, listing))
	parsed := parseRequest(shown, listing)
	d := &Draft{Request: NewBytes(shown), Protocol: p.protocol, Method: parsed.Method.String(), Path: parsed.Target.String(), Lost: p.lost, Note: note}
	for _, f := range edit.Fields(shown, listing) {
		d.Fields = append(d.Fields, DraftField{Part: f.Part, Name: f.Name, Value: NewBytes(f.Value)})
	}
	return d
}
