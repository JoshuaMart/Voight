package service

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/mask"
	"github.com/JoshuaMart/voight/internal/proxy"
	"github.com/JoshuaMart/voight/internal/store"
)

// Owner is the actor who sees everything in clear. Any other one reads through
// the masking, a new kind of actor included, but for the agents of [Options.InClear].
const Owner = "owner"

// AgentPrefix comes before the name of an agent in its actor.
const AgentPrefix = "agent:"

// secrets is the index of a project, brought up to date before each answer to an
// agent. It is made at the first one.
type secrets struct {
	mu      sync.Mutex // held while it is brought up to date
	index   *mask.Index
	last    int64   // the last exchange seen
	open    []int64 // those seen before their end
	setting int64
	sent    int64 // the last send seen
	// The last credential of an identity and the last callback seen.
	credential, interaction int64
}

const (
	headsPage = 1000
	// headsAsked bounds the exchanges asked for by their identifiers at once.
	headsAsked = 500
)

// A reader reads a project for someone. Without secrets, it is someone who sees them in
// clear.
type reader struct {
	*project
	actor   string
	secrets *mask.Index
}

// readFor returns how an actor reads the project, with all that was recorded so
// far known.
func (p *project) readFor(ctx context.Context, actor string) (*reader, error) {
	v := &reader{project: p, actor: actor}
	return v, v.learn(ctx)
}

// learned returns the secrets of the project, those recorded a moment ago included.
func (p *project) learned(ctx context.Context) (*mask.Index, error) {
	s := &p.secrets
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.index == nil {
		s.index = mask.New()
	}
	s.index.Add("hookd.key", p.hookd.key())
	if err := s.refresh(ctx, p.store); err != nil {
		return nil, p.failure(ctx, fmt.Errorf("the secrets of the project cannot be read, so nothing is shown: %w", err))
	}
	return s.index, nil
}

// learn brings the secrets up to date with what was recorded during the call. The owner
// may have taken the clear reading back meanwhile: the reader then hides them from here
// on. One that hides them does so until its end.
func (v *reader) learn(ctx context.Context) error {
	if v.secrets == nil && v.clear(v.actor) {
		return nil
	}
	index, err := v.learned(ctx)
	if err != nil {
		return err
	}
	v.secrets = index
	return nil
}

func (p *project) clear(actor string) bool {
	return actor == Owner || p.inClear != nil && p.inClear(actor)
}

func (s *secrets) refresh(ctx context.Context, from *store.Store) error {
	hidden, err := from.HookSecrets(ctx)
	if err != nil {
		return err
	}
	for _, secret := range hidden {
		s.index.Add("hookd.secret", secret)
	}
	credentials, err := from.CredentialsSince(ctx, s.credential)
	if err != nil {
		return err
	}
	for _, c := range credentials {
		if s.index.Own(c.Identity, c.Kind, c.Name, string(c.Value)) {
			// What was read before this name was known may have other values of it.
			s.last, s.sent, s.interaction, s.open = 0, 0, 0, nil
		}
		s.credential = c.ID
	}
	s.interaction, err = from.EachInteraction(ctx, s.interaction, func(i *store.Interaction) {
		text, _ := received(i)
		content := text.bytes()
		if i.Type == "http" {
			s.index.Head(headOf(content))
		}
		s.index.Content(content)
	})
	if err != nil {
		return err
	}
	rules, last, err := from.SettingsSince(ctx, settingRule, s.setting)
	if err != nil {
		return err
	}
	for _, value := range rules {
		s.rule(value)
	}
	s.setting = last

	var open []int64
	learn := func(all []store.Heads) {
		for _, h := range all {
			for _, head := range h.Heads {
				learnHead(s.index, head, h.Listing)
			}
			s.index.Content(h.Leftover)
			if h.Open {
				open = append(open, h.Exchange)
			}
		}
	}
	for at := 0; at < len(s.open); at += headsAsked {
		all, err := from.Heads(ctx, 0, 0, s.open[at:min(at+headsAsked, len(s.open))])
		if err != nil {
			return err
		}
		learn(all)
	}
	for {
		all, err := from.Heads(ctx, s.last, headsPage, nil)
		if err != nil {
			s.open = append(s.open, open...) // what was learned stays
			return err
		}
		learn(all)
		if len(all) > 0 {
			s.last = all[len(all)-1].Exchange
		}
		if len(all) < headsPage {
			s.open = open
			break
		}
	}
	s.sent, err = from.Sent(ctx, s.sent, func(data []byte, listing bool) {
		if listing {
			learnHead(s.index, data, true)
			return
		}
		requests, rest := engine.ParseRequests(data)
		for _, r := range requests {
			s.index.Head(r.Raw[:r.Body.Offset])
		}
		s.index.Content(rest)
	})
	return err
}

// head learns the secrets of a head, which a body may follow.
func learnHead(index *mask.Index, data []byte, listing bool) {
	if !listing {
		index.Head(headOf(data))
		return
	}
	// A line break in a field makes other headers, once written in HTTP/1.1. So does a
	// colon in a name.
	fields, trailers, _, _ := engine.ReadListing(data)
	var lines []byte
	for _, f := range slices.Concat(fields, trailers) {
		lines = append(lines, f.Name+": "+f.Value+"\n"...)
	}
	index.Head(lines)
}

// headOf cuts the body that follows a head. One without an end is all head.
func headOf(data []byte) []byte {
	for at := 0; ; {
		end := bytes.IndexByte(data[at:], '\n')
		if end < 0 {
			return data
		}
		if line := bytes.TrimRight(data[at:at+end], "\r"); len(line) == 0 && at > 0 {
			return data[:at]
		}
		at += end + 1
	}
}

// rule learns what a rule on a header that authenticates puts or looks for.
func (s *secrets) rule(value []byte) {
	var r proxy.Rule
	if json.Unmarshal(value, &r) != nil || r.Part != "header" {
		return
	}
	for _, text := range []string{r.With, r.Find} {
		s.index.Header(r.Name, text)
		// The credentials may stand alone, without their scheme.
		if text = strings.TrimSpace(text); !strings.Contains(text, " ") && (strings.EqualFold(r.Name, mask.Authorization) || strings.EqualFold(r.Name, mask.ProxyAuthorization)) {
			s.index.Add(strings.ToLower(r.Name), text)
		}
	}
}

// text masks a content before anything is cut from it. cut tells that its end is
// missing.
func (v *reader) text(content []byte, cut bool) []byte {
	return v.masked(content, cut).Bytes
}

func (v *reader) masked(content []byte, cut bool) *mask.Text {
	v.secrets.Content(content)
	return v.secrets.Mask(content, cut)
}

// head returns the head of a message, and body its content as a reader sees it.
func (v *reader) head(m *message) []byte {
	return v.text(m.head(), len(m.Body.Bytes) == 0 && !m.Complete)
}

func (v *reader) body(m *message) (body []byte, encoding, problem string) {
	body, encoding, problem = m.content()
	return v.text(body, problem != "" || !m.Complete), encoding, problem
}

// notices are those of a message, whose offsets are in what the reader sees of the
// bytes on the wire.
func (v *reader) notices(m *message) []Notice {
	all := newNotices(m.Notices)
	if v.secrets != nil && len(all) > 0 {
		wire := v.masked(m.record, !m.Complete)
		for i := range all {
			all[i].Offset = wire.Offset(all[i].Offset)
		}
	}
	return all
}

// form returns a message that is in one piece, as raw does.
func (v *reader) form(stored *store.Request, response bool) []byte {
	if v.secrets == nil {
		return stored.Bytes
	}
	m := &message{kept: int64(len(stored.Bytes)), size: stored.Size, record: stored.Bytes}
	if response {
		m.Message = parseResponse(stored.Bytes, stored.Listing, "").Message
	} else {
		m.Message = parseRequest(stored.Bytes, stored.Listing).Message
	}
	if !stored.Listing {
		m.record = m.Raw
	}
	data, _ := v.raw(m)
	return data
}

// leftover returns what came after the last response, which may be others.
func (v *reader) leftover(l *store.Leftover) (data []byte, note string) {
	if v.secrets == nil {
		return l.Bytes, ""
	}
	rest := l.Bytes
	for bytes.HasPrefix(rest, []byte("HTTP/")) {
		parsed, after := engine.ParseResponse(rest, "")
		m := &message{Message: parsed.Message, record: parsed.Raw, kept: int64(len(parsed.Raw)), size: int64(len(parsed.Raw))}
		one, why := v.raw(m)
		data = append(data, one...)
		if why != "" {
			note = why
		}
		if len(after) >= len(rest) {
			return data, note
		}
		rest = after
	}
	last := v.masked(rest, l.Size > int64(len(l.Bytes)))
	if last.Changed() && note == "" {
		note = noteMasked
	}
	return append(data, last.Bytes...), note
}

// noteMasked goes with raw bytes that are not those of the wire, and noteListing
// with a message that has none.
const (
	noteMasked  = "secrets are masked: these are not the exact bytes"
	noteListing = "this is HTTP/2, which has no text form: its fields one a line, then its body"
)

// raw returns the bytes of a message for an agent. Those that hide a secret under
// their chunks or their compression come without either, and note says so.
func (v *reader) raw(m *message) (data []byte, note string) {
	if v.secrets == nil {
		return m.record, ""
	}
	content, _, problem := m.content()
	body := v.masked(content, problem != "" || !m.Complete)
	wire := v.masked(m.record, !m.Complete)
	switch {
	case !body.Changed() && !wire.Changed():
		return m.record, ""
	case !body.Changed() || bytes.Equal(content, m.Body.Bytes):
		return wire.Bytes, noteMasked
	}
	return append(bytes.Clone(v.head(m)), body.Bytes...), noteMasked + ", and the body is without its chunks and its compression"
}

// show ends every answer: it masks what is left in its texts, or in those of the
// error. The contents were masked before they were cut, so this pass is for the
// rest, and for what a new field forgets. A field with the tag mask:"-" has words
// of Voight only. Nothing is learned here: these texts may be cut, in the middle of a
// label too.
//
// Each operation has it from [enter].
func show[Answer any](v *reader, answer *Answer, err *error) {
	if v == nil {
		return
	}
	// The operation may have recorded new secrets. An answer is masked even for a
	// caller that left.
	if failed := v.learn(context.Background()); failed != nil {
		var none Answer
		*answer, *err = none, failed
		return
	}
	if v.secrets == nil {
		return
	}
	if *err != nil {
		var known *Error
		if !errors.As(*err, &known) {
			known = &Error{Kind: KindInternal, Message: (*err).Error()}
		}
		*err = rewrite(reflect.ValueOf(known), v).Interface().(*Error)
		return
	}
	reflect.ValueOf(answer).Elem().Set(rewrite(reflect.ValueOf(answer).Elem(), v))
}

var timeType = reflect.TypeFor[time.Time]()

// rewrite returns a copy of a value with its texts masked. The value itself may be
// shared with the project.
func rewrite(value reflect.Value, v *reader) reflect.Value {
	switch value.Kind() {
	case reflect.String:
		if value.Len() < mask.MinLength {
			return value
		}
		out := reflect.New(value.Type()).Elem()
		out.SetString(string(v.secrets.Mask([]byte(value.String()), false).Bytes))
		return out
	case reflect.Pointer:
		if value.IsNil() {
			return value
		}
		out := reflect.New(value.Type().Elem())
		out.Elem().Set(rewrite(value.Elem(), v))
		return out
	case reflect.Interface:
		if value.IsNil() {
			return value
		}
		out := reflect.New(value.Type()).Elem()
		out.Set(rewrite(value.Elem(), v))
		return out
	case reflect.Slice:
		if value.IsNil() {
			return value
		}
		if value.Type().Elem().Kind() == reflect.Uint8 {
			return reflect.ValueOf(v.secrets.Mask(bytes.Clone(value.Bytes()), false).Bytes).Convert(value.Type())
		}
		out := reflect.MakeSlice(value.Type(), value.Len(), value.Len())
		for i := range value.Len() {
			out.Index(i).Set(rewrite(value.Index(i), v))
		}
		return out
	case reflect.Map:
		if value.IsNil() {
			return value
		}
		out := reflect.MakeMap(value.Type())
		for key, element := range value.Seq2() {
			out.SetMapIndex(rewrite(key, v), rewrite(element, v))
		}
		return out
	case reflect.Struct:
		out := reflect.New(value.Type()).Elem()
		out.Set(value)
		if value.Type() != timeType {
			rewriteFields(out, v)
		}
		return out
	}
	return value
}

// rewriteFields masks the fields of a struct in place. Those of an embedded struct
// are its own, even when the name of its type is not exported.
func rewriteFields(of reflect.Value, v *reader) {
	for i := range of.NumField() {
		switch field := of.Type().Field(i); {
		case field.Tag.Get("mask") == "-":
		case field.IsExported():
			of.Field(i).Set(rewrite(of.Field(i), v))
		case field.Anonymous && field.Type.Kind() == reflect.Struct:
			rewriteFields(of.Field(i), v)
		}
	}
}

// exportBlank writes a copy of the project without its secrets. Those that only a
// page shows are learned from the copy first, as reading the page would.
func (v *reader) exportBlank(ctx context.Context, path, work string) error {
	content := func(p store.Piece) ([]byte, string) {
		raw := append(bytes.Clone(p.Head), p.Body...)
		var m message
		if p.Response {
			m = message{Message: parseResponse(raw, p.Listing, p.Method).Message}
		} else {
			m = message{Message: parseRequest(raw, p.Listing).Message}
		}
		content, _, problem := m.content()
		return content, problem
	}
	learn := store.Blanker{
		Blank: func(data []byte, _ bool) []byte {
			v.secrets.Content(data)
			return data
		},
		Clean: func(p store.Piece) bool {
			content, _ := content(p)
			v.secrets.Content(content)
			return true
		},
		Callback: func(data []byte) []byte { return data }, // all of it was read already
	}
	blank := store.Blanker{
		Blank: v.secrets.Blank,
		Clean: func(p store.Piece) bool {
			content, problem := content(p)
			return !v.secrets.Mask(content, p.Cut || problem != "").Changed()
		},
		Callback: v.blankCallback,
	}
	return v.store.ExportBlank(ctx, path, work, func(copied *store.Store) error {
		return (&secrets{index: v.secrets}).refresh(ctx, copied)
	}, learn, blank)
}

// blankCallback replaces what may be the start of a secret at the end of the texts that
// Hookd cut, in the JSON that it gave.
func (v *reader) blankCallback(data []byte) []byte {
	var fields map[string]jsontext.Value
	lenient := json.JoinOptions(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	if json.Unmarshal(data, &fields, lenient) != nil {
		return data
	}
	for flag, name := range map[string]string{"path_truncated": "path", "truncated": "body"} {
		if string(fields[flag]) != "true" || fields[name].Kind() != '"' {
			continue
		}
		text, err := jsontext.AppendQuote(nil, bytes.ToValidUTF8(v.secrets.Blank(jsonText(fields[name]), true), []byte("*")))
		if err != nil {
			return []byte("{}") // it cannot be told what is left in it
		}
		fields[name] = text
	}
	clean, err := json.Marshal(fields, lenient, json.Deterministic(true))
	if err != nil {
		return []byte("{}")
	}
	return clean
}
