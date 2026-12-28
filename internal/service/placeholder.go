package service

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/mask"
	"github.com/JoshuaMart/voight/internal/scope"
	"github.com/JoshuaMart/voight/internal/store"
)

// given tells the names, and the labels, that the caller wrote from the text that a
// recorded request already had: that one was sent once as it is. A nil one takes them
// all.
type given func(name []byte) bool

// givenIn returns those that edits add to a recorded request.
func givenIn(recorded []byte, edits []edit.Edit) given {
	var written []byte
	for _, e := range edits {
		text, _ := e.Text()
		for _, part := range [][]byte{[]byte(e.Name), []byte(e.Find), e.Value, text} {
			written = append(append(written, part...), '\n')
		}
	}
	return func(name []byte) bool { return !bytes.Contains(recorded, name) || bytes.Contains(written, name) }
}

// A filler puts values in place of names in the sends of a sequence about to run:
// {{e412.cookie}} for a secret, {{oob.http}} for the address of a new hook. Anything
// else between braces goes as it is.
type filler struct {
	*reader
	ctx  context.Context
	host string
	how  plan
	// identities are those of the project, read at the first need.
	identities []store.Identity
	loaded     bool

	// counting only finds the places of the hooks: the values are not the right ones.
	// asText leaves the names of the hooks, for a request that does not leave.
	counting, asText bool
	places           []place
	hooks            []store.PlannedHook // for places, in the same order
	next             int                 // the hook of the next place
	connection, step int                 // where the text is
}

func (p *reader) filler(ctx context.Context, host string, how plan) *filler {
	return &filler{reader: p, ctx: ctx, host: host, how: how}
}

// fill returns the sequence that leaves. templates are the bytes that were given, for
// each send where something was replaced.
func (f *filler) fill(sequence engine.Sequence) (_ engine.Sequence, templates map[[2]int][]byte, err error) {
	f.next = 0
	templates = map[[2]int][]byte{}
	connections := slices.Clone(sequence.Connections)
	for i, c := range connections {
		steps := slices.Clone(c.Steps)
		for j, step := range steps {
			f.connection, f.step = i, j
			var template []byte
			switch step := step.(type) {
			case engine.Submit:
				steps[j], template, err = f.request(step, f.how.fit || f.how.written[[2]int{i, j}])
			case engine.Frames:
				steps[j], err = f.frames(step)
			case engine.Send:
				if f.how.fit && len(connections) == 1 && j == 0 {
					if step.Data, err = f.fit(step.Data); err != nil {
						break
					}
				}
				steps[j], template, err = f.send(step)
			}
			if err != nil {
				return sequence, nil, err
			}
			if template != nil {
				templates[[2]int{i, j}] = template
			}
		}
		connections[i].Steps = steps
	}
	sequence.Connections = connections
	return sequence, templates, nil
}

func (f *filler) send(send engine.Send) (engine.Send, []byte, error) {
	data, template, moved, err := f.text(send.Data)
	if err != nil || moved == nil {
		return send, nil, err
	}
	split := slices.Clone(send.Split)
	for k, at := range split {
		if split[k], err = moved.offset(at); err != nil {
			return send, nil, err
		}
	}
	send.Data, send.Split = data, split
	return send, template, nil
}

// request does it in each part of a request of HTTP/2. With fit, a content-length that
// counted the body follows it.
func (f *filler) request(step engine.Submit, fit bool) (filled engine.Submit, template []byte, err error) {
	filled, asked, changed := step, step, false
	fill := func(text []byte) (out, before []byte) {
		if err != nil {
			return nil, nil
		}
		out, before, moved, failed := f.text(text)
		err, changed = failed, changed || moved != nil
		return out, before
	}
	fields := func(all []engine.Field) (out, before []engine.Field) {
		for _, field := range all {
			name, nameBefore := fill([]byte(field.Name))
			value, valueBefore := fill([]byte(field.Value))
			out = append(out, engine.Field{Name: string(name), Value: string(value)})
			before = append(before, engine.Field{Name: string(nameBefore), Value: string(valueBefore)})
		}
		return out, before
	}
	filled.Fields, asked.Fields = fields(step.Fields)
	filled.Trailers, asked.Trailers = fields(step.Trailers)
	filled.Body, asked.Body = fill(step.Body)
	if err != nil || !changed {
		return step, nil, err
	}
	if fit && len(filled.Body) != len(step.Body) {
		for i, field := range filled.Fields {
			if strings.EqualFold(field.Name, "content-length") && field.Value == fmt.Sprint(len(step.Body)) {
				filled.Fields[i].Value = fmt.Sprint(len(filled.Body))
			}
		}
	}
	return filled, engine.List(asked.Fields, asked.Trailers, asked.Body), nil
}

// frames does the same for frames. They keep no template: a replay sends the request
// that they made.
func (f *filler) frames(step engine.Frames) (engine.Frames, error) {
	step.Frames = slices.Clone(step.Frames)
	for i, frame := range step.Frames {
		filled, _, err := f.request(engine.Submit{Fields: frame.Fields, Body: frame.Payload}, false)
		if err != nil {
			return step, err
		}
		step.Frames[i].Fields, step.Frames[i].Payload = filled.Fields, filled.Body
	}
	return step, nil
}

// place puts the values in what a series tries, to look for them in the page. The hooks are
// those of the request, which is read again whole: they are given in its order.
func (f *filler) place(placed *edit.Placed) {
	if placed == nil || placed.At < 0 || f.asText {
		return
	}
	next := f.next
	defer func() { f.next = next }()
	f.next = 0
	out, _, moved, err := f.text(placed.Request)
	if err != nil || moved == nil {
		return
	}
	start, err := moved.offset(placed.At)
	if err != nil {
		return
	}
	if end, err := moved.offset(placed.At + len(placed.After)); err == nil {
		placed.After = out[start:end]
	}
}

// replaced are the places of the names in a text, with the sizes of their values.
type replaced []struct{ start, end, size int }

// offset follows a place given in the text with the names.
func (r replaced) offset(at int) (int, error) {
	moved := at
	for _, p := range r {
		switch {
		case at >= p.end:
			moved += p.size - (p.end - p.start)
		case at > p.start:
			return 0, invalid("not sent: the offset %d cuts a name that a value replaces", at)
		}
	}
	return moved, nil
}

// A replacement is a value to put in a text, and the name that stands for it.
type replacement struct {
	start, end int
	value      []byte
	name       string
}

// text returns a text with the values, and with the names as the caller would write
// them. moved is nil when nothing was replaced.
func (f *filler) text(text []byte) (out, template []byte, moved replaced, err error) {
	wanted := func(name []byte) bool { return !f.how.literal && (f.how.given == nil || f.how.given(name)) }
	if f.secrets != nil {
		for _, label := range mask.Label.FindAll(text, -1) {
			if wanted(label) {
				return nil, nil, nil, invalid("not sent: %s stands for a value that you cannot read. To send that value, write its name: {{bob.cookie.session}} for an identity, {{e412.cookie.session}}, {{e412.set-cookie.session}} or {{e412.authorization}} for an exchange. Add literal to send the label itself", label)
			}
		}
	}
	var all []replacement
	for _, p := range edit.Placeholders(text) {
		given := p.Mark == "" && (wanted([]byte(p.Text)) || p.OOB && f.how.unsent) || p.Mark != "" && p.Mark == f.how.mark
		if !given || p.OOB && f.asText {
			continue
		}
		r := replacement{start: p.Start, end: p.End, name: p.Text}
		if p.OOB {
			hook := f.hook(p.Form, p.TTL)
			r.value = edit.AppendEncoded(nil, []byte(hook.Address(p.Form)), p.Encoding)
		} else {
			value, err := f.secret(p)
			if err != nil {
				return nil, nil, nil, invalid("not sent: %s: %s", p.Text, err)
			}
			r.value = edit.AppendEncoded(nil, value, p.Encoding)
		}
		all = append(all, r)
	}
	all = append(all, f.renewed(text)...)
	if len(all) == 0 {
		return text, text, nil, nil
	}
	slices.SortFunc(all, func(a, b replacement) int { return cmp.Compare(a.start, b.start) })
	at := 0
	for _, r := range all {
		if r.start < at {
			continue // an address in the name of something else
		}
		out = append(append(out, text[at:r.start]...), r.value...)
		template = append(append(template, text[at:r.start]...), r.name...)
		moved = append(moved, struct{ start, end, size int }{r.start, r.end, len(r.value)})
		at = r.end
	}
	return append(out, text[at:]...), append(template, text[at:]...), moved, nil
}

// hook returns the one for the next place.
func (f *filler) hook(form, ttl string) *store.Hook {
	if f.counting {
		f.places = append(f.places, place{connection: f.connection, step: f.step, form: form, ttl: ttl})
		return &store.Hook{Name: "0000000000000000", Domain: "hook"}
	}
	f.next++
	return &f.hooks[f.next-1].Hook
}

// renewed gives a new hook to each address of the request replayed: a callback to the
// old one would be credited to the first send.
func (f *filler) renewed(text []byte) (all []replacement) {
	var domains []string
	for _, old := range f.how.renew {
		if slices.Contains(domains, old.Domain) {
			continue
		}
		domains = append(domains, old.Domain)
		for _, at := range store.Places(text, old.Domain, len(old.Name)) {
			i := slices.IndexFunc(f.how.renew, func(h store.Hook) bool { return h.Name == at.Name && h.Domain == old.Domain })
			if i < 0 {
				continue
			}
			known, form := f.how.renew[i], ""
			if at.Separator != "." {
				form = "smtp"
			}
			r := replacement{start: at.Start, end: at.End, name: known.Placeholder(form)}
			if f.asText {
				r.value = []byte(r.name)
			} else {
				// The form that was written is told apart from the host in the same way.
				hook := f.hook(cmp.Or(form, known.Form), known.TTL)
				if r.value = []byte(hook.Name + at.Separator + hook.Domain); f.counting {
					r.value = text[at.Start:at.End] // whose size is the best guess
				}
			}
			all = append(all, r)
		}
	}
	return all
}

// secret returns the value that a name stands for. It never leaves for another host
// than its own: a name would be a way to send a secret elsewhere.
func (f *filler) secret(p edit.Placeholder) ([]byte, error) {
	if id, err := parseExchangeID(p.Owner); err == nil {
		same := func(host string) error {
			if to := scope.Host(f.host); host != to {
				return fmt.Errorf("it belongs to %s, and this goes to %s", host, to)
			}
			return nil
		}
		if p.Kind == kindField {
			return f.sourceValue(f.ctx, id, p.Kind, p.Name, same)
		}
		return f.exchangeSecret(f.ctx, id, p.Kind, p.Name, same)
	}
	if !f.loaded {
		all, err := f.store.Identities(f.ctx)
		if err != nil {
			return nil, err
		}
		f.identities, f.loaded = all, true
	}
	i := slices.IndexFunc(f.identities, func(i store.Identity) bool { return i.Name == p.Owner })
	if i < 0 {
		return nil, fmt.Errorf("no identity is named %q, and an exchange is written e412; add literal to send the braces as they are", p.Owner)
	}
	identity := &f.identities[i]
	if err := belongs(identity, f.host); err != nil {
		return nil, err
	}
	return identitySecret(identity, p.Kind, p.Name)
}

// belongs refuses an identity for a host that is not one of its own.
func belongs(identity *store.Identity, host string) error {
	if !slices.ContainsFunc(identity.Hosts, func(pattern string) bool { return scope.Match(pattern, host) }) {
		return fmt.Errorf("the identity %s belongs to %s, and this goes to %s", identity.Name, strings.Join(identity.Hosts, ", "), scope.Host(host))
	}
	return nil
}

func identitySecret(identity *store.Identity, kind, name string) ([]byte, error) {
	if kind == mask.Authorization {
		if name != "" {
			return nil, fmt.Errorf("the header %s has no part named %q", kind, name)
		}
		kind, name = store.CredentialHeader, kind
	}
	var all, names []string
	for _, c := range identity.Credentials {
		switch {
		case c.Kind != kind:
		case kind == store.CredentialCookie && name == "":
			all = append(all, c.Name+"="+string(c.Value))
		case c.Name == name, kind == store.CredentialHeader && strings.EqualFold(c.Name, name):
			return c.Value, nil
		default:
			names = append(names, c.Name)
		}
	}
	if len(all) > 0 {
		return []byte(strings.Join(all, "; ")), nil
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("the identity %s has no %s", identity.Name, kind)
	}
	return nil, fmt.Errorf("the identity %s has no such %s, there are %q", identity.Name, kind, names)
}

// sourceMessage returns the request or the final response of an exchange, to take a value from
// it, or nil when it has none. The value would leave for another place: allowed accepts
// the host of the exchange first.
func (p *reader) sourceMessage(ctx context.Context, id int64, response bool, allowed func(host string) error) (*message, error) {
	e, err := p.store.Exchange(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%s does not exist in this project", exchangeID(id))
	}
	if err != nil {
		return nil, err
	}
	if err := allowed(e.Host); err != nil {
		return nil, err
	}
	if response {
		responses, err := p.store.Responses(ctx, id)
		if err != nil {
			return nil, err
		}
		return final(responses), nil
	}
	stored, err := p.store.Request(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return newRequest(parseRequest(stored.Bytes, stored.Listing), stored), nil
}

// exchangeSecret takes a value from an exchange, if allowed accepts its host.
func (p *reader) exchangeSecret(ctx context.Context, id int64, kind, name string, allowed func(host string) error) ([]byte, error) {
	owner := exchangeID(id)
	m, err := p.sourceMessage(ctx, id, kind == mask.SetCookie, allowed)
	if err != nil {
		return nil, err
	}
	header := kind
	switch {
	case kind == store.CredentialToken:
		return nil, errors.New("a token is the one of an identity, such as {{bob.token.csrf}}")
	case kind == store.CredentialHeader:
		header = name
	}
	var headers []string
	if m != nil {
		for _, h := range m.Lookup(header) {
			value := h.Value.String()
			if kind == mask.SetCookie {
				value, _, _ = strings.Cut(value, ";") // its attributes follow
			}
			headers = append(headers, value)
		}
	}
	cookies := kind == mask.Cookie || kind == mask.SetCookie
	switch {
	case len(headers) == 0:
		return nil, fmt.Errorf("%s has no header %s", owner, header)
	case !cookies && kind != store.CredentialHeader && name != "":
		return nil, fmt.Errorf("the header %s has no part named %q", kind, name)
	case !cookies && len(headers) > 1:
		return nil, fmt.Errorf("%s has %d headers %s", owner, len(headers), header)
	case !cookies:
		return []byte(headers[0]), nil
	case name == "":
		return []byte(strings.Join(headers, "; ")), nil
	}
	var values, names []string
	for pair := range strings.SplitSeq(strings.Join(headers, ";"), ";") {
		key, value, _ := strings.Cut(strings.TrimSpace(pair), "=")
		if key = strings.TrimSpace(key); key == name {
			values = append(values, strings.TrimSpace(value))
		} else if key != "" {
			names = append(names, key)
		}
	}
	values = slices.Compact(values)
	switch len(values) {
	case 0:
		return nil, fmt.Errorf("%s has no such cookie, there are %q", owner, names[:min(len(names), 20)])
	case 1:
		return []byte(values[0]), nil
	}
	return nil, fmt.Errorf("%s has %d values for this cookie", owner, len(values))
}

// fit makes the lengths of a request count the values named in its body, and not their
// names. A length that was wrong stays so.
func (f *filler) fit(request []byte) ([]byte, error) {
	parsed, rest := engine.ParseRequest(request)
	content := parsed.Content()
	// The hooks of the body come after those of the head, and none is used up here.
	next, places := f.next, len(f.places)
	defer func() { f.next, f.places = next, f.places[:places] }()
	if _, _, _, err := f.text(request[:len(request)-len(rest)-len(parsed.Body.Bytes)]); err != nil {
		return request, err
	}
	if !f.asText && (len(rest) > 0 || parsed.AmbiguousFraming() || !parsed.Complete) {
		first := f.next
		for _, r := range f.renewed(request[len(request)-len(rest)-len(parsed.Body.Bytes):]) {
			if len(r.value) != r.end-r.start {
				return request, invalid("not sent: the new addresses of the hooks have another size, and nothing says which length of this request has to follow: send raw bytes")
			}
		}
		f.next = first
	}
	filled, _, _, err := f.text(content)
	if err != nil || len(filled) == len(content) || len(rest) > 0 || parsed.AmbiguousFraming() || !parsed.Complete {
		return request, err
	}
	// Bytes that no message has take the place of the body, then the names do.
	marks := bytes.Repeat([]byte{0}, len(filled))
	out, err := parsed.Patch().SetBody(marks).Bytes()
	if err != nil {
		return request, nil // nothing says which length to change
	}
	at := bytes.LastIndex(out, marks)
	return slices.Concat(out[:at], content, out[at+len(marks):]), nil
}

// named returns the names that a request was sent with the values of. Those of hooks
// are left out, which have more to say: replaced is true with them too.
func (p *project) named(ctx context.Context, exchange int64) (names []string, replaced bool, err error) {
	templates, err := p.store.Templates(ctx, exchange)
	if err != nil {
		return nil, false, err
	}
	for _, template := range templates {
		for _, name := range edit.Placeholders(template) {
			replaced = true
			if !name.OOB && !slices.Contains(names, name.Text) {
				names = append(names, name.Text)
			}
		}
	}
	return names, replaced, nil
}
