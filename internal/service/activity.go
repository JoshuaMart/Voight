package service

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/store"
)

// An Asker is a call that is kept when an agent makes it. Asks gives the identifier
// that it names first, if any, and the rest in one line. The line has no value of an
// identity, and a value that is too long is described and not cut: half a secret would
// not be recognized.
type Asker interface {
	Asks() (about, what string)
}

// An Opener is a call that changes the open project. It cannot hold the one that it closes,
// so it is recorded once done, in the project that is then open.
type Opener interface {
	Asker
	Opens()
}

type callKey struct{}

// A journaled is a call in the journal of its project.
type journaled struct {
	id      int64
	project *project
}

// callOf is the call that an operation is made for, or 0.
func callOf(ctx context.Context) int64 {
	call, _ := ctx.Value(callKey{}).(journaled)
	return call.id
}

// Follow makes a call, and records it when an agent asks. A transport makes all of
// them here. The project stays open until the end of the call is written, so that
// opening another one is not to be followed. The operation works on that project too,
// even when another one opens meanwhile: see [Service.use].
func Follow[Answer any](ctx context.Context, s *Service, actor, name string, request any, do func(context.Context) (Answer, error)) (Answer, error) {
	asker, kept := request.(Asker)
	if !kept || actor == Owner {
		return do(ctx)
	}
	if _, opens := request.(Opener); opens {
		answer, err := do(ctx)
		about, what := asker.Asks()
		Follow(context.WithoutCancel(ctx), s, actor, name, line{about, what}, func(context.Context) (struct{}, error) { return struct{}{}, err })
		return answer, err
	}
	_, p, release, err := s.use(ctx)
	if err != nil {
		return do(ctx)
	}
	defer release()
	about, asked := asker.Asks()
	id, err := p.store.BeginCall(store.Call{Actor: actor, At: time.Now(), Name: name, About: brief(about), Asked: asked})
	if err != nil {
		return do(ctx) // see BeginCall
	}
	answer, err := do(context.WithValue(ctx, callKey{}, journaled{id, p}))
	found, failure := "", ""
	if err != nil {
		failure = err.Error()
	} else {
		found = foundBy(answer)
	}
	p.store.EndCall(id, found, failure)
	return answer, err
}

// A line is what an [Opener] asked, to record it like any other.
type line struct{ about, what string }

func (l line) Asks() (about, what string) { return l.about, l.what }

// Misread records a call of an agent that could not be read.
func (s *Service) Misread(ctx context.Context, actor, name string, why error) {
	Follow(ctx, s, actor, name, unread{}, func(context.Context) (struct{}, error) { return struct{}{}, why })
}

type unread struct{}

func (unread) Asks() (about, what string) { return "", "" }

// foundBy says in a few words what an answer has. An exchange that a call made is read
// from the history.
func foundBy(answer any) string {
	switch answer := answer.(type) {
	case *SearchResult:
		if answer.Before != "" {
			return many(len(answer.Exchanges), "exchange") + " and more"
		}
		return many(len(answer.Exchanges), "exchange")
	case *Sequences:
		if answer.Before != "" {
			return many(len(answer.Sequences), "sequence") + " and more"
		}
		return many(len(answer.Sequences), "sequence")
	case *Sitemap:
		if answer.Route == nil {
			return many(answer.Count, "route")
		}
	case *Reading:
		if answer.Found != nil {
			return many(*answer.Found, "match")
		}
	case *Comparison:
		return many(answer.Count, "difference")
	case *OOB:
		if len(answer.Interactions) == 0 && answer.Waited {
			return "no callback"
		}
		if len(answer.Interactions) == 0 {
			return many(len(answer.Hooks)+answer.HooksLeft, "hook")
		}
		return many(len(answer.Interactions)+answer.InteractionsLeft, "callback")
	case *HARExport:
		return many(answer.Exchanges, "exchange")
	}
	return ""
}

func many(n int, what string) string {
	switch {
	case n == 1:
	case strings.HasSuffix(what, "ch"):
		what += "es"
	default:
		what += "s"
	}
	return strconv.Itoa(n) + " " + what
}

// What the line of a call shows of a value, of a note, and of a list.
const (
	maxValue  = 500
	maxNote   = 4000
	maxListed = 20
)

func brief(value string) string { return within(value, maxValue) }

func within(value string, limit int) string {
	if len(value) > limit {
		return fmt.Sprintf("(%d bytes)", len(value))
	}
	return value
}

// A words is the line of a call, in parts.
type words []string

func (w *words) add(format string, args ...any) { *w = append(*w, fmt.Sprintf(format, args...)) }

// value adds a field when it has a value.
func (w *words) value(name, value string) {
	if value != "" {
		w.add("%s %s", name, brief(value))
	}
}

func (w *words) number(name string, value int64) {
	if value != 0 {
		w.add("%s %d", name, value)
	}
}

func (w *words) flag(name string, set bool) {
	if set {
		w.add("%s", name)
	}
}

func (w *words) list(name string, all []string) {
	if len(all) == 0 {
		return
	}
	shown := []string{}
	for _, value := range all[:min(len(all), maxListed)] {
		shown = append(shown, brief(value))
	}
	if left := len(all) - len(shown); left > 0 {
		shown = append(shown, fmt.Sprintf("%d more", left))
	}
	w.add("%s %s", name, strings.Join(shown, ", "))
}

func (w words) String() string {
	if len(w) > maxListed {
		w = append(w[:maxListed:maxListed], fmt.Sprintf("%d more", len(w)-maxListed))
	}
	return strings.Join(w, "; ")
}

// Asks implements [Asker].
func (r SearchRequest) Asks() (about, what string) {
	var w words
	w.value("text", r.Text)
	w.value("in", r.In)
	w.flag("exact", r.Exact)
	w.value("host", r.Host)
	w.value("path", r.Path)
	w.value("method", r.Method)
	w.list("status", r.Status)
	w.value("type", r.Type)
	if r.Min != nil {
		w.add("min size %d", *r.Min)
	}
	if r.Max != nil {
		w.add("max size %d", *r.Max)
	}
	w.value("actor", r.Actor)
	w.value("tag", r.Tag)
	w.value("protocol", r.Protocol)
	w.value("sequence", r.Sequence)
	w.value("route", r.Route)
	w.value("as", r.As)
	if r.NotSent != nil {
		w.add("not sent: %t", *r.NotSent)
	}
	if r.Callback != nil {
		w.add("callback: %t", *r.Callback)
	}
	w.value("before", r.Before)
	if r.Limit != defaultLimit {
		w.number("limit", int64(r.Limit))
	}
	return "", w.String()
}

// Asks implements [Asker].
func (r HARRequest) Asks() (about, what string) {
	var w words
	w.value("to", r.File)
	if _, filter := r.SearchRequest.Asks(); filter != "" {
		w.add("%s", filter)
	}
	return "", w.String()
}

// Asks implements [Asker].
func (r ReadRequest) Asks() (about, what string) {
	var w words
	if part := strings.TrimSpace(r.Side + " " + r.View); part != "" {
		w.add("%s", brief(part))
	}
	w.number("message", int64(r.Message))
	w.value("grep", r.Grep)
	w.value("json", r.JSON)
	w.number("from", int64(r.From))
	w.number("length", int64(r.Length))
	return r.ID, w.String()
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

// Asks implements [Asker].
func (r ReplayRequest) Asks() (about, what string) {
	var w words
	w.list("as", r.As)
	w.edits(r.Edits)
	if r.Raw != nil {
		w.add("raw %s", requestLine(r.Raw, r.Protocol))
	}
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

// Asks implements [Asker].
func (r SendRequest) Asks() (about, what string) {
	var w words
	if r.Raw != nil {
		w.add("raw %s", requestLine(r.Raw, r.Protocol))
	} else {
		w.add("%s", strings.TrimSpace(r.Method+" "+brief(r.URL)))
	}
	if r.Target != nil {
		w.add("to %s", addressOf(r.Target))
	}
	if r.Protocol != "" {
		w.add("over %s", spoken(r.Protocol))
	}
	w.flag("literal", r.Literal)
	w.reads(r.Responses, r.TimeoutMS)
	return "", w.String()
}

// Asks implements [Asker].
func (r SequenceRequest) Asks() (about, what string) {
	var w words
	w.add("to %s", addressOf(&r.Target))
	w.add("%s", many(len(r.Connections), "connection"))
	sends := 0
	for _, c := range r.Connections {
		for _, step := range c.Steps {
			switch {
			case step.Send != nil, len(step.Frames) > 0:
				sends++
			case step.Request != nil:
				sends += max(step.Request.Times, 1)
			}
		}
	}
	w.add("%s", many(sends, "send"))
	if r.TimeoutMS > 0 {
		w.add("timeout %s", millis(r.TimeoutMS))
	}
	w.flag("literal", r.Literal)
	return "", w.String()
}

// Asks implements [Asker].
func (r OOBRequest) Asks() (about, what string) {
	var w words
	if r.Create > 0 {
		w.add("make %s", many(r.Create, "hook"))
	}
	w.value("ttl", r.TTL)
	if r.Wait {
		wait := defaultWait
		if r.TimeoutMS > 0 {
			wait = millis(r.TimeoutMS)
		}
		w.add("wait %s", wait)
	}
	w.value("after", r.After)
	w.value("before", r.Before)
	w.number("from", int64(r.From))
	w.number("length", int64(r.Length))
	return r.ID, w.String()
}

// Asks implements [Asker].
func (r NoteRequest) Asks() (about, what string) {
	var w words
	w.list("tag", r.Tag)
	w.list("remove tag", r.Untag)
	if r.Text != "" {
		w.add("%s", within(r.Text, maxNote))
	}
	return r.ID, w.String()
}

// Asks implements [Asker]. A value of an identity is never there: its name is.
func (r ConfigureRequest) Asks() (about, what string) {
	var w words
	hosts := func(name string, all *[]string) {
		switch {
		case all == nil:
		case len(*all) == 0:
			w.add("%s: none", name)
		default:
			w.list(name, *all)
		}
	}
	hosts("allowed", r.Allowed)
	hosts("excluded", r.Excluded)
	hosts("never decrypt", r.NeverDecrypt)
	if r.Rate != nil {
		w.add("rate %v", *r.Rate)
	}
	for _, rule := range r.AddRules {
		w.add("%s", strings.TrimSpace(fmt.Sprintf("rule: %s %s of the %s %s", brief(rule.Action), brief(rule.Part), brief(rule.On), brief(rule.Name))))
	}
	w.list("remove rule", r.RemoveRules)
	for _, i := range r.Identities {
		parts := words{"identity " + brief(i.Name)}
		parts.value("from", i.From)
		parts.list("take", i.Take)
		parts.list("cookies", names(i.Cookies, "="))
		parts.list("headers", names(i.Headers, ":"))
		parts.list("tokens", names(i.Tokens, "="))
		parts.list("remove", i.Remove)
		parts.list("hosts", i.Hosts)
		w.add("%s", strings.Join(parts, ", "))
	}
	w.list("remove identity", r.RemoveIdentities)
	w.flag("history", r.History)
	w.number("before", r.Before)
	return "", w.String()
}

// names keeps what comes before the separator. What has none may be a value.
func names(all []string, separator string) (names []string) {
	for _, one := range all {
		name, _, found := strings.Cut(one, separator)
		if !found {
			name = "(no name)"
		}
		names = append(names, name)
	}
	return names
}

func spoken(protocol string) string {
	if protocol == engine.ProtocolHTTP2 {
		return "HTTP/2"
	}
	return brief(protocol)
}

func addressOf(t *Target) string {
	address := brief(t.Scheme) + "://" + brief(t.Host)
	if t.Port != 0 {
		address += ":" + strconv.Itoa(t.Port)
	}
	return address
}

// requestLine is the first line of a request, or what stands for it in a listing.
func requestLine(raw *Bytes, protocol string) string {
	data, err := raw.Data()
	if err != nil {
		return "(unreadable)"
	}
	size := fmt.Sprintf("(%d bytes)", len(data))
	if protocol == engine.ProtocolHTTP2 {
		fields, _, _ := strings.Cut(string(data), "\n\n")
		var parts []string
		for line := range strings.SplitSeq(fields, "\n") {
			for _, name := range []string{":method: ", ":path: "} {
				if value, found := strings.CutPrefix(line, name); found {
					parts = append(parts, brief(value))
				}
			}
		}
		return strings.TrimSpace(strings.Join(parts, " ") + " " + size)
	}
	line, _, _ := strings.Cut(string(data), "\n")
	if line = strings.TrimSuffix(line, "\r"); !isText([]byte(line)) || len(line) > maxValue {
		return size
	}
	return line + " " + size
}

// reads adds how the answer is waited for, unless it is as usual.
func (w *words) reads(responses int, timeoutMS int64) {
	if responses > 1 {
		w.add("%d responses", responses)
	}
	if timeoutMS > 0 && millis(timeoutMS) != defaultReadTimeout {
		w.add("timeout %s", millis(timeoutMS))
	}
}

// edits adds those of a replay.
func (w *words) edits(all []edit.Edit) {
	for _, e := range all {
		if e.Op == "convert" {
			w.add("convert to %s", brief(e.To))
			continue
		}
		text := brief(e.Op) + " " + brief(e.Part)
		if e.Name != "" {
			text += " " + brief(e.Name)
		}
		if e.Index != nil {
			text += fmt.Sprintf(" (%d)", *e.Index)
		}
		if e.All {
			text += " (all)"
		}
		if e.Find != "" {
			text += ", in place of " + brief(e.Find)
		}
		switch {
		case len(e.Base64) > 0:
			text += fmt.Sprintf(" = (%d bytes)", len(e.Base64))
		case e.Value.Kind() == '"':
			text += " = " + brief(string(jsonText(e.Value)))
		case len(e.Value) > 0:
			text += " = " + brief(string(e.Value))
		}
		w.add("%s", text)
	}
}

// An ActivityRequest asks what the agents do and did.
type ActivityRequest struct {
	Agent string `json:"agent,omitzero"` // its name, all of them without it
	// Kind keeps the calls that "read", "send", "note" or "configure", those "failed",
	// or the "callback"s alone.
	Kind string `json:"kind,omitzero"`
	// Before keeps to what is older than this call (c12), or this callback (i5) when
	// they are alone, to read on.
	Before string `json:"before,omitzero"`
	Limit  int    `json:"limit,omitzero"` // 100 by default
}

// kinds are the calls of each kind. The others are sorted by something else than their
// names.
var kinds = map[string][]string{
	"read":      {"search", "sequences", "read", "raw", "compare", "draft", "oob", "activity", "sitemap", "proxy", "proxy/certificate", "projects", "projects/export", "projects/export-har"},
	"send":      {"send", "replay", "sequence"},
	"note":      {"note"},
	"configure": {"configure", "projects/open", "rebuild"},
	"failed":    nil,
	"callback":  nil,
}

// Asks implements [Asker].
func (r ActivityRequest) Asks() (about, what string) {
	var w words
	w.value("agent", r.Agent)
	w.value("kind", r.Kind)
	w.value("before", r.Before)
	w.number("limit", int64(r.Limit))
	return "", w.String()
}

// An Activity is what the agents do and did in the open project.
type Activity struct {
	// Agents are all those that made a call.
	Agents []Agent `json:"agents"`
	// Calls has the last one first.
	Calls []Call `json:"calls"`
	// Callbacks are what the hooks of the agent received over the time of these calls,
	// the last one first, and CallbacksLeft how many are left out.
	Callbacks     []Interaction `json:"callbacks,omitempty"`
	CallbacksLeft int           `json:"callbacks_left,omitzero"`
	// Before is what to give to read on, when there is more.
	Before string `json:"before,omitzero" mask:"-"`
}

// An Agent is one that made calls.
type Agent struct {
	Name  string `json:"name" mask:"-"`
	Actor string `json:"actor" mask:"-"`
	// InClear is true for one that reads the secrets.
	InClear bool      `json:"in_clear,omitzero"`
	Calls   int       `json:"calls"`
	Last    time.Time `json:"last"`
	// Running are its calls that have not ended.
	Running []Call `json:"running,omitempty"`
}

// A Call is what an agent asked of Voight.
type Call struct {
	ID    string    `json:"id" mask:"-"`
	Actor string    `json:"actor" mask:"-"`
	At    time.Time `json:"at"`
	Ended time.Time `json:"ended_at,omitzero"`      // absent while it runs
	Name  string    `json:"name" mask:"-"`          // such as "replay"
	Kind  string    `json:"kind,omitzero" mask:"-"` // as in an [ActivityRequest], by its name alone
	About string    `json:"about,omitzero"`         // the identifier that it names first
	Asked string    `json:"asked,omitzero"`         // the rest, in one line
	Found string    `json:"found,omitzero"`
	Error string    `json:"error,omitzero"`
	// Exchanges are the first ones that it made, Made how many there are, and Statuses
	// counts them by status when there are several. 0 stands for no response.
	Exchanges []Exchange  `json:"exchanges,omitempty"`
	Made      int         `json:"made,omitzero"`
	Statuses  map[int]int `json:"statuses,omitempty"`
}

const (
	defaultCalls   = 100
	maxCalls       = 500
	callExchanges  = 10
	runningShown   = 5
	callbacksShown = 100
	callbackShown  = 200 // bytes of one
	calls          = 'c'
)

func callID(id int64) string { return string(calls) + strconv.FormatInt(id, 10) }

// Activity tells what the agents do and did.
func (s *Service) Activity(ctx context.Context, actor string, r ActivityRequest) (answer *Activity, err error) {
	names, known := kinds[r.Kind]
	switch {
	case r.Kind != "" && !known:
		return nil, invalid("%q is not a kind: read, send, note, configure, failed or callback", r.Kind)
	case r.Limit < 0 || r.Limit > maxCalls:
		return nil, invalid("the limit is from 1 to %d", maxCalls)
	}
	only := r.Kind == "callback"
	filter := store.CallFilter{Names: names, Failed: r.Kind == "failed"}
	if r.Agent != "" {
		filter.Actor = AgentPrefix + r.Agent
	}
	var before int64
	if r.Before != "" {
		first := byte(calls)
		if only {
			first = interactions
		}
		if before, err = strconv.ParseInt(strings.TrimPrefix(r.Before, string(first)), 10, 64); err != nil || before <= 0 || r.Before[0] != first {
			return nil, invalid("%q is not an identifier such as %c12", r.Before, first)
		}
	}
	limit := r.Limit
	if limit == 0 {
		limit = defaultCalls
	}
	ctx, v, done, err := enter(ctx, s, actor, &answer, &err)
	if err != nil {
		return nil, err
	}
	defer done()
	answer = &Activity{Agents: []Agent{}, Calls: []Call{}}
	if answer.Agents, err = v.agents(ctx); err != nil {
		return nil, wrap(err, "")
	}
	if only {
		return answer, wrap(v.callbacks(ctx, answer, store.InteractionFilter{Actor: filter.Actor, Before: before}, limit, true), "")
	}
	var until time.Time
	if filter.Before = before; before != 0 {
		next, err := v.store.Calls(ctx, store.CallFilter{Before: before + 1}, 1)
		if err != nil {
			return nil, wrap(err, "")
		}
		if len(next) > 0 && next[0].ID == before {
			until = next[0].At
		}
	}
	found, err := v.store.Calls(ctx, filter, limit+1)
	if err != nil {
		return nil, wrap(err, "")
	}
	var since time.Time
	if len(found) > limit {
		found = found[:limit]
		answer.Before, since = callID(found[limit-1].ID), found[limit-1].At
	}
	if answer.Calls, err = v.calls(ctx, found); err != nil {
		return nil, wrap(err, "")
	}
	if r.Kind != "" {
		return answer, nil
	}
	return answer, wrap(v.callbacks(ctx, answer, store.InteractionFilter{Actor: filter.Actor, Since: since, Until: until}, callbacksShown, false), "")
}

func (v *reader) agents(ctx context.Context) ([]Agent, error) {
	callers, err := v.store.Callers(ctx)
	if err != nil {
		return nil, err
	}
	all := []Agent{}
	for _, c := range callers {
		a := Agent{Name: strings.TrimPrefix(c.Actor, AgentPrefix), Actor: c.Actor, InClear: v.clear(c.Actor), Calls: c.Calls, Last: c.Last}
		running, err := v.store.Calls(ctx, store.CallFilter{Actor: c.Actor, Running: true}, runningShown)
		if err != nil {
			return nil, err
		}
		for _, call := range running {
			a.Running = append(a.Running, newCall(call))
		}
		all = append(all, a)
	}
	return all, nil
}

func newCall(c store.Call) Call {
	return Call{ID: callID(c.ID), Actor: c.Actor, At: c.At, Ended: c.Ended, Name: c.Name, Kind: kindOfCall(c.Name), About: c.About, Asked: c.Asked, Found: c.Found, Error: c.Error}
}

// kindOfCall is the kind that has the name, if any.
func kindOfCall(name string) string {
	for kind, names := range kinds {
		if slices.Contains(names, name) {
			return kind
		}
	}
	return ""
}

// calls adds to some calls the exchanges that they made.
func (v *reader) calls(ctx context.Context, found []store.Call) ([]Call, error) {
	var ids []int64
	for _, c := range found {
		if slices.Contains(kinds["send"], c.Name) || c.Name == "compare" { // which may send the noise
			ids = append(ids, c.ID)
		}
	}
	made, err := v.store.MadeBy(ctx, ids, callExchanges)
	if err != nil {
		return nil, err
	}
	all := []Call{}
	for _, c := range found {
		call := newCall(c)
		if m := made[c.ID]; m != nil {
			call.Made = m.Count
			for _, e := range m.Exchanges {
				call.Exchanges = append(call.Exchanges, newExchange(e))
			}
			if m.Count > 1 {
				call.Statuses = m.Statuses
			}
		}
		all = append(all, call)
	}
	return all, nil
}

// callbacks adds what the hooks received. more is true when the answer has nothing
// else, and can be read on.
func (v *reader) callbacks(ctx context.Context, answer *Activity, f store.InteractionFilter, limit int, more bool) error {
	found, err := v.store.Interactions(ctx, f, limit+1)
	if err != nil {
		return err
	}
	if len(found) > limit {
		found = found[:limit]
		if more {
			answer.Before = interactionID(found[limit-1].ID)
		} else {
			all, err := v.store.CountInteractions(ctx, f)
			if err != nil {
				return err
			}
			answer.CallbacksLeft = all - limit
		}
	}
	for i := range found {
		one := v.interaction(&found[i], "")
		one.Content = v.interactionExcerpt(&found[i], 0, callbackShown)
		answer.Callbacks = append(answer.Callbacks, one)
	}
	if !more { // they are read among the calls, by time
		slices.SortStableFunc(answer.Callbacks, func(a, b Interaction) int { return b.At.Compare(a.At) })
	}
	return nil
}
