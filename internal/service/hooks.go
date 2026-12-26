package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/JoshuaMart/voight/internal/hookd"
	"github.com/JoshuaMart/voight/internal/store"
)

// A connector gives the client of the Hookd server in force. Its settings may change
// while the daemon runs.
type connector struct {
	config func() (hookd.Config, error) // nil without any

	mu      sync.Mutex
	current hookd.Config
	client  *hookd.Client
}

const oobOff = `OOB is off, since no Hookd server is set. The owner of Voight sets one with "voight hookd set ADDRESS"`

// get returns the client, or an error that says why there is none.
func (c *connector) get() (*hookd.Client, error) {
	config, err := c.read()
	if err != nil {
		return nil, &Error{Kind: KindOOB, Message: "OOB is off: " + err.Error()}
	}
	if config == (hookd.Config{}) {
		return nil, &Error{Kind: KindOOB, Message: oobOff}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.client != nil && c.current == config {
		return c.client, nil
	}
	client, err := hookd.New(config)
	if err != nil {
		return nil, &Error{Kind: KindOOB, Message: "OOB is off: " + err.Error()}
	}
	if c.client != nil {
		c.client.Close()
	}
	c.current, c.client = config, client
	return client, nil
}

func (c *connector) read() (hookd.Config, error) {
	if c.config == nil {
		return hookd.Config{}, nil
	}
	return c.config()
}

// key is the one of the API, which no answer has, or empty.
func (c *connector) key() string {
	config, _ := c.read()
	return config.Key
}

// A place is where a name such as {{oob.http}} is, in a sequence about to leave.
type place struct {
	connection, step int
	form, ttl        string
}

// register makes a hook for each place. They are written in the project with the
// sequence, before anything leaves: one that no record has is never sent.
func (p *project) register(ctx context.Context, actor string, places []place) ([]store.PlannedHook, error) {
	client, err := p.hookd.get()
	if err != nil {
		return nil, err
	}
	collector, secret, err := p.store.Collector(client.Server(), hookd.NewSecret())
	if err != nil {
		return nil, &Error{Kind: KindInternal, Message: "nothing was sent, the record cannot be written: " + err.Error()}
	}
	// It tells the hooks of a project apart on a server that others use, and names
	// nothing.
	sum := sha256.Sum256([]byte(secret))
	tag := hex.EncodeToString(sum[:4])
	hooks := make([]store.PlannedHook, len(places))
	byTTL := map[string][]int{}
	for i, at := range places {
		byTTL[at.ttl] = append(byTTL[at.ttl], i)
	}
	for ttl, all := range byTTL {
		for len(all) > 0 {
			group := all[:min(len(all), hookd.MaxRegister)]
			all = all[len(group):]
			made, err := client.Register(ctx, secret, len(group), ttl, tag)
			if err != nil {
				return nil, oobError(ctx, "no hook could be made: ", err)
			}
			for i, h := range made {
				at := places[group[i]]
				if at.form == "smtp" && h.SMTP == "" {
					return nil, &Error{Kind: KindOOB, Message: "this Hookd server takes no mail, so {{oob.smtp}} has no address"}
				}
				hooks[group[i]] = store.PlannedHook{Connection: at.connection, Step: at.step, Hook: store.Hook{
					Collector: collector, Name: h.ID, Domain: strings.TrimPrefix(h.DNS, h.ID+"."), Form: at.form, TTL: ttl,
					Actor: actor, At: time.Now(), Expires: h.Expires,
				}}
			}
		}
	}
	return hooks, nil
}

// oobError gives a kind to an error of Hookd.
func oobError(ctx context.Context, what string, err error) error {
	var known *hookd.Error
	if errors.As(err, &known) {
		return &Error{Kind: KindOOB, Message: what + known.Message}
	}
	if cause := context.Cause(ctx); cause != nil {
		return stopped(cause)
	}
	return wrap(err, "")
}

// What a project keeps of a hook, past which it counts: anybody can call one.
const (
	maxInteractions = 1000
	maxHookBytes    = 10 << 20
	// maxCollected is what waits in memory before it is written.
	maxCollected = 8 << 20
)

// How often the hooks still alive are read. The server forgets what it holds for them
// after an hour.
const (
	readSoon   = 5 * time.Second
	readLater  = 30 * time.Second
	soonFor    = 10 * time.Minute // after the last one was made
	maxBackoff = time.Minute
	// readNoted is how old the time of the last reading of a hook may be on the disk.
	readNoted = 10 * time.Second
)

// A gatherer reads what the hooks of a project received, in the background.
type gatherer struct {
	reading chan struct{} // has a value while someone reads
	wake    chan struct{}

	mu      sync.Mutex
	at      time.Time // the last reading that went well
	failing string    // why the last one did not, or empty
	since   time.Time // when it began to fail
}

func newGatherer() gatherer {
	return gatherer{reading: make(chan struct{}, 1), wake: make(chan struct{}, 1)}
}

// hurry makes the next reading come soon.
func (g *gatherer) hurry() {
	select {
	case g.wake <- struct{}{}:
	default:
	}
}

func (g *gatherer) result(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	if err == nil {
		g.at, g.failing = now, ""
		return
	}
	if g.failing == "" {
		g.since = now
	}
	g.failing = err.Error()
}

// late records a server that took longer than the reader could wait. A reader who left
// says nothing of it.
func (g *gatherer) late(ctx context.Context) {
	if errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
		g.result(errors.New("Hookd does not answer in time"))
	}
}

// gather reads the hooks until the project closes, those of an earlier run included.
func (p *project) gather() {
	defer p.running.Done()
	backoff := readSoon
	for {
		alive, newest, err := p.readHooks(p.ctx)
		var next <-chan time.Time // never, when there is nothing to read
		switch {
		case p.ctx.Err() != nil:
			return
		case err != nil:
			next = time.After(backoff)
			backoff = min(2*backoff, maxBackoff)
		case alive > 0 && time.Since(newest) < soonFor:
			next, backoff = time.After(readSoon), readSoon
		case alive > 0:
			next, backoff = time.After(readLater), readSoon
		}
		select {
		case <-p.ctx.Done():
			return
		case <-next:
		case <-p.gatherer.wake:
		}
	}
}

// readHooks stores what the hooks still alive received, then tells the server to erase
// it. It returns how many hooks are left to read, and when the last one was made: both
// say when to look again.
func (p *project) readHooks(ctx context.Context) (alive int, newest time.Time, err error) {
	g := &p.gatherer
	select {
	case g.reading <- struct{}{}:
		defer func() { <-g.reading }()
	case <-ctx.Done():
		g.late(ctx)
		return 0, newest, context.Cause(ctx)
	}
	secrets, err := p.store.Collectors(ctx)
	if err != nil || len(secrets) == 0 {
		return 0, newest, err
	}
	client, err := p.hookd.get()
	if err != nil {
		g.result(err)
		return len(secrets), newest, err
	}
	secret := secrets[client.Server()]
	if secret == "" {
		// They are all on another server, which the owner may set again. To look costs
		// nothing: no server is asked.
		return len(secrets), time.Now(), nil
	}
	defer func() {
		if ctx.Err() == nil {
			g.result(err)
		} else if err != nil {
			g.late(ctx)
		}
	}()
	hooks, err := p.store.Hooks(ctx, store.HookFilter{Server: client.Server()}, -1)
	if err != nil || len(hooks) == 0 {
		return 0, newest, err
	}
	newest = hooks[0].At
	for len(hooks) > 0 {
		group := hooks[:min(len(hooks), hookd.MaxRead)]
		hooks = hooks[len(group):]
		if err := p.readGroup(ctx, client, secret, group); err != nil {
			return len(group) + len(hooks), newest, err
		}
		alive += len(group)
	}
	return alive, newest, nil
}

func (p *project) readGroup(ctx context.Context, client *hookd.Client, secret string, hooks []store.Hook) error {
	byName, byID, after := map[string]*store.Hook{}, map[int64]*store.Hook{}, map[string]int64{}
	for i := range hooks {
		h := &hooks[i]
		byName[h.Name], byID[h.ID], after[h.Name] = h, h, h.Last
	}
	room := func(name string) hookd.Room {
		h := byName[name]
		return hookd.Room{Interactions: maxInteractions - h.Interactions, Bytes: maxHookBytes - h.Bytes}
	}
	// What is new goes to the disk in a few changes, and so does the time of the reading
	// for the hooks that have nothing.
	var read []store.Collection
	var nothing []int64
	size := 0
	collect := func() error {
		if err := p.store.Collect(read, nothing, time.Now()); err != nil {
			return &hookd.Error{Message: "the callbacks cannot be recorded, and stay on Hookd meanwhile: " + err.Error()}
		}
		for _, c := range read {
			byID[c.Hook].Last = max(byID[c.Hook].Last, c.Last, c.Dropped)
		}
		read, nothing, size = nil, nil, 0
		return nil
	}
	err := client.Read(ctx, secret, after, room, func(name string, r hookd.Reading) error {
		h, now := byName[name], time.Now()
		same := len(r.Interactions) == 0 && r.Last <= h.Last && r.Dropped <= h.Last && r.Unknown == h.Unknown
		switch {
		case !same || now.After(h.Expires):
			c := store.Collection{Hook: h.ID, Last: r.Last, Skipped: r.Skipped, Dropped: r.Dropped, Unknown: r.Unknown}
			for _, i := range r.Interactions {
				c.Interactions = append(c.Interactions, store.Interaction{Number: i.Seq, Type: i.Type, At: i.At, Source: i.Source, Data: i.Data})
				size += len(i.Data)
			}
			read = append(read, c)
		case !r.Unknown && now.Sub(h.ReadAt) > readNoted:
			nothing = append(nothing, h.ID)
		}
		if size > maxCollected {
			return collect()
		}
		return nil
	})
	// Those that came before an error are good.
	if failed := collect(); failed != nil {
		return failed
	}
	if err != nil {
		return err
	}
	// What a crash kept from being erased is there too: it was stored before.
	through, done := map[string]int64{}, map[int64]int64{}
	for name, h := range byName {
		if h.Last > h.Acknowledged {
			through[name] = h.Last
		}
	}
	if len(through) == 0 {
		return nil
	}
	erased, err := client.Ack(ctx, secret, through)
	for _, name := range erased {
		if h := byName[name]; h != nil {
			done[h.ID] = through[name]
		}
	}
	if len(done) > 0 {
		err = errors.Join(err, p.store.Acknowledged(done))
	}
	if err != nil && ctx.Err() == nil {
		// Nothing is lost: it will be read again, and left out.
		return &hookd.Error{Message: fmt.Sprintf("what was read is recorded, and could not be erased from Hookd: %s", err)}
	}
	return err
}
