package service

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/internal/store"
)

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
	"configure": {"configure", "projects/open", "projects/delete", "rebuild"},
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
