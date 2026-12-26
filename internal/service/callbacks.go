package service

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/store"
)

// placesIn are the fields of the requests that have hooks, by exchange.
type placesIn map[int64][]edit.Field

func (p placesIn) of(h *store.Hook) string {
	if h.Exchange == 0 {
		if h.Sequence == 0 {
			return ""
		}
		return strings.TrimSuffix(fmt.Sprintf("step %d of the connection %s", h.Step+1, h.ConnectionName), " of the connection ")
	}
	return edit.Locate(p[h.Exchange], h.Name)
}

func (v *reader) places(ctx context.Context, exchanges []int64) (placesIn, error) {
	all := placesIn{}
	for _, id := range exchanges {
		if _, known := all[id]; id == 0 || known {
			continue
		}
		stored, err := v.store.Request(ctx, id)
		if err != nil {
			return nil, wrap(err, exchangeID(id))
		}
		all[id] = edit.Fields(stored.Bytes, stored.Listing)
	}
	return all, nil
}

// hooksOf describes the hooks of an exchange, the first one written first.
func (v *reader) hooksOf(ctx context.Context, f store.HookFilter) (all []Hook, more int, err error) {
	hooks, err := v.store.Hooks(ctx, f, -1)
	if err != nil || len(hooks) == 0 {
		return nil, 0, err
	}
	places, err := v.places(ctx, []int64{f.Exchange})
	if err != nil {
		return nil, 0, err
	}
	slices.Reverse(hooks)
	for i := range hooks[:min(len(hooks), maxHooksShown)] {
		all = append(all, v.newHook(&hooks[i], places.of(&hooks[i])))
	}
	return all, len(hooks) - len(all), nil
}

func (v *reader) interaction(i *store.Interaction, where string) Interaction {
	one := Interaction{ID: interactionID(i.ID), Hook: hookID(i.Hook), Place: where, Type: i.Type, At: i.At, Source: i.Source}
	if i.Exchange != 0 {
		one.Exchange = exchangeID(i.Exchange)
	}
	return one
}

func (v *reader) interactionExcerpt(i *store.Interaction, from, length int) *Excerpt {
	content, problem := received(i)
	e := excerpt(v.callback(content), from, length)
	e.Problem = problem
	return e
}

// A callback is the text of an interaction, in parts. The end of one may be missing,
// and be in the middle of the text: half a secret is looked for there too.
type callback []struct {
	text []byte
	cut  bool
}

func (c callback) bytes() (all []byte) {
	for _, part := range c {
		all = append(all, part.text...)
	}
	return all
}

// callback returns a text as the reader sees it.
func (v *reader) callback(c callback) (all []byte) {
	v.secrets.Content(c.bytes())
	for _, part := range c {
		all = append(all, v.secrets.Mask(part.text, part.cut).Bytes...)
	}
	return all
}

// received writes an interaction as whoever made it would: a request with its headers
// and its body, a mail, or a question. The server gives fields, so that the order of
// the headers is not the one that came. problem says what the server left out.
func received(i *store.Interaction) (content callback, problem string) {
	var data struct {
		Name string `json:"qname"`
		Kind string `json:"qtype"`

		Method  string            `json:"method"`
		Path    string            `json:"path"`
		Headers map[string]string `json:"headers"`
		Body    string            `json:"body"`

		Helo    string   `json:"helo"`
		From    string   `json:"mail_from"`
		To      []string `json:"rcpt_to"`
		Subject string   `json:"subject"`

		Truncated     bool `json:"truncated"`
		PathTruncated bool `json:"path_truncated"`
		BodySkipped   bool `json:"body_skipped"`
	}
	lenient := json.JoinOptions(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	if err := json.Unmarshal(i.Data, &data, lenient); err != nil {
		return callback{{text: i.Data}}, ""
	}
	var problems []string
	if data.PathTruncated {
		problems = append(problems, "Hookd kept only the start of the path")
	}
	if data.Truncated {
		problems = append(problems, "Hookd kept only the start of the body")
	}
	if data.BodySkipped {
		problems = append(problems, "Hookd did not keep the body")
	}
	problem = strings.Join(problems, "; ")
	var b strings.Builder
	switch i.Type {
	case "dns":
		return callback{{text: []byte(strings.TrimSpace(data.Kind + " " + data.Name))}}, problem
	case "http":
		content = callback{{text: []byte(data.Method + " " + data.Path), cut: data.PathTruncated}}
		b.WriteString("\n")
		for _, name := range slices.Sorted(maps.Keys(data.Headers)) {
			fmt.Fprintf(&b, "%s: %s\n", name, data.Headers[name])
		}
	case "smtp":
		fmt.Fprintf(&b, "HELO %s\nMAIL FROM: %s\nRCPT TO: %s\nSubject: %s\n", data.Helo, data.From, strings.Join(data.To, ", "), data.Subject)
	default:
		return callback{{text: i.Data}}, problem
	}
	if data.Body != "" {
		b.WriteString("\n" + data.Body)
	}
	return append(content, callback{{text: []byte(b.String()), cut: data.Truncated}}...), problem
}
