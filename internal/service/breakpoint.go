package service

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/proxy"
)

// A HoldRequest asks to hold the requests of the browser. Its conditions add up, and
// those absent accept all.
type HoldRequest struct {
	Host   string `json:"host,omitzero"` // exact, or *.lab.test for its subdomains
	Method string `json:"method,omitzero"`
	Path   string `json:"path,omitzero"` // a part of it
	// Seconds is how long each request waits before it leaves unchanged: 60 by default.
	Seconds int `json:"seconds,omitzero"`
}

// How long a request is held. Browsers give up after five minutes.
const (
	defaultHeld = 60
	maxHeld     = 300
)

// Asks implements [Asker].
func (r HoldRequest) Asks() (about, what string) {
	var w words
	w.value("host", r.Host)
	w.value("method", r.Method)
	w.value("path", r.Path)
	w.number("seconds", int64(r.Seconds))
	return "", w.String()
}

// A HoldEvent is a request that starts to wait, or one that no longer does. The first
// event has neither: it says that the breakpoint is set.
type HoldEvent struct {
	Held *Held `json:"held,omitzero"`
	Left *Left `json:"left,omitzero"`
}

// A Held is a request of the browser that waits, as it would leave.
type Held struct {
	ID    string    `json:"id" mask:"-"`
	Since time.Time `json:"since"`
	Until time.Time `json:"until"` // it then leaves unchanged
	// Now is the time of this machine, to count from.
	Now      time.Time `json:"now"`
	Scheme   string    `json:"scheme"`
	Host     string    `json:"host"`
	Port     int       `json:"port"`
	Protocol string    `json:"protocol" mask:"-"`
	Method   string    `json:"method"`
	Path     string    `json:"path"`
	Request  Bytes     `json:"request"`
}

// A Left is a request that no longer waits.
type Left struct {
	ID string `json:"id" mask:"-"`
	// Expired is true when nobody answered in time.
	Expired bool `json:"expired,omitzero"`
	// Exchange is absent when the request was not recorded.
	Exchange string `json:"exchange,omitzero" mask:"-"`
	// NotSent is why the request did not go to its target, if so.
	NotSent string `json:"not_sent,omitzero"`
}

// A ReleaseRequest lets a request go. Raw is what leaves in its place, as it is: a name
// such as {{bob.cookie}} is not replaced.
type ReleaseRequest struct {
	ID  string `json:"id"`
	Raw *Bytes `json:"raw,omitzero"`
}

// Asks implements [Asker].
func (r ReleaseRequest) Asks() (about, what string) {
	if r.Raw != nil {
		what = "changed"
	}
	return r.ID, what
}

// breaks are the breakpoints of a project. Each one lasts as long as its caller.
type breaks struct {
	mu      sync.Mutex
	holds   []*hold
	waiting map[string]*held
	last    int
}

type hold struct {
	when   proxy.When
	wait   time.Duration
	over   chan struct{} // closed once the caller is gone
	fresh  chan struct{} // tells that events has some
	events []HoldEvent
}

type held struct {
	protocol string
	decided  chan []byte // once, by a release
	left     chan Left   // once, when it is released
}

var errAgentHold = invalid("an agent has no breakpoint: the page would wait for it while it waits for the page. Change the requests with a rule, or replay one")

// Hold sets a breakpoint, and tells of each request that it holds. It lasts until yield
// fails, the context ends or the project closes. What waits then leaves unchanged.
func (s *Service) Hold(ctx context.Context, actor string, r HoldRequest, yield func(HoldEvent) error) error {
	if actor != Owner {
		return errAgentHold
	}
	when, err := proxy.When{Host: r.Host, Method: r.Method, Path: r.Path}.Check()
	switch {
	case err != nil:
		return invalid("%s", err)
	case r.Seconds < 0 || r.Seconds > maxHeld:
		return invalid(`"seconds" goes from 1 to %d`, maxHeld)
	case r.Seconds == 0:
		r.Seconds = defaultHeld
	}
	ctx, p, release, err := s.use(ctx)
	if err != nil {
		return err
	}
	defer release()
	h := &hold{when: when, wait: time.Duration(r.Seconds) * time.Second, over: make(chan struct{}), fresh: make(chan struct{}, 1), events: []HoldEvent{{}}}
	h.fresh <- struct{}{}
	b := &p.breaks
	b.mu.Lock()
	b.holds = append(b.holds, h)
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.holds = slices.DeleteFunc(b.holds, func(other *hold) bool { return other == h })
		b.mu.Unlock()
		close(h.over)
	}()
	for {
		select {
		case <-h.fresh:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
		b.mu.Lock()
		events := h.events
		h.events = nil
		b.mu.Unlock()
		for _, e := range events {
			if err := yield(e); err != nil {
				return err
			}
		}
	}
}

// Release lets a held request go, and returns once it has left.
func (s *Service) Release(ctx context.Context, actor string, r ReleaseRequest) (*Left, error) {
	if actor != Owner {
		return nil, errAgentHold
	}
	ctx, p, release, err := s.use(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	var changed []byte
	b := &p.breaks
	b.mu.Lock()
	w := b.waiting[r.ID]
	b.mu.Unlock()
	if w != nil && r.Raw != nil {
		if changed, err = r.Raw.Data(); err != nil {
			return nil, invalid("raw: %s", err)
		}
		if err := proxy.CheckRequest(changed, w.protocol); err != nil {
			return nil, invalid("this is not one whole request, and the browser waits for one answer: %s", err)
		}
	}
	b.mu.Lock()
	w = b.waiting[r.ID]
	if w != nil {
		delete(b.waiting, r.ID)
		w.decided <- changed
	}
	b.mu.Unlock()
	if w == nil {
		return nil, &Error{Kind: KindNotFound, Message: r.ID + " does not wait any more"}
	}
	select {
	case left := <-w.left:
		if left.NotSent != "" {
			return nil, &Error{Kind: KindNotSent, Message: "not sent: " + left.NotSent}
		}
		return &left, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

func (b *breaks) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.waiting)
}

// tell adds an event. The caller holds the lock.
func (h *hold) tell(e HoldEvent) {
	h.events = append(h.events, e)
	select {
	case h.fresh <- struct{}{}:
	default:
	}
}

// on returns what holds a request, or nil when no breakpoint wants it.
func (b *breaks) on(project context.Context, host, method, path string) proxy.Pause {
	b.mu.Lock()
	defer b.mu.Unlock()
	at := slices.IndexFunc(b.holds, func(h *hold) bool { return h.when.Accepts(host, method, path) })
	if at < 0 {
		return nil
	}
	h := b.holds[at]
	return func(ctx context.Context, request proxy.Paused) proxy.Released {
		released := b.pause(ctx, h, request)
		if project.Err() != nil {
			<-ctx.Done() // it follows, and may be late: nothing leaves for a project that closes
		}
		return released
	}
}

func (b *breaks) pause(ctx context.Context, h *hold, request proxy.Paused) proxy.Released {
	w := &held{protocol: request.Protocol, decided: make(chan []byte, 1), left: make(chan Left, 1)}
	b.mu.Lock()
	b.last++
	id := "b" + strconv.Itoa(b.last)
	if b.waiting == nil {
		b.waiting = map[string]*held{}
	}
	b.waiting[id] = w
	now := time.Now()
	parsed := parseRequest(request.Request, request.Protocol == engine.ProtocolHTTP2)
	h.tell(HoldEvent{Held: &Held{
		ID: id, Since: now, Until: now.Add(h.wait), Now: now,
		Scheme: request.Scheme, Host: request.Host, Port: request.Port, Protocol: cmp.Or(request.Protocol, engine.ProtocolHTTP1),
		Method: parsed.Method.String(), Path: parsed.Target.String(), Request: NewBytes(request.Request),
	}})
	b.mu.Unlock()

	timer := time.NewTimer(h.wait)
	defer timer.Stop()
	var changed []byte
	decided, expired := false, false
	select {
	case changed = <-w.decided:
		decided = true
	case <-timer.C:
		expired = true
	case <-h.over:
	case <-ctx.Done():
	}
	b.mu.Lock()
	if b.waiting[id] == w {
		delete(b.waiting, id)
	} else if !decided { // a release came at the same time
		changed, expired = <-w.decided, false
	}
	b.mu.Unlock()
	return proxy.Released{Request: changed, Done: func(exchange int64, problem string) {
		left := Left{ID: id, Expired: expired, NotSent: problem}
		if exchange > 0 {
			left.Exchange = exchangeID(exchange)
		}
		w.left <- left
		b.mu.Lock()
		defer b.mu.Unlock()
		h.tell(HoldEvent{Left: &left})
	}}
}
