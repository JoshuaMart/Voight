package service

import (
	"bytes"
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

// given tells the names of secrets, and the labels, that the caller wrote from the
// text that a recorded request already had: that one was sent once as it is. A nil
// one takes them all.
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

// fill puts the values of secrets in place of their names, such as
// {{e412.cookie}}, in the sends of a sequence about to run. templates are the
// bytes that were given. Anything else between braces goes as it is.
func (p *reader) fill(ctx context.Context, sequence *engine.Sequence, how plan) (templates map[[2]int][]byte, err error) {
	connections := slices.Clone(sequence.Connections)
	for i, c := range connections {
		steps := slices.Clone(c.Steps)
		for j, step := range steps {
			keep := func(template []byte) {
				if templates == nil {
					templates = map[[2]int][]byte{}
				}
				templates[[2]int{i, j}] = template
			}
			switch step := step.(type) {
			case engine.Submit:
				filled, changed, err := p.fillRequest(ctx, sequence.Target.Host, step, how.given, how.fit || how.written[[2]int{i, j}])
				if err != nil {
					return nil, err
				}
				if changed {
					keep(engine.List(step.Fields, step.Trailers, step.Body))
					steps[j] = filled
				}
				continue
			case engine.Frames:
				if steps[j], err = p.fillFrames(ctx, sequence.Target.Host, step, how); err != nil {
					return nil, err
				}
				continue
			}
			send, ok := step.(engine.Send)
			if !ok {
				continue
			}
			data, moved, err := p.fillText(ctx, sequence.Target.Host, send.Data, how.given)
			if err != nil {
				return nil, err
			}
			if moved == nil {
				continue
			}
			keep(send.Data)
			split := slices.Clone(send.Split)
			for k, at := range split {
				if split[k], err = moved.offset(at); err != nil {
					return nil, err
				}
			}
			send.Data, send.Split = data, split
			steps[j] = send
		}
		connections[i].Steps = steps
	}
	sequence.Connections = connections
	return templates, nil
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
			return 0, invalid("not sent: the offset %d cuts the name of a secret", at)
		}
	}
	return moved, nil
}

func (p *reader) fillText(ctx context.Context, host string, text []byte, from given) (out []byte, moved replaced, err error) {
	for _, label := range mask.Label.FindAll(text, -1) {
		if p.secrets == nil {
			break
		}
		if from != nil && !from(label) {
			continue
		}
		return nil, nil, invalid("not sent: %s stands for a value that you cannot read. To send that value, name the exchange that has it: {{e412.cookie.session}}, {{e412.set-cookie.session}} or {{e412.authorization}}. Add literal to send the label itself", label)
	}
	at := 0
	for _, place := range edit.Placeholder.FindAllSubmatchIndex(text, -1) {
		part := func(i int) string {
			if place[i] < 0 {
				return ""
			}
			return string(text[place[i]:place[i+1]])
		}
		if from != nil && !from(text[place[0]:place[1]]) {
			continue
		}
		value, err := p.secret(ctx, host, part(2), part(4), part(6))
		if err != nil {
			return nil, nil, invalid("not sent: %s: %s", part(0), err)
		}
		out = append(append(out, text[at:place[0]]...), value...)
		moved = append(moved, struct{ start, end, size int }{place[0], place[1], len(value)})
		at = place[1]
	}
	if moved == nil {
		return text, nil, nil
	}
	return append(out, text[at:]...), moved, nil
}

// secret returns the value that a name stands for. It never leaves for another
// host than its own: a name would be a way to send a secret elsewhere.
func (p *reader) secret(ctx context.Context, host, owner, kind, name string) ([]byte, error) {
	id, err := parseExchangeID(owner)
	if err != nil {
		return nil, errors.New("a secret is taken from an exchange, such as {{e412.cookie}}; add literal to send the braces as they are")
	}
	e, err := p.store.Exchange(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%s does not exist in this project", owner)
	}
	if err != nil {
		return nil, err
	}
	if to := scope.Host(host); e.Host != to {
		return nil, fmt.Errorf("it belongs to %s, and this goes to %s", e.Host, to)
	}
	var headers []string
	if kind == mask.SetCookie {
		responses, err := p.store.Responses(ctx, id)
		if err != nil {
			return nil, err
		}
		if resp := final(responses); resp != nil {
			for _, h := range resp.Lookup(kind) {
				pair, _, _ := strings.Cut(h.Value.String(), ";")
				headers = append(headers, pair)
			}
		}
	} else {
		stored, err := p.store.Request(ctx, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if err == nil {
			for _, h := range parseRequest(stored.Bytes, stored.Listing).Lookup(kind) {
				headers = append(headers, h.Value.String())
			}
		}
	}
	cookies := kind == mask.Cookie || kind == mask.SetCookie
	switch {
	case len(headers) == 0:
		return nil, fmt.Errorf("%s has no header %s", owner, kind)
	case !cookies && name != "":
		return nil, fmt.Errorf("the header %s has no part named %q", kind, name)
	case !cookies && len(headers) > 1:
		return nil, fmt.Errorf("%s has %d headers %s", owner, len(headers), kind)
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

// fit makes the lengths of a request count the values of the secrets named in its
// body, and not their names. A length that was wrong stays so.
func (p *reader) fit(ctx context.Context, host string, request []byte, from given) ([]byte, error) {
	parsed, rest := engine.ParseRequest(request)
	content := parsed.Content()
	filled, moved, err := p.fillText(ctx, host, content, from)
	if err != nil || moved == nil || len(rest) > 0 || parsed.AmbiguousFraming() || !parsed.Complete {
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

// named returns the names of the secrets that a request was sent with.
func (p *project) named(ctx context.Context, exchange int64) ([]string, error) {
	templates, err := p.store.Templates(ctx, exchange)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, template := range templates {
		for _, name := range edit.Placeholder.FindAll(template, -1) {
			if !slices.Contains(names, string(name)) {
				names = append(names, string(name))
			}
		}
	}
	return names, nil
}
