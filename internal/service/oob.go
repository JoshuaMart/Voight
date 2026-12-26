package service

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/store"
)

// An OOBRequest reads what the hooks received, waits for it, or makes hooks. Without a
// field, it lists the last ones.
type OOBRequest struct {
	// ID keeps to an exchange (e412), a sequence (s7) or a hook (h3), or reads one
	// interaction (i5).
	ID string `json:"id,omitzero"`
	// Wait waits for the first interaction of ID, and TimeoutMS bounds it, 30 seconds by
	// default. After leaves out this interaction and those before.
	Wait      bool   `json:"wait,omitzero"`
	TimeoutMS int64  `json:"timeout_ms,omitzero"`
	After     string `json:"after,omitzero"`
	// Create makes that many hooks out of any request, for a payload that Voight does
	// not send. TTL is their life, such as 7d, that of the server by default.
	Create int    `json:"create,omitzero"`
	TTL    string `json:"ttl,omitzero"`
	// Before keeps to the interactions, or the hooks, older than this one, to read on.
	Before string `json:"before,omitzero"`
	// From and Length select bytes of one interaction.
	From   int `json:"from,omitzero"`
	Length int `json:"length,omitzero"`
}

// An OOB is what is known of some hooks.
type OOB struct {
	// Asked is the identifier asked for.
	Asked string `json:"asked,omitzero" mask:"-"`
	Hooks []Hook `json:"hooks"`
	// HooksLeft and InteractionsLeft are how many are older than the last one given.
	HooksLeft        int           `json:"hooks_left,omitzero"`
	Interactions     []Interaction `json:"interactions"`
	InteractionsLeft int           `json:"interactions_left,omitzero"`
	// WaitedMS is how long a wait lasted.
	WaitedMS float64 `json:"waited_ms,omitzero"`
	Waited   bool    `json:"waited,omitzero"`
	// Off is why no hook can be made nor read, and Failing why the last reading of
	// Hookd failed, since Since: what the hooks received meanwhile is not known.
	Off     string    `json:"off,omitzero"`
	Failing string    `json:"failing,omitzero"`
	Since   time.Time `json:"since,omitzero"`
	// Elsewhere is how many of the hooks still alive are on another Hookd server than
	// the one set now: nobody reads them.
	Elsewhere int `json:"elsewhere,omitzero"`
}

// A Hook is an address that records who calls it.
type Hook struct {
	ID string `json:"id" mask:"-"`
	// Address is what was written, and Host the name alone. The other forms come with a
	// hook made alone.
	Address string `json:"address" mask:"-"`
	Host    string `json:"host" mask:"-"`
	// Exchange is the one whose request has the address, and Place where: "query url",
	// "json user.avatar". Until the exchange is recorded, there is Sequence only.
	Exchange string    `json:"exchange,omitzero" mask:"-"`
	Sequence string    `json:"sequence,omitzero" mask:"-"`
	Place    string    `json:"place,omitzero"`
	Actor    string    `json:"actor" mask:"-"`
	At       time.Time `json:"at"`
	Expires  time.Time `json:"expires"`
	// State is "alive", "expired", "unknown" when the server no longer has it before its
	// end, "elsewhere" when it is on another server than the one set, or "copied" for the
	// hook of the project that this one is a copy of. Only the first two are still asked for.
	State string `json:"state" mask:"-"`
	// Interactions is how many are recorded. Lost are those that Hookd erased before they
	// were read, and NotKept those that had no room here.
	Interactions int `json:"interactions"`
	Lost         int `json:"lost,omitzero"`
	NotKept      int `json:"not_kept,omitzero"`
	// ReadAt is when the server last answered about it.
	ReadAt time.Time `json:"read_at,omitzero"`
	// Unread is true when the hook ended a while after that: what came between is not
	// known.
	Unread bool `json:"unread,omitzero"`
}

// An Interaction is what a hook received.
type Interaction struct {
	ID       string    `json:"id" mask:"-"`
	Hook     string    `json:"hook" mask:"-"`
	Exchange string    `json:"exchange,omitzero" mask:"-"`
	Place    string    `json:"place,omitzero"`
	Type     string    `json:"type"` // dns, http or smtp
	At       time.Time `json:"at"`
	Source   string    `json:"source" mask:"-"` // the address it came from
	// Content is written by whoever called: a question to the resolver, a request, or a
	// mail.
	Content *Excerpt `json:"content,omitzero"`
}

const (
	defaultWait = 30 * time.Second
	maxWait     = 10 * time.Minute
	// settle is how long a wait goes on after a question to the resolver: the request
	// itself often follows it.
	settle = 5 * time.Second
	// waitEvery is how often a wait asks the server.
	waitEvery = time.Second

	maxHooks     = 100 // made at once
	hooksShown   = 20
	oobShown     = 20
	oobDetailed  = 6
	interactions = 'i'
)

func hookID(id int64) string { return "h" + strconv.FormatInt(id, 10) }

func interactionID(id int64) string { return string(interactions) + strconv.FormatInt(id, 10) }

// parseOOB reads the identifier of a hook or of an interaction.
func parseOOB(id string, kinds string) (kind byte, number int64, err error) {
	if len(id) > 1 && strings.IndexByte(kinds, id[0]) >= 0 {
		if number, err = strconv.ParseInt(id[1:], 10, 64); err == nil && number > 0 {
			return id[0], number, nil
		}
	}
	return 0, 0, invalid("%q is not an identifier such as h3 for a hook or i5 for an interaction", id)
}

var ttlForm = regexp.MustCompile(`^[0-9]{1,4}[mhd]$`)

func (r *OOBRequest) check() error {
	switch {
	case r.Create < 0 || r.Create > maxHooks:
		return invalid("up to %d hooks are made at once", maxHooks)
	case r.Create > 0 && (r.ID != "" || r.Wait || r.Before != "" || r.After != ""):
		return invalid(`"create" makes hooks, and goes with "ttl" only`)
	case r.TTL != "" && r.Create == 0:
		return invalid(`"ttl" goes with "create". In a request, write {{oob.7d}} or {{oob.http.7d}}`)
	case r.TTL != "" && !ttlForm.MatchString(r.TTL):
		return invalid("%q is not a life such as 7d or 48h", r.TTL)
	case r.Wait && r.ID == "":
		return invalid("say what to wait for: the exchange, the sequence or the hook, in id")
	case !r.Wait && r.TimeoutMS != 0:
		return invalid("a timeout goes with a wait")
	case r.TimeoutMS < 0 || millis(r.TimeoutMS) > maxWait:
		return invalid("a wait lasts at most %d ms", maxWait.Milliseconds())
	case r.From < 0 || r.Length < 0 || r.Length > maxLength:
		return invalid("the range starts at 0 or after, and has at most %d bytes", maxLength)
	case (r.From > 0 || r.Length > 0) && !strings.HasPrefix(r.ID, "i"):
		return invalid("a range is one of an interaction, such as i5")
	}
	return nil
}

// OOB lists the hooks and what they received, waits for it, or makes hooks.
func (s *Service) OOB(ctx context.Context, actor string, r OOBRequest) (answer *OOB, err error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	ctx, v, release, err := s.useFor(ctx, actor)
	if err != nil {
		return nil, err
	}
	defer release()
	defer show(v, &answer, &err)
	answer = &OOB{Asked: r.ID, Hooks: []Hook{}, Interactions: []Interaction{}}
	if r.Create > 0 {
		return answer, v.makeHooks(ctx, actor, r, answer)
	}
	var hooks store.HookFilter
	var found store.InteractionFilter
	if r.ID != "" {
		kind, id, err := parseOOB(r.ID, "eshi")
		if err != nil {
			return nil, invalid("%q is not an exchange (e412), a sequence (s7), a hook (h3) or an interaction (i5)", r.ID)
		}
		switch kind {
		case 'e':
			_, err = v.store.Exchange(ctx, id)
			hooks.Exchange, found.Exchange = id, id
		case 's':
			_, err = v.store.Sequence(ctx, id)
			hooks.Sequence, found.Sequence = id, id
		case 'h':
			hooks.ID, found.Hook = id, id
		case interactions:
			if r.Wait || r.Before != "" || r.After != "" {
				return nil, invalid("an interaction is read alone")
			}
			return answer, v.oneInteraction(ctx, id, r, answer)
		}
		if err != nil {
			return nil, wrap(err, r.ID)
		}
		count, err := v.store.CountHooks(ctx, hooks)
		if err != nil {
			return nil, wrap(err, "")
		}
		switch {
		case count == 0 && kind == 'h':
			return nil, &Error{Kind: KindNotFound, Message: r.ID + " does not exist in this project"}
		case count == 0:
			return nil, invalid("%s has no hook: write {{oob.http}} where its address has to go", r.ID)
		}
	}
	if r.After != "" {
		if _, found.After, err = parseOOB(r.After, "i"); err != nil {
			return nil, err
		}
	}
	if r.Before != "" {
		kind, id, err := parseOOB(r.Before, "hi")
		if err != nil {
			return nil, err
		}
		if kind == 'h' {
			hooks.Before = id
		} else {
			found.Before = id
		}
	}
	if r.Wait {
		if err := v.wait(ctx, r, hooks, found, answer); err != nil {
			return nil, err
		}
		if err := v.learn(ctx); err != nil { // what came may have secrets
			return nil, err
		}
	} else {
		// What came since the last reading in the background.
		reading, cancel := context.WithTimeout(ctx, 3*time.Second)
		v.readHooks(reading)
		cancel()
		if ctx.Err() != nil {
			return nil, stopped(context.Cause(ctx))
		}
	}
	return answer, v.describeOOB(ctx, hooks, found, answer)
}

// learn brings the secrets up to date with what was recorded during the call.
func (v *reader) learn(ctx context.Context) error {
	if v.secrets == nil {
		return nil
	}
	_, err := v.readFor(ctx, "")
	return err
}

// makeHooks makes hooks out of any request.
func (v *reader) makeHooks(ctx context.Context, actor string, r OOBRequest, answer *OOB) error {
	planned, err := v.register(ctx, actor, slices.Repeat([]place{{ttl: r.TTL}}, r.Create))
	if err != nil {
		return err
	}
	hooks := make([]store.Hook, len(planned))
	for i := range planned {
		hooks[i] = planned[i].Hook
	}
	ids, err := v.store.AddHooks(hooks)
	if err != nil {
		return wrap(err, "")
	}
	v.gatherer.hurry()
	for i := range hooks {
		hooks[i].ID = ids[i]
		answer.Hooks = append(answer.Hooks, v.newHook(&hooks[i], ""))
	}
	return nil
}

// wait reads the hooks until one of them received something, or the deadline.
func (v *reader) wait(ctx context.Context, r OOBRequest, hooks store.HookFilter, found store.InteractionFilter, answer *OOB) error {
	start, timeout := time.Now(), defaultWait
	if r.TimeoutMS > 0 {
		timeout = millis(r.TimeoutMS)
	}
	deadline := start.Add(timeout)
	var settled time.Time // when a wait that has a DNS interaction ends
	defer func() { answer.Waited, answer.WaitedMS = true, toMillis(time.Since(start)) }()
	for {
		// An answer of the server counts, and not the attempt: a wait may end before.
		reading, cancel := context.WithDeadline(ctx, maxTime(deadline, settled).Add(3*time.Second))
		v.readHooks(reading)
		cancel()
		if ctx.Err() != nil {
			return stopped(context.Cause(ctx))
		}
		all, err := v.store.Interactions(ctx, found, maxInteractions)
		if err != nil {
			return wrap(err, "")
		}
		now := time.Now()
		if slices.ContainsFunc(all, func(i store.Interaction) bool { return i.Type != "dns" }) {
			return nil
		}
		if len(all) > 0 && settled.IsZero() {
			// One that came a while ago has nothing to wait for.
			if settled = all[0].Received.Add(settle); settled.Before(now) {
				return nil
			}
			deadline = settled
		}
		if !now.Before(deadline) {
			return nil
		}
		alive, err := v.store.Hooks(ctx, hooks, -1)
		if err != nil {
			return wrap(err, "")
		}
		client, err := v.hookd.get()
		if err != nil {
			return nil // the answer says why
		}
		if !slices.ContainsFunc(alive, func(h store.Hook) bool { return h.Ended == "" && h.Server == client.Server() }) {
			return nil // nobody would read more
		}
		select {
		case <-ctx.Done():
			return stopped(context.Cause(ctx))
		case <-time.After(min(waitEvery, deadline.Sub(now))):
		}
	}
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// oneInteraction reads a part of an interaction.
func (v *reader) oneInteraction(ctx context.Context, id int64, r OOBRequest, answer *OOB) error {
	all, err := v.store.Interactions(ctx, store.InteractionFilter{ID: id}, 1)
	if err != nil {
		return wrap(err, "")
	}
	if len(all) == 0 {
		return &Error{Kind: KindNotFound, Message: r.ID + " does not exist in this project"}
	}
	length := r.Length
	if length == 0 {
		length = readBudget
	}
	places, err := v.places(ctx, []int64{all[0].Exchange})
	if err != nil {
		return err
	}
	hooks, err := v.store.Hooks(ctx, store.HookFilter{ID: all[0].Hook}, 1)
	if err != nil || len(hooks) == 0 {
		return wrap(err, "")
	}
	one := v.interaction(&all[0], places.of(&hooks[0]))
	one.Content = v.interactionExcerpt(&all[0], r.From, length)
	answer.Interactions = append(answer.Interactions, one)
	return v.oobStatus(ctx, answer)
}

// describeOOB lists the hooks and the interactions selected.
func (v *reader) describeOOB(ctx context.Context, hooks store.HookFilter, found store.InteractionFilter, answer *OOB) error {
	all, err := v.store.Hooks(ctx, hooks, hooksShown)
	if err != nil {
		return wrap(err, "")
	}
	came, err := v.store.Interactions(ctx, found, oobShown)
	if err != nil {
		return wrap(err, "")
	}
	var exchanges []int64
	for _, h := range all {
		exchanges = append(exchanges, h.Exchange)
	}
	byID := map[int64]*store.Hook{}
	for _, i := range came {
		exchanges = append(exchanges, i.Exchange)
		if byID[i.Hook] == nil {
			one, err := v.store.Hooks(ctx, store.HookFilter{ID: i.Hook}, 1)
			if err != nil || len(one) == 0 {
				return wrap(err, "")
			}
			byID[i.Hook] = &one[0]
		}
	}
	places, err := v.places(ctx, exchanges)
	if err != nil {
		return err
	}
	for i := range all {
		answer.Hooks = append(answer.Hooks, v.newHook(&all[i], places.of(&all[i])))
	}
	budget := readBudget / max(1, min(len(came), oobDetailed))
	for i := range came {
		one := v.interaction(&came[i], places.of(byID[came[i].Hook]))
		if i < oobDetailed || came[i].Type == "dns" {
			one.Content = v.interactionExcerpt(&came[i], 0, budget)
		}
		answer.Interactions = append(answer.Interactions, one)
	}
	if n := len(all); n == hooksShown {
		hooks.Before = all[n-1].ID
		if answer.HooksLeft, err = v.store.CountHooks(ctx, hooks); err != nil {
			return wrap(err, "")
		}
	}
	if n := len(came); n == oobShown {
		found.Before = came[n-1].ID
		if answer.InteractionsLeft, err = v.store.CountInteractions(ctx, found); err != nil {
			return wrap(err, "")
		}
	}
	return v.oobStatus(ctx, answer)
}

// oobStatus says what keeps the hooks from being read, if anything does.
func (v *reader) oobStatus(ctx context.Context, answer *OOB) error {
	server := "none"
	if client, err := v.hookd.get(); err != nil {
		answer.Off = err.Error()
	} else {
		server = client.Server()
		g := &v.gatherer
		g.mu.Lock()
		if g.failing != "" && g.failing != oobOff {
			answer.Failing, answer.Since = g.failing, g.since
		}
		g.mu.Unlock()
	}
	secrets, err := v.store.Collectors(ctx)
	if err != nil {
		return wrap(err, "")
	}
	for other := range secrets {
		if other == server || answer.Off != "" {
			continue
		}
		n, err := v.store.CountHooks(ctx, store.HookFilter{Server: other})
		if err != nil {
			return wrap(err, "")
		}
		answer.Elsewhere += n
	}
	return nil
}

func (p *project) newHook(h *store.Hook, where string) Hook {
	v := Hook{
		ID: hookID(h.ID), Address: h.Address(h.Form), Host: h.Host(), Place: where, Actor: h.Actor, At: h.At, Expires: h.Expires,
		State: "alive", Interactions: h.Interactions, Lost: h.Lost, NotKept: h.Skipped, ReadAt: h.ReadAt,
	}
	if h.Exchange != 0 {
		v.Exchange = exchangeID(h.Exchange)
	}
	if h.Sequence != 0 {
		v.Sequence = sequenceID(h.Sequence)
	}
	// The server erases a hook with what it holds: a gap longer than two readings may
	// hide something.
	end := h.Expires
	switch {
	case h.Ended != "":
		v.State = h.Ended
	case h.Unknown:
		v.State, end = "unknown", time.Now()
	case time.Now().After(h.Expires):
		v.State = store.EndedExpired
	case p.elsewhere(h):
		v.State, end = "elsewhere", time.Now()
	}
	last := h.ReadAt
	if last.IsZero() {
		last = h.At
	}
	v.Unread = v.State != "alive" && v.State != store.EndedCopied && (h.Unknown || h.Ended == "") && end.Sub(last) > 2*readLater
	return v
}

// elsewhere tells whether a hook is on another server than the one set.
func (p *project) elsewhere(h *store.Hook) bool {
	client, err := p.hookd.get()
	return err == nil && h.Server != "" && h.Server != client.Server()
}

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

// jsonText is the text of a JSON string.
func jsonText(value []byte) []byte {
	text, _ := jsontext.AppendUnquote(nil, value) // the best it can, for invalid text
	return text
}
