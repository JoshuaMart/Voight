package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/compare"
	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/scope"
	"github.com/JoshuaMart/voight/internal/store"
)

// A ReplayRequest sends a recorded request again, changed or not.
type ReplayRequest struct {
	ID string `json:"id"`
	// Edits apply in order. What they do not name keeps its bytes, and the lengths
	// follow the body unless an edit names them.
	Edits []edit.Edit `json:"edits,omitempty"`
	// Raw is sent in place of the request, as it is: no length is adjusted. In
	// HTTP/2, it is a listing.
	Raw *Bytes `json:"raw,omitzero"`
	// Base64 says that the text of Raw is in base64.
	Base64 bool `json:"base64,omitzero"`
	// Protocol is "http/1.1" or "h2", that of the original by default. The other one
	// writes the request again, after the edits, and Lost says what changed.
	Protocol string `json:"protocol,omitzero"`
	// Target is where to send it, that of the original by default.
	Target *Target `json:"target,omitzero"`
	// As are the identities to send it as, or [Anonymous]. Their authentication takes
	// the place of the one recorded, before the edits. With several, the request is sent
	// once for each, and the answers are side by side.
	As []string `json:"as,omitempty"`
	// Noise sends the original again first, to leave out of the comparison what
	// changes by itself.
	Noise bool `json:"noise,omitzero"`

	// Tries are values to send one at a time after the edits, each in a request of its own.
	// From is the first one of this call, from 0. KeepGoing does not end the series at an
	// answer that shows a host in trouble. Against is an exchange to compare the answers
	// with: the original does not leave.
	Tries     []Try  `json:"tries,omitempty"`
	From      int    `json:"from,omitzero"`
	KeepGoing bool   `json:"keep_going,omitzero"`
	Against   string `json:"against,omitzero"`

	Responses int   `json:"responses,omitzero"`
	TimeoutMS int64 `json:"timeout_ms,omitzero"`
	Literal   bool  `json:"literal,omitzero"`
}

// Asks implements [Asker].
func (r ReplayRequest) Asks() (about, what string) {
	var w words
	w.list("as", r.As)
	w.edits(r.Edits)
	w.tries(r.Tries)
	w.number("from", int64(r.From))
	w.flag("keep going", r.KeepGoing)
	w.value("against", r.Against)
	if r.Raw != nil {
		raw, err := r.Raw.plain(r.Base64)
		if err != nil {
			raw = r.Raw
		}
		w.add("raw %s", requestLine(raw, r.Protocol))
	}
	w.flag("base64", r.Base64)
	if r.Protocol != "" {
		w.add("over %s", spoken(r.Protocol))
	}
	if r.Target != nil {
		w.add("to %s", addressOf(r.Target))
	}
	w.flag("noise", r.Noise)
	w.flag("literal", r.Literal)
	w.reads(r.Responses, r.TimeoutMS)
	return r.ID, w.String()
}

// A Replay is a sequence of one request, with what differs from the original.
type Replay struct {
	*Sequence
	// As says what changed for the identity that it was sent as.
	As *Applied `json:"as,omitzero"`
	// Accounts has an answer for each identity when there are several, and the rest is
	// then empty.
	Accounts []Account `json:"accounts,omitempty"`
	// Tries has the answers to a series of values, and the rest is then empty.
	Tries *Tries `json:"tries,omitzero"`
	// Lost is what the conversions could not keep.
	Lost []edit.Loss `json:"lost,omitempty"`
	// Comparison is absent when one of the two has no response.
	Comparison *Comparison `json:"comparison,omitzero"`
}

// An Account is a replay as one of several identities. It has an error when this one
// was not sent: the others were.
type Account struct {
	Name   string  `json:"name" mask:"-"`
	Replay *Replay `json:"replay,omitzero"`
	Error  *Error  `json:"error,omitzero"`
}

// maxAccounts bounds the identities of a call.
const maxAccounts = 10

// A CompareRequest names two exchanges.
type CompareRequest struct {
	ID   string `json:"id"`
	With string `json:"with"`
	// Noise sends the request of the first one again, and leaves out what changes
	// by itself.
	Noise bool `json:"noise,omitzero"`
	// NoiseFrom is an exchange that did so already: nothing is sent.
	NoiseFrom string `json:"noise_from,omitzero"`
	// From is the first difference to show, to read on.
	From int `json:"from,omitzero"`
}

// Asks implements [Asker].
func (r CompareRequest) Asks() (about, what string) {
	var w words
	w.value("with", r.With)
	w.flag("noise", r.Noise)
	w.value("noise from", r.NoiseFrom)
	w.number("from", int64(r.From))
	return r.ID, w.String()
}

// A Comparison is what the second exchange has that the first one has not.
type Comparison struct {
	Before Exchange `json:"before"`
	After  Exchange `json:"after"`
	// Headers are those of the responses, by name.
	Headers []compare.Difference `json:"headers"`
	// How tells what the bodies were compared by: "json" for the paths, "text" for
	// that of a page and then its markup, "markup" when only that differs, "lines", "unlike" when
	// they have nothing in common, or "bytes" when nothing more can be said. SameBody is true when nothing differs.
	How      string               `json:"how" mask:"-"`
	SameBody bool                 `json:"same_body,omitzero"`
	Body     []compare.Difference `json:"body"`
	// Count is how many differences there are, headers first, and From the number
	// of the first one shown.
	Count int `json:"count"`
	From  int `json:"from,omitzero"`
	// Markup is how many of them are in what the text of a page does not show.
	Markup int `json:"markup,omitzero"`
	// Noise is what was left out, since it changes between two sends of the
	// original. NoiseFrom is the second one. NoNoise says why nothing was.
	Noise     []string `json:"noise,omitempty"`
	NoiseFrom string   `json:"noise_from,omitzero" mask:"-"`
	NoNoise   string   `json:"no_noise,omitzero"`
}

// budgets of the differences, about 350 and 1800 tokens.
const (
	replayDifferences  = 1100
	compareDifferences = 5500
	// replayBody is what the body of a replay may take beside them.
	replayBody = 900
	// before is how much of what is the same comes before what changed.
	before = 80
)

// Replay sends the request of an exchange again. The new exchange keeps a link to
// it. A redirection is an answer like any other.
func (s *Service) Replay(ctx context.Context, actor string, r ReplayRequest) (answer *Replay, err error) {
	id, err := parseExchangeID(r.ID)
	if err != nil {
		return nil, err
	}
	if r.Raw != nil && len(r.Edits) > 0 {
		return nil, invalid("give raw bytes or edits, not both")
	}
	switch {
	case r.Responses < 0 || r.TimeoutMS < 0:
		return nil, errPositive
	case !knownProtocol(r.Protocol):
		return nil, errProtocol
	case r.Base64 && r.Raw == nil:
		return nil, invalid(`"base64" says how "raw" is written: give it, or the base64 of an edit`)
	case r.Raw != nil && len(r.As) > 0:
		return nil, invalid("raw bytes are sent as they are: name the secrets of an identity in them, such as {{bob.cookie}}, in place of \"as\"")
	case len(r.As) > maxAccounts:
		return nil, invalid("a request is replayed as %d identities at most", maxAccounts)
	}
	if err := r.checkTries(); err != nil {
		return nil, err
	}
	for i, name := range r.As {
		if slices.Contains(r.As[:i], name) {
			return nil, invalid("the identity %s is given twice", name)
		}
	}
	caller := ctx
	ctx, v, done, err := enter(ctx, s, actor, &answer, &err)
	if err != nil {
		return nil, err
	}
	defer done()
	base, err := v.store.Exchange(ctx, id)
	if err != nil {
		return nil, wrap(err, r.ID)
	}
	target := Target{Scheme: base.Scheme, Host: base.Host, Port: base.Port}
	if r.Target != nil {
		target = *r.Target
	}
	hooks, err := v.store.Hooks(ctx, store.HookFilter{Exchange: id}, -1)
	if err != nil {
		return nil, wrap(err, "")
	}
	if len(r.Tries) > 0 {
		found, err := s.tries(ctx, caller, v, actor, r, base, target, hooks)
		if err != nil {
			return nil, err
		}
		return &Replay{Tries: found}, nil
	}
	// All are ready before the first one leaves.
	var ready []*prepared
	for _, name := range append(slices.Clone(r.As), "")[:max(len(r.As), 1)] {
		one, err := v.prepare(ctx, r, base, target, name, nil)
		if err != nil {
			return nil, err
		}
		if r.Raw == nil { // what the caller writes stays
			one.how.renew, one.how.unsent = hooks, !r.Literal && refused(&base)
		}
		ready = append(ready, one)
	}
	noise := ""
	if r.Noise && v.refusal(scope.Host(target.Host)) == "" { // else nothing leaves
		if noise, err = s.again(ctx, caller, v, actor, base, hooks); err != nil {
			return nil, err
		}
	}
	send := func(one *prepared) (*Replay, error) {
		answer := &Replay{As: one.applied, Lost: one.lost}
		var err error
		answer.Sequence, err = s.play(ctx, caller, v, actor, one.how, readOnce(target.engine(), one.protocol, one.step, r.Responses, r.TimeoutMS))
		var known *Error
		if noise != "" && errors.As(err, &known) {
			return nil, &Error{Kind: known.Kind, Message: known.Message + ". The original was sent again before that, as " + noise, Exchanges: known.Exchanges}
		}
		if err != nil {
			return nil, err
		}
		return answer, v.explain(context.WithoutCancel(caller), answer, base, noise, len(ready))
	}
	if len(ready) == 1 {
		return send(ready[0])
	}
	answer = &Replay{}
	for i, one := range ready {
		account := Account{Name: r.As[i]}
		if account.Replay, err = send(one); err != nil {
			if !errors.As(wrap(err, ""), &account.Error) {
				return nil, err
			}
			account.Replay = nil
		}
		answer.Accounts = append(answer.Accounts, account)
	}
	return answer, nil
}

// A prepared request is one that a replay is about to send.
type prepared struct {
	step     engine.Step
	protocol string
	how      plan
	applied  *Applied
	lost     []edit.Loss
	placed   *edit.Placed // the value of a series
}

// prepare makes the request of a replay, as an identity unless as is empty. try is a value
// to put there after the edits, or nil.
func (v *reader) prepare(ctx context.Context, r ReplayRequest, base store.Exchange, target Target, as string, try *edit.Edit) (*prepared, error) {
	p := &prepared{protocol: r.Protocol, how: plan{base: base.ID, literal: r.Literal}}
	if p.protocol == "" {
		p.protocol = base.Protocol
	}
	var request []byte
	if r.Raw != nil {
		var err error
		if request, err = r.Raw.decoded(r.Base64); err != nil {
			return nil, invalid("raw: %s", err)
		}
	} else {
		stored, err := v.whole(ctx, base.ID)
		if err != nil {
			return nil, err
		}
		p.how.mark = edit.NewMark()
		if as != "" {
			changed := *stored
			if changed.Bytes, p.applied, err = v.apply(ctx, stored, target.Host, as, p.how.mark); err != nil {
				return nil, err
			}
			stored, p.how.as = &changed, as
		}
		if request, err = v.edited(stored, r.Edits, try, p); err != nil {
			return nil, err
		}
		if p.protocol != base.Protocol {
			var lost []edit.Loss
			if request, lost, err = converted(request, p.protocol, target); err != nil {
				return nil, invalid("not sent: %s", err)
			}
			p.lost = append(p.lost, lost...)
			if p.placed != nil {
				p.placed.Moved(request)
			}
		}
		p.how.placed, p.how.changed = p.placed, changedBy(r.Edits, try, p.placed)
	}
	var err error
	if p.step, err = rawStep(request, p.protocol); err != nil {
		return nil, err
	}
	if v.secrets != nil && scope.Host(target.Host) != base.Host {
		// An agent cannot read a secret, and must not send it elsewhere either. The other
		// host would undo the chunks and the compression.
		if _, note := v.raw(wholeRequest(request, p.protocol == engine.ProtocolHTTP2)); note != "" {
			return nil, invalid("not sent: the request has secrets of %s, which do not go to %s: remove them from it, such as the cookies and Authorization", base.Host, target.Host)
		}
	}
	return p, nil
}

// refused reports whether the scope kept a request of ours from leaving. Its record has
// the names of its hooks, and no connection.
func refused(e *store.Exchange) bool { return e.Unsent != "" && e.Sequence != 0 && e.Connection == 0 }

var errPositive = invalid("the number of responses and the timeout are positive")

// readOnce is a send and the read of its answer. The timeout bounds the opening of the
// connection, then the read.
func readOnce(target engine.Target, protocol string, send engine.Step, responses int, timeoutMS int64) engine.Sequence {
	timeout := defaultReadTimeout
	if timeoutMS > 0 {
		timeout = millis(timeoutMS)
	}
	opening := max(timeout, minOpening)
	return engine.Sequence{
		Target: target, OpenTimeout: opening, Timeout: opening + sendMargin + timeout,
		Connections: []engine.Connection{{Protocol: protocol, Steps: []engine.Step{send, engine.Read{Responses: max(responses, 1), Timeout: timeout}}}},
	}
}

// whole returns the request of an exchange, if it was all kept.
func (v *reader) whole(ctx context.Context, id int64) (*store.Request, error) {
	stored, err := v.store.Request(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, invalid("%s has no request to replay", exchangeID(id))
	case err != nil:
		return nil, wrap(err, exchangeID(id))
	case stored.Size > int64(len(stored.Bytes)):
		return nil, invalid("not sent: only the first %d of the %d bytes of the request were kept: send raw bytes", len(stored.Bytes), stored.Size)
	}
	return stored, nil
}

// edited returns a recorded request after the edits. The plan says which names of
// secrets are theirs, and that the length of the body has still to follow the values.
func (v *reader) edited(stored *store.Request, edits []edit.Edit, try *edit.Edit, p *prepared) (request []byte, err error) {
	all := edits
	if try != nil {
		all = append(slices.Clip(edits), *try)
	}
	p.how.given = givenIn(stored.Bytes, all)
	p.how.fit = !slices.ContainsFunc(all, func(e edit.Edit) bool {
		return e.Part == "header" && (strings.EqualFold(e.Name, "Content-Length") || strings.EqualFold(e.Name, "Transfer-Encoding"))
	})
	if len(all) == 0 {
		return stored.Bytes, nil
	}
	var hide edit.Hider
	if v.secrets != nil {
		hide = func(content []byte) func(int, int) bool { return v.masked(content, false).Hides }
	}
	if !p.how.literal {
		if try != nil {
			one := *try
			one.Mark, try = p.how.mark, &one
		}
		edits = slices.Clone(edits)
		for i := range edits {
			edits[i].Mark = p.how.mark
		}
	}
	request, p.lost, err = edit.Apply(stored.Bytes, stored.Listing, edits, hide)
	if err != nil {
		return nil, invalid("not sent: %s", err)
	}
	if try == nil {
		return request, nil
	}
	if request, p.placed, err = edit.Place(request, stored.Listing, *try, !p.how.fit, p.how.literal, hide); err != nil {
		return nil, invalid("not sent: %s", err)
	}
	return request, nil
}

// again sends the request of an exchange a second time and returns the identifier
// of the new one. Its hooks are others: a callback says which send it answers.
func (s *Service) again(ctx, caller context.Context, v *reader, actor string, base store.Exchange, hooks []store.Hook) (string, error) {
	stored, err := v.whole(ctx, base.ID)
	if err != nil {
		return "", err
	}
	step, err := rawStep(stored.Bytes, base.Protocol)
	if err != nil {
		return "", err
	}
	target := Target{Scheme: base.Scheme, Host: base.Host, Port: base.Port}
	sent, err := s.play(ctx, caller, v, actor, plan{base: base.ID, literal: true, fit: true, renew: hooks, unsent: refused(&base)}, readOnce(target.engine(), base.Protocol, step, 1, 0))
	if err != nil {
		var known *Error
		if errors.As(err, &known) {
			known = &Error{Kind: known.Kind, Message: "the second send of the original failed, and nothing else was sent: " + known.Message, Exchanges: known.Exchanges}
			return "", known
		}
		return "", err
	}
	if len(sent.Exchanges) == 0 {
		return "", invalid("the second send of the original has no exchange")
	}
	return sent.Exchanges[0].ID, nil
}

// explain adds to a replay what differs from the original, and shows the part of
// the body that does. share is how many replays the answer has.
func (v *reader) explain(ctx context.Context, r *Replay, base store.Exchange, noise string, share int) error {
	if len(r.Exchanges) == 0 {
		return nil
	}
	first := &r.Exchanges[0]
	id, err := parseExchangeID(first.ID)
	if err != nil {
		return err
	}
	if err := v.judge(ctx, r.As, id); err != nil {
		return wrap(err, "")
	}
	c, offset, err := v.compare(ctx, base.ID, id, noise, 0, max(replayDifferences/share, minExcerpt))
	if err != nil || c == nil {
		return err
	}
	r.Comparison = c
	switch {
	case len(r.Exchanges) > 1:
		return nil
	case c.SameBody && first.Body != nil && first.Body.Size > minExcerpt:
		first.Body, first.Reflections, first.ReflectionsCut = nil, nil, "" // the original shows it
		return nil
	}
	return v.detail(ctx, first, id, max(replayBody/share, minExcerpt), max(0, offset-before))
}

// Compare says what differs between the responses of two exchanges.
func (s *Service) Compare(ctx context.Context, actor string, r CompareRequest) (answer *Comparison, err error) {
	first, err := parseExchangeID(r.ID)
	if err != nil {
		return nil, err
	}
	second, err := parseExchangeID(r.With)
	if err != nil {
		return nil, err
	}
	if r.From < 0 {
		return nil, invalid("the first difference to show is 0 or after")
	}
	if r.NoiseFrom != "" {
		if r.Noise {
			return nil, invalid("noise sends the request again, and noise_from names an exchange that did: give one")
		}
		if _, err := parseExchangeID(r.NoiseFrom); err != nil {
			return nil, err
		}
	}
	caller := ctx
	ctx, v, done, err := enter(ctx, s, actor, &answer, &err)
	if err != nil {
		return nil, err
	}
	defer done()
	if _, err := v.store.Exchange(ctx, second); err != nil {
		return nil, wrap(err, r.With)
	}
	base, err := v.store.Exchange(ctx, first)
	if err != nil {
		return nil, wrap(err, r.ID)
	}
	noise := r.NoiseFrom
	if r.Noise {
		hooks, err := v.store.Hooks(ctx, store.HookFilter{Exchange: first}, -1)
		if err != nil {
			return nil, wrap(err, "")
		}
		if noise, err = s.again(ctx, caller, v, actor, base, hooks); err != nil {
			return nil, err
		}
	}
	answer, _, err = v.compare(ctx, first, second, noise, r.From, compareDifferences)
	if err == nil && answer == nil {
		return nil, invalid("%s and %s need a response each to be compared", r.ID, r.With)
	}
	return answer, err
}

// answered is an exchange with its response.
type answered struct {
	exchange Exchange
	message  *message
	content  []byte
	problem  string
}

func (v *reader) answered(ctx context.Context, id int64) (*answered, error) {
	e, err := v.store.Exchange(ctx, id)
	if err != nil {
		return nil, wrap(err, exchangeID(id))
	}
	responses, err := v.store.Responses(ctx, id)
	if err != nil {
		return nil, wrap(err, "")
	}
	resp := final(responses)
	if resp == nil {
		return nil, nil
	}
	a := &answered{exchange: newExchange(e), message: resp}
	a.content, _, a.problem = resp.content()
	v.secrets.Content(a.content)
	return a, nil
}

func (a *answered) body() compare.Body {
	return compare.Body{Content: a.content, Type: a.exchange.Type, Cut: a.problem != "" || !a.message.Complete}
}

// compared is a body as the reader sees it.
func (v *reader) compared(b compare.Body) compare.View {
	whole := v.masked(b.Content, b.Cut)
	return compare.View{
		Text: func(start, end int) []byte {
			return v.secrets.Mask(b.Content[start:end], b.Cut && end == len(b.Content)).Bytes
		},
		Hides: whole.Hides,
	}
}

// compare returns nil when a response is missing. offset is where the second body
// starts to differ, in what the reader sees of it, or 0.
func (v *reader) compare(ctx context.Context, first, second int64, noise string, from, budget int) (c *Comparison, offset int, err error) {
	a, err := v.answered(ctx, first)
	if err != nil {
		return nil, 0, err
	}
	b, err := v.answered(ctx, second)
	if err != nil || a == nil || b == nil {
		return nil, 0, err
	}
	headers := v.headers(a.message, b.message)
	bodies := compare.Bodies(a.body(), b.body(), v.compared)
	c = &Comparison{Before: a.exchange, After: b.exchange, How: bodies.How, SameBody: bodies.Offset < 0, From: from, NoiseFrom: noise}
	if noise != "" {
		id, err := parseExchangeID(noise)
		if err != nil {
			return nil, 0, err
		}
		again, err := v.answered(ctx, id)
		if err != nil {
			return nil, 0, err
		}
		if again == nil {
			c.NoNoise = "the second send of the original has no response"
		} else {
			changing := v.headers(a.message, again.message)
			headers = slices.DeleteFunc(headers, func(d compare.Difference) bool {
				same := slices.ContainsFunc(changing, func(n compare.Difference) bool { return n.Where == d.Where && n.Like(d) })
				if same {
					c.Noise = append(c.Noise, "header "+d.Where)
				}
				return same
			})
			other := compare.Bodies(a.body(), again.body(), v.compared)
			if other.Offset >= 0 && bodies.Offset >= 0 && !bodies.SameKind(other) {
				c.NoNoise = "the body of the second send is not of the same kind: nothing says what changes by itself in it"
			}
			var masked []string
			bodies, masked = bodies.Without(other)
			c.Noise = append(c.Noise, masked...)
		}
	}
	c.Count = len(headers) + len(bodies.Differences)
	for i := range bodies.Differences {
		if bodies.Differences[i].InMarkup() {
			c.Markup++
		}
	}
	c.Headers, c.Body = []compare.Difference{}, []compare.Difference{}
	for i, d := range slices.Concat(headers, bodies.Differences) {
		if i < from {
			continue
		}
		size := len(d.Where) + 10
		for _, side := range []*string{d.Before, d.After} {
			if side != nil {
				size += len(*side)
			}
		}
		if budget -= size; budget < 0 && i > from {
			break
		}
		if i < len(headers) {
			c.Headers = append(c.Headers, d)
		} else {
			c.Body = append(c.Body, d)
		}
	}
	if bodies.Offset > 0 {
		offset = v.masked(b.content, b.body().Cut).Offset(min(bodies.Offset, len(b.content)))
	}
	return c, offset, nil
}

// isTime reports whether a header has one date, as HTTP writes it. Two answers have two:
// that is the clock of the server, and no difference between them.
func isTime(values []string) bool {
	if len(values) != 1 {
		return false
	}
	_, err := time.Parse("Mon, 02 Jan 2006 15:04:05 GMT", values[0])
	return err == nil
}

// headers compares those of two responses, name by name. The time of the answer is left
// out.
func (v *reader) headers(a, b *message) []compare.Difference {
	type values struct{ before, after []string }
	all := map[string]*values{}
	var names []string
	collect := func(m *message, to func(*values) *[]string) {
		for _, h := range m.Headers {
			name := strings.ToLower(h.Name.String())
			if name == ":status" { // the line of the exchange has it
				continue
			}
			if all[name] == nil {
				all[name] = &values{}
				names = append(names, name)
			}
			list := to(all[name])
			*list = append(*list, h.Value.String())
		}
	}
	collect(a, func(v *values) *[]string { return &v.before })
	collect(b, func(v *values) *[]string { return &v.after })
	var found []compare.Difference
	for _, name := range names {
		n := all[name]
		if slices.Equal(n.before, n.after) || name == "date" && isTime(n.before) && isTime(n.after) {
			continue
		}
		d := compare.Difference{Where: name}
		text := func(list []string) *string {
			if len(list) == 0 {
				return nil
			}
			// They are masked together: nothing is cut here.
			shown := make([]string, len(list))
			for i, value := range list {
				shown[i] = v.secrets.Field(name, value)
			}
			joined := string(v.text([]byte(strings.Join(shown, " | ")), false))
			if len(joined) > maxHeader {
				joined = fmt.Sprintf("%s...(%d more bytes)", strings.ToValidUTF8(joined[:maxHeader], ""), len(joined)-maxHeader)
			}
			return &joined
		}
		d.Before, d.After = text(n.before), text(n.after)
		found = append(found, d)
	}
	return found
}

// maxHeader is what a difference shows of a header.
const maxHeader = 160
