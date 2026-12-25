package service

import (
	"context"
	"math"
	"slices"
	"time"

	"encoding/json/jsontext"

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
}

func (s Settings) scope() scope.Scope {
	return scope.Scope{Allowed: s.Allowed, Excluded: s.Excluded}
}

// The names of the settings in the store.
const (
	settingScope = "scope"
	settingRate  = "rate"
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
	p.settings = Settings{Allowed: hosts.Allowed, Excluded: hosts.Excluded, Rate: rate}
	p.limiter.SetRate(rate)
	return nil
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
	// History asks for the last changes too, and Before for those older than this
	// one, to read on.
	History bool  `json:"history,omitzero"`
	Before  int64 `json:"before,omitzero"`
}

// A Configuration is the settings in force.
type Configuration struct {
	Project string `json:"project"`
	Settings
	Changes []Change `json:"changes,omitzero"`
	// ChangesLeft is how many are older than the last one of Changes.
	ChangesLeft int `json:"changes_left,omitzero"`
}

// A Change is one value that a setting took.
type Change struct {
	ID    int64          `json:"id"`
	Name  string         `json:"name"`
	Value jsontext.Value `json:"value"`
	Actor string         `json:"actor"`
	At    time.Time      `json:"at"`
}

// maxChanges bounds the changes shown.
const maxChanges = 50

// Configure changes the settings of the open project and returns them. It
// applies to the connections that open next.
func (s *Service) Configure(ctx context.Context, actor string, r ConfigureRequest) (*Configuration, error) {
	ctx, p, release, err := s.use(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	if r.Before < 0 || r.Before > 0 && !r.History {
		return nil, invalid("\"before\" is the identifier of a change, and goes with the history")
	}
	if err := p.configure(actor, r); err != nil {
		return nil, err
	}
	c := &Configuration{Project: p.name, Settings: p.currentSettings()}
	if r.History {
		changes, left, err := p.store.Changes(ctx, r.Before, maxChanges)
		if err != nil {
			return nil, wrap(err, "")
		}
		c.ChangesLeft = left
		c.Changes = []Change{}
		for _, change := range changes {
			c.Changes = append(c.Changes, newChange(change))
		}
	}
	return c, nil
}

func newChange(c store.Change) Change {
	return Change{ID: c.ID, Name: c.Name, Value: jsontext.Value(c.Value), Actor: c.Actor, At: c.At}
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
	hosts, err := scope.New(next.Allowed, next.Excluded)
	if err != nil {
		return invalid("%s", err)
	}
	next.Allowed, next.Excluded = hosts.Allowed, hosts.Excluded
	changed := map[string]any{}
	if !slices.Equal(next.Allowed, p.settings.Allowed) || !slices.Equal(next.Excluded, p.settings.Excluded) {
		changed[settingScope] = hosts
	}
	if next.Rate != p.settings.Rate {
		changed[settingRate] = next.Rate
	}
	if len(changed) > 0 {
		if err := p.store.Set(actor, changed); err != nil {
			return wrap(err, "")
		}
	}
	if next.Rate != p.settings.Rate {
		p.limiter.SetRate(next.Rate)
	}
	p.settings = next
	return nil
}
