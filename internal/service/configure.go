package service

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/JoshuaMart/voight/internal/proxy"
	"github.com/JoshuaMart/voight/internal/scope"
	"github.com/JoshuaMart/voight/internal/store"
)

// Settings are those of the open project.
type Settings struct {
	// Allowed and Excluded make the scope. Both empty, every host is in scope.
	Allowed  []string `json:"allowed"`
	Excluded []string `json:"excluded"`
	// Rate is the number of requests per second for each host, 0 without limit.
	Rate float64 `json:"rate"`
	// StopAfter is how many failures in a row stop a host, 0 for never. See [failure].
	StopAfter int `json:"stop_after,omitzero"`
	// Headers are those that a request made from a URL gets when it has none of the
	// same name, as "Name: value". See [DefaultHeaders]. Exact bytes, a replay and a
	// sequence get none.
	Headers []string `json:"headers"`
	// NeverDecrypt are the hosts whose tunnels the proxy lets through unread, even
	// in scope.
	NeverDecrypt []string `json:"never_decrypt"`
	// Rules are applied by the proxy, in this order.
	Rules []proxy.Rule `json:"rules"`
}

func (s Settings) scope() scope.Scope {
	return scope.Scope{Allowed: s.Allowed, Excluded: s.Excluded}
}

// The names of the settings in the store.
const (
	settingScope = "scope"
	settingRate  = "rate"
	settingStop  = "stop after"
	settingNever = "never decrypt"
	settingHeads = "headers"
	// settingRule comes before the identifier of a rule. Each has its own setting,
	// so that the history of the changes reads well.
	settingRule = "rule "
)

func (p *project) loadSettings() error {
	var hosts scope.Scope
	var rate float64
	if err := p.store.Setting(p.ctx, settingScope, &hosts); err != nil {
		return err
	}
	if err := p.store.Setting(p.ctx, settingRate, &rate); err != nil {
		return err
	}
	var after int
	if err := p.store.Setting(p.ctx, settingStop, &after); err != nil {
		return err
	}
	var headers []string
	if err := p.store.Setting(p.ctx, settingHeads, &headers); err != nil {
		return err
	}
	if headers == nil { // never set: an empty list is one that was emptied
		headers = []string{browserHeaders}
	}
	p.settings = Settings{Allowed: hosts.Allowed, Excluded: hosts.Excluded, Rate: rate, StopAfter: after, Headers: headers}
	p.limiter.SetRate(rate)
	p.stopper.SetAfter(after)
	if err := p.store.Setting(p.ctx, settingNever, &p.settings.NeverDecrypt); err != nil {
		return err
	}
	if err := p.loadFixes(); err != nil {
		return err
	}
	return p.loadRules()
}

// loadRules reads the rules in the order of their identifiers. Those removed
// count too: an identifier is never used again.
func (p *project) loadRules() error {
	stored, err := p.store.Settings(p.ctx, settingRule)
	if err != nil {
		return err
	}
	var rules []proxy.Rule
	for name, value := range stored {
		number, err := ruleNumber(strings.TrimPrefix(name, settingRule))
		if err != nil {
			return err
		}
		p.lastRule = max(p.lastRule, number)
		var rule *proxy.Rule
		if err := json.Unmarshal(value, &rule); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if rule != nil {
			rules = append(rules, *rule)
		}
	}
	slices.SortFunc(rules, func(a, b proxy.Rule) int {
		first, _ := ruleNumber(a.ID)
		second, _ := ruleNumber(b.ID)
		return first - second
	})
	p.compiled, p.settings.Rules, err = proxy.Compile(rules)
	return err
}

func ruleNumber(id string) (int, error) {
	digits, found := strings.CutPrefix(id, "r")
	n, err := strconv.Atoi(digits)
	if !found || err != nil || n <= 0 {
		return 0, invalid("%q is not a rule such as r1", id)
	}
	return n, nil
}

func (p *project) currentSettings() Settings {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.settings
}

// A ConfigureRequest changes the settings given and leaves the others.
type ConfigureRequest struct {
	// Allowed and Excluded replace a list. An empty one removes it.
	Allowed  *[]string `json:"allowed,omitzero"`
	Excluded *[]string `json:"excluded,omitzero"`
	Rate     *float64  `json:"rate,omitzero"`
	// StopAfter also lifts the stops there are, even when it is the number in force.
	StopAfter *int `json:"stop_after,omitzero"`
	// Headers replaces the list too. An empty one leaves none, and the word "default"
	// stands for those of a browser.
	Headers *[]string `json:"headers,omitzero"`
	// NeverDecrypt replaces the list too.
	NeverDecrypt *[]string `json:"never_decrypt,omitzero"`
	// AddRules come after those in force, and get their identifiers. RemoveRules
	// has the identifiers of rules, such as r1.
	AddRules    []proxy.Rule `json:"add_rules,omitempty"`
	RemoveRules []string     `json:"remove_rules,omitempty"`
	// Identities makes or changes accounts of the target, and RemoveIdentities forgets
	// some, by their names. What they hid stays hidden.
	Identities       []IdentityRequest `json:"identities,omitempty"`
	RemoveIdentities []string          `json:"remove_identities,omitempty"`
	// History asks for the last changes too, and Before for those older than this
	// one, to read on.
	History bool  `json:"history,omitzero"`
	Before  int64 `json:"before,omitzero"`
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
	hosts("headers", r.Headers)
	if r.Rate != nil {
		w.add("rate %v", *r.Rate)
	}
	if r.StopAfter != nil {
		w.add("stop after %d", *r.StopAfter)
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

// A Configuration is the settings in force.
type Configuration struct {
	Project string `json:"project" mask:"-"`
	Settings
	// Identities are the accounts of the target, without their values.
	Identities []Identity `json:"identities,omitempty"`
	// KeptConnections is how many connections of the browser, opened before a
	// change, are still treated as they were then.
	KeptConnections int `json:"kept_connections,omitzero"`
	// Stopped are the hosts that failed too many times in a row.
	Stopped []string `json:"stopped,omitempty"`
	Changes []Change `json:"changes,omitzero"`
	// ChangesLeft is how many are older than the last one of Changes.
	ChangesLeft int `json:"changes_left,omitzero"`
}

// A Change is one value that a setting took.
type Change struct {
	ID    int64          `json:"id"`
	Name  string         `json:"name"`
	Value jsontext.Value `json:"value"`
	Actor string         `json:"actor" mask:"-"`
	At    time.Time      `json:"at"`
}

const (
	// maxChanges bounds the changes shown.
	maxChanges = 50
	// maxStopAfter bounds the failures that a refusal lists.
	maxStopAfter = 20
)

// Configure changes the settings of the open project and returns them. It
// applies to the connections that open next.
func (s *Service) Configure(ctx context.Context, actor string, r ConfigureRequest) (answer *Configuration, err error) {
	ctx, p, done, err := enter(ctx, s, actor, &answer, &err)
	if err != nil {
		return nil, err
	}
	defer done()
	if r.Before < 0 || r.Before > 0 && !r.History {
		return nil, invalid("\"before\" is the identifier of a change, and goes with the history")
	}
	err = p.changeIdentities(ctx, actor, r.Identities, r.RemoveIdentities, func() error { return p.configure(actor, r) })
	if err != nil {
		return nil, err
	}
	c := &Configuration{Project: p.name, Settings: p.currentSettings(), KeptConnections: p.keptConnections(), Stopped: p.stopper.Hosts()}
	if c.Identities, err = p.listIdentities(ctx); err != nil {
		return nil, wrap(err, "")
	}
	if r.History {
		changes, left, err := p.store.Changes(ctx, r.Before, maxChanges)
		if err != nil {
			return nil, wrap(err, "")
		}
		c.ChangesLeft = left
		c.Changes = []Change{}
		for _, change := range changes {
			if p.secrets != nil && strings.HasPrefix(change.Name, settingFix) {
				change.Value = withoutPath(change.Value)
			}
			c.Changes = append(c.Changes, newChange(change))
		}
	}
	return c, nil
}

func newChange(c store.Change) Change {
	return Change{ID: c.ID, Name: c.Name, Value: jsontext.Value(c.Value), Actor: c.Actor, At: c.At}
}

// withoutPath takes the path out of a correction of the routes. It may have a piece of a
// secret with a slash, that no mask would recognize. The sitemap shows the route.
func withoutPath(value []byte) []byte {
	var fix map[string]jsontext.Value
	if json.Unmarshal(value, &fix) != nil || fix == nil {
		return value // it was removed
	}
	delete(fix, "template")
	left, err := json.Marshal(fix, json.Deterministic(true))
	if err != nil {
		return []byte("null")
	}
	return left
}

func (p *project) configure(actor string, r ConfigureRequest) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	next := p.settings
	if r.Allowed != nil {
		next.Allowed = *r.Allowed
	}
	if r.Excluded != nil {
		next.Excluded = *r.Excluded
	}
	if r.Rate != nil {
		next.Rate = *r.Rate
	}
	if next.Rate < 0 || math.IsNaN(next.Rate) || math.IsInf(next.Rate, 0) {
		return invalid("the rate is a number of requests per second, or 0 for no limit")
	}
	if r.StopAfter != nil {
		if next.StopAfter = *r.StopAfter; next.StopAfter < 0 || next.StopAfter > maxStopAfter {
			return invalid("a host is stopped after 1 to %d failures in a row, or 0 for never", maxStopAfter)
		}
	}
	hosts, err := scope.New(next.Allowed, next.Excluded)
	if err != nil {
		return invalid("%s", err)
	}
	next.Allowed, next.Excluded = hosts.Allowed, hosts.Excluded
	changed := map[string]any{}
	if r.NeverDecrypt != nil {
		never, err := scope.New(*r.NeverDecrypt, nil)
		if err != nil {
			return invalid("%s", err)
		}
		if !slices.Equal(never.Allowed, next.NeverDecrypt) {
			next.NeverDecrypt = never.Allowed
			changed[settingNever] = never.Allowed
		}
	}
	if r.Headers != nil {
		if _, err := DefaultHeaders(*r.Headers); err != nil {
			return err
		}
		if !slices.Equal(*r.Headers, next.Headers) {
			next.Headers = append([]string{}, *r.Headers...)
			changed[settingHeads] = next.Headers
		}
	}
	compiled, lastRule := p.compiled, p.lastRule
	if len(r.AddRules)+len(r.RemoveRules) > 0 {
		next.Rules = slices.Clone(next.Rules)
		for _, id := range r.RemoveRules {
			at := slices.IndexFunc(next.Rules, func(rule proxy.Rule) bool { return rule.ID == id })
			if at < 0 {
				return invalid("no rule is named %q", id)
			}
			next.Rules = slices.Delete(next.Rules, at, at+1)
			changed[settingRule+id] = nil
		}
		for _, rule := range r.AddRules {
			if rule.ID != "" {
				return invalid("Voight gives its identifier to a rule: leave it out")
			}
			lastRule++
			rule.ID = "r" + strconv.Itoa(lastRule)
			next.Rules = append(next.Rules, rule)
		}
		if compiled, next.Rules, err = proxy.Compile(next.Rules); err != nil {
			return invalid("%s", err)
		}
		for _, rule := range next.Rules[len(next.Rules)-len(r.AddRules):] {
			changed[settingRule+rule.ID] = rule
		}
	}
	if !slices.Equal(next.Allowed, p.settings.Allowed) || !slices.Equal(next.Excluded, p.settings.Excluded) {
		changed[settingScope] = hosts
	}
	if next.Rate != p.settings.Rate {
		changed[settingRate] = next.Rate
	}
	if next.StopAfter != p.settings.StopAfter {
		changed[settingStop] = next.StopAfter
	}
	if len(changed) > 0 {
		if err := p.store.Set(actor, changed); err != nil {
			return wrap(err, "")
		}
	}
	if next.Rate != p.settings.Rate {
		p.limiter.SetRate(next.Rate)
	}
	if r.StopAfter != nil {
		p.stopper.SetAfter(next.StopAfter)
	}
	p.settings, p.compiled, p.lastRule = next, compiled, lastRule
	return nil
}
