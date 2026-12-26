package service

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/proxy"
	"github.com/JoshuaMart/voight/internal/scope"
	"github.com/JoshuaMart/voight/internal/store"
)

// proxyActor is the actor of the browser's traffic.
const proxyActor = "proxy"

// maxHosts bounds the hosts counted: a browser may meet any number of them.
const maxHosts = 1000

// traffic is what the proxy tells of a project since it was opened. The history
// has the rest.
type traffic struct {
	mu       sync.Mutex
	routes   map[*route]struct{}
	ignored  map[string]*tally
	problems map[problemKey]*tally
	others   int // connections and problems past maxHosts
}

// A route is a connection of the browser, with what was decided for its host.
type route struct {
	host string
	how  treatment
}

type treatment int

const (
	readIt treatment = iota
	hideIt
	ignoreIt
)

type problemKey struct {
	kind proxy.ReportKind
	host string
}

type tally struct {
	count  int
	last   time.Time
	detail string
}

func (s Settings) treat(host string) treatment {
	switch {
	case !s.scope().Contains(host):
		return ignoreIt
	case slices.ContainsFunc(s.NeverDecrypt, func(p string) bool { return scope.Match(p, host) }):
		return hideIt
	}
	return readIt
}

// Route implements [proxy.Backend]. The project stays open until the connection
// is recorded.
func (s *Service) Route(host string) (*proxy.Route, error) {
	ctx, p, release, err := s.use(context.Background())
	if err != nil {
		return nil, err
	}
	r := &route{host: scope.Host(host)}
	p.mu.RLock()
	r.how = p.settings.treat(r.host)
	p.mu.RUnlock()
	t := &p.traffic
	t.mu.Lock()
	if t.routes == nil {
		t.routes = map[*route]struct{}{}
	}
	t.routes[r] = struct{}{}
	t.mu.Unlock()
	return &proxy.Route{
		Context: ctx,
		Release: func() {
			t.mu.Lock()
			delete(t.routes, r)
			t.mu.Unlock()
			release()
		},
		OutOfScope: r.how == ignoreIt, Hidden: r.how == hideIt,
		Rules: func() *proxy.Ruleset {
			p.mu.RLock()
			defer p.mu.RUnlock()
			return p.compiled
		},
		Break: func(method, path string) proxy.Pause { return p.breaks.on(r.host, method, path) },
		Open:  func(c proxy.Connection) proxy.Record { return liveRecord{p.store.Live(opened(c))} },
		Unsent: func(c proxy.Connection, request []byte, reason string) {
			p.store.Unsent(opened(c), request, reason)
		},
	}, nil
}

// A liveRecord gives the streams of a record the type that the proxy knows.
type liveRecord struct{ *store.Live }

func (r liveRecord) Stream(id uint32, fields []engine.Field, original []byte, notes []string) proxy.StreamRecord {
	return r.Live.Stream(id, fields, original, notes)
}

func opened(c proxy.Connection) store.Opened {
	return store.Opened{
		Actor: proxyActor, Scheme: c.Scheme, Host: scope.Host(c.Host), Port: c.Port, Protocol: c.Protocol,
		Info: c.Info, Client: c.Client, Offered: c.Offered, Certificate: c.Certificate,
	}
}

// Report implements [proxy.Backend].
func (s *Service) Report(kind proxy.ReportKind, host, detail string) {
	s.mu.RLock()
	p := s.project
	s.mu.RUnlock()
	if p == nil {
		return
	}
	host = scope.Host(host)
	t := &p.traffic
	t.mu.Lock()
	defer t.mu.Unlock()
	var known *tally
	if kind == proxy.ReportOutOfScope {
		known = count(&t.ignored, host)
	} else {
		known = count(&t.problems, problemKey{kind, host})
	}
	if known == nil {
		t.others++
		return
	}
	known.count++
	known.last, known.detail = time.Now(), detail
}

// count returns the tally of a key, or nil when there are too many.
func count[Key comparable](all *map[Key]*tally, key Key) *tally {
	if *all == nil {
		*all = map[Key]*tally{}
	}
	known := (*all)[key]
	if known == nil && len(*all) < maxHosts {
		known = &tally{}
		(*all)[key] = known
	}
	return known
}

// keptConnections counts those that the settings in force would treat in another
// way.
func (p *project) keptConnections() int {
	settings := p.currentSettings()
	p.traffic.mu.Lock()
	defer p.traffic.mu.Unlock()
	kept := 0
	for r := range p.traffic.routes {
		if settings.treat(r.host) != r.how {
			kept++
		}
	}
	return kept
}

// A ProxyStatus is what goes on in the live proxy. Its counts start when the
// project is opened.
type ProxyStatus struct {
	// Address is empty when the proxy does not run.
	Address     string `json:"address,omitzero"`
	Connections int    `json:"connections"` // of the browser, open now
	// Held is how many of its requests wait at a breakpoint.
	Held int `json:"held,omitzero"`
	Settings
	// KeptConnections is as in a [Configuration].
	KeptConnections int `json:"kept_connections,omitzero"`
	// Ignored are the hosts out of the scope that the browser went to, the busiest
	// first.
	Ignored []IgnoredHost `json:"ignored"`
	// Problems are what the history does not show, the last ones first.
	Problems []Problem `json:"problems"`
	// NotShown is how many hosts and problems are left out of both.
	NotShown  int       `json:"not_shown,omitzero"`
	Recording Recording `json:"recording,omitzero"`
}

// An IgnoredHost is a host out of the scope, whose traffic is neither read nor
// recorded.
type IgnoredHost struct {
	Host        string    `json:"host"`
	Connections int       `json:"connections"`
	Last        time.Time `json:"last"`
	// Excluded is true for a host of the excluded list. The others are only absent
	// from the allowed one.
	Excluded bool `json:"excluded,omitzero"`
}

// A Problem is something that happened to connections of a host.
type Problem struct {
	Kind   string    `json:"kind" mask:"-"`
	Host   string    `json:"host"`
	Count  int       `json:"count"`
	Last   time.Time `json:"last"`
	Detail string    `json:"detail,omitzero"` // of the last time
}

// A Recording says what is missing from the history.
type Recording struct {
	// Failing is why nothing can be written, and Since when.
	Failing string    `json:"failing,omitzero"`
	Since   time.Time `json:"since,omitzero"`
	// Waiting bytes are in memory until they can be written.
	Waiting int `json:"waiting,omitzero"`
	// Missed exchanges are lost, since the last time all went well.
	Missed int `json:"missed,omitzero"`
	// Gaps are the times when exchanges were lost, the last ones first.
	Gaps []Gap `json:"gaps,omitempty"`
}

// A Gap is a time during which exchanges of the browser were not recorded.
type Gap struct {
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	Exchanges int       `json:"exchanges"`
	Reason    string    `json:"reason"`
}

// maxShown bounds each list of a [ProxyStatus], and maxGaps those shown.
const (
	maxShown = 30
	maxGaps  = 5
)

// ProxyStatus returns what goes on in the live proxy.
func (s *Service) ProxyStatus(ctx context.Context, actor string, _ struct{}) (answer *ProxyStatus, err error) {
	ctx, p, release, err := s.useFor(ctx, actor)
	if err != nil {
		return nil, err
	}
	defer release()
	defer show(p, &answer, &err)
	v := &ProxyStatus{
		Address: s.options.Proxy, Settings: p.currentSettings(), KeptConnections: p.keptConnections(),
		Ignored: []IgnoredHost{}, Problems: []Problem{},
	}
	if v.Recording, err = p.recording(ctx, time.Time{}, time.Now()); err != nil {
		return nil, wrap(err, "")
	}
	t := &p.traffic
	t.mu.Lock()
	defer t.mu.Unlock()
	v.Connections, v.NotShown, v.Held = len(t.routes), t.others, p.breaks.count()
	for host, n := range t.ignored {
		if v.treat(host) != ignoreIt {
			continue // added since
		}
		excluded := slices.ContainsFunc(v.Excluded, func(pattern string) bool { return scope.Match(pattern, host) })
		v.Ignored = append(v.Ignored, IgnoredHost{Host: host, Connections: n.count, Last: n.last, Excluded: excluded})
	}
	slices.SortFunc(v.Ignored, func(a, b IgnoredHost) int {
		if a.Connections != b.Connections {
			return b.Connections - a.Connections
		}
		return strings.Compare(a.Host, b.Host)
	})
	for key, n := range t.problems {
		v.Problems = append(v.Problems, Problem{Kind: string(key.kind), Host: key.host, Count: n.count, Last: n.last, Detail: n.detail})
	}
	slices.SortFunc(v.Problems, func(a, b Problem) int { return b.Last.Compare(a.Last) })
	v.NotShown += max(0, len(v.Ignored)-maxShown) + max(0, len(v.Problems)-maxShown)
	v.Ignored, v.Problems = v.Ignored[:min(len(v.Ignored), maxShown)], v.Problems[:min(len(v.Problems), maxShown)]
	return v, nil
}

// recording tells what is missing from the history between two times.
func (p *project) recording(ctx context.Context, from, to time.Time) (Recording, error) {
	state := p.store.Browser()
	r := Recording{Since: state.Since, Waiting: state.Waiting, Missed: state.Missed.Exchanges}
	if state.Failing != nil {
		r.Failing = state.Failing.Error()
	} else {
		r.Waiting = 0 // on their way
	}
	if to.IsZero() {
		return r, nil
	}
	gaps, err := p.store.Gaps(ctx, from, to, maxGaps)
	for _, g := range gaps {
		r.Gaps = append(r.Gaps, Gap(g))
	}
	return r, err
}

// Recording tells whether the traffic of the browser can be written now, for
// whoever watches over it. It is empty when it can, or without a project.
func (s *Service) Recording() Recording {
	s.mu.RLock()
	p := s.project
	s.mu.RUnlock()
	if p == nil {
		return Recording{}
	}
	r, _ := p.recording(context.Background(), time.Now(), time.Time{})
	return r
}

// A Certificate is that of the authority of the proxy.
type Certificate struct {
	Name        string `json:"name"`
	Fingerprint string `json:"sha256"`
	// KeyHash is what Chrome takes to trust the authority for one run.
	KeyHash string `json:"key_hash"`
	PEM     string `json:"pem"`
	// Proxy is where the live proxy listens, empty when it does not.
	Proxy string `json:"proxy,omitzero"`
}

// Certificate returns the certificate that a browser has to trust. Its private
// key never leaves the folder of Voight.
func (s *Service) Certificate(context.Context, string, struct{}) (*Certificate, error) {
	a := s.options.Authority
	if a == nil {
		return nil, &Error{Kind: KindNotFound, Message: "this Voight has no certificate authority"}
	}
	return &Certificate{Name: a.Name(), Fingerprint: a.Fingerprint(), KeyHash: a.KeyHash(), PEM: string(a.CertificatePEM()), Proxy: s.options.Proxy}, nil
}
