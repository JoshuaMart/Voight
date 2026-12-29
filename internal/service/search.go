package service

import (
	"bytes"
	"context"
	"errors"
	"math"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JoshuaMart/voight/internal/scope"
	"github.com/JoshuaMart/voight/internal/store"
)

// A SearchRequest selects exchanges. Its fields add up, and those absent select
// all.
type SearchRequest struct {
	Host   string   `json:"host,omitzero"` // exact, or *.lab.test for its subdomains
	Path   string   `json:"path,omitzero"` // a part of it
	Method string   `json:"method,omitzero"`
	Status []string `json:"status,omitempty"` // 403, 4xx, or 400-499
	Type   string   `json:"type,omitzero"`    // a part of the content type
	Min    *int64   `json:"min_size,omitzero"`
	Max    *int64   `json:"max_size,omitzero"`
	Actor  string   `json:"actor,omitzero"`
	Tag    string   `json:"tag,omitzero"`
	// As is the identity whose secrets the request had, whoever sent it, "anonymous", or
	// "undeclared" for one that no identity declares.
	As string `json:"as,omitzero"`
	// Protocol is "h2" or "http/1.1", the one spoken with the target.
	Protocol string `json:"protocol,omitzero"`
	// NotSent keeps the sends that did not leave when true, the others when false.
	NotSent *bool `json:"not_sent,omitzero"`
	// Callback keeps those whose hooks received something when true, the others when
	// false.
	Callback *bool  `json:"callback,omitzero"`
	Sequence string `json:"sequence,omitzero"`
	// Route is an exchange, and keeps those of its route in the sitemap.
	Route string `json:"route,omitzero"`
	// Text is looked for in the heads and the decoded bodies, ignoring the case of
	// ASCII letters unless Exact is set. In keeps it to the "request" or the
	// "response", interim ones and leftover included. So are the messages of a
	// WebSocket each way, what the hooks received on the side of the response, and what the browser had when a rule changed it.
	Text  string `json:"text,omitzero"`
	Exact bool   `json:"exact,omitzero"`
	In    string `json:"in,omitzero"`
	// Before keeps the exchanges older than this one, to read on.
	Before string `json:"before,omitzero"`
	Limit  int    `json:"limit,omitzero"` // 30 by default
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

const (
	defaultLimit = 30
	maxLimit     = 1000
	// searchPage is how many exchanges are read at once to look for a text.
	searchPage = 200
	// searchPart is how many exchanges of a list are looked at together: a list can have
	// most of the history.
	searchPart = 500
	// maxCounted is how many exchanges are looked at one by one to count them.
	maxCounted = 5000
)

// A SearchResult is the exchanges found, the last ones first.
type SearchResult struct {
	Exchanges []Exchange `json:"exchanges"`
	// Total is how many match in all, those before and after these ones included. It is
	// absent when only reading more would tell it, as for a text.
	Total int `json:"total,omitzero"`
	// Before is what to give to read on, when there are more.
	Before string `json:"before,omitzero" mask:"-"`
	// Unwritten are the sequences that are over and whose exchanges are not here,
	// since they cannot be written yet.
	Unwritten []string `json:"unwritten,omitempty" mask:"-"`
	// Recording says what is missing from the browser's traffic, over the time
	// that these exchanges cover.
	Recording Recording `json:"recording,omitzero"`
}

func (r *SearchRequest) filter() (store.Filter, error) {
	f := store.Filter{Path: r.Path, Method: r.Method, Type: r.Type, Actor: r.Actor, Tag: r.Tag, Protocol: r.Protocol, Unsent: r.NotSent, Callback: r.Callback}
	if r.Host != "" {
		hosts, err := scope.New([]string{r.Host}, nil)
		if err != nil {
			return f, invalid("%s", err)
		}
		f.Host = hosts.Allowed[0]
	}
	for _, status := range r.Status {
		bounds, err := parseStatus(status)
		if err != nil {
			return f, err
		}
		f.Status = append(f.Status, bounds)
	}
	if r.Min != nil || r.Max != nil {
		f.Size = &store.Range{Min: 0, Max: math.MaxInt64}
		if r.Min != nil {
			f.Size.Min = *r.Min
		}
		if r.Max != nil {
			f.Size.Max = *r.Max
		}
	}
	if r.Sequence != "" {
		kind, id, err := parseID(r.Sequence)
		if err != nil || kind != 's' {
			return f, invalid("%q is not a sequence such as s7", r.Sequence)
		}
		f.Sequence = id
	}
	if r.Before != "" {
		id, err := parseExchangeID(r.Before)
		if err != nil {
			return f, err
		}
		f.Before = id
	}
	if r.Route != "" {
		if _, err := parseExchangeID(r.Route); err != nil {
			return f, err
		}
	}
	switch {
	case !knownProtocol(r.Protocol):
		return f, errProtocol
	case r.In != "" && r.In != sideRequest && r.In != sideResponse:
		return f, invalid(`"in" is "request" or "response"`)
	case r.In != "" && r.Text == "":
		return f, invalid(`"in" says where to look for a text: give one`)
	case r.Limit < 0 || r.Limit > maxLimit:
		return f, invalid("the limit is between 1 and %d", maxLimit)
	}
	return f, nil
}

func parseStatus(s string) (store.Range, error) {
	low, high, isRange := strings.Cut(s, "-")
	if !isRange {
		high = low
	}
	if len(s) == 3 && strings.HasSuffix(strings.ToLower(s), "xx") {
		low, high = s[:1]+"00", s[:1]+"99"
	}
	a, errA := strconv.ParseInt(low, 10, 32)
	b, errB := strconv.ParseInt(high, 10, 32)
	if errA != nil || errB != nil || a > b {
		return store.Range{}, invalid("%q is not a status: give 403, 4xx or 400-499", s)
	}
	return store.Range{Min: a, Max: b}, nil
}

// Search returns the exchanges that match, the last ones first.
func (s *Service) Search(ctx context.Context, actor string, r SearchRequest) (answer *SearchResult, err error) {
	filter, err := r.filter()
	if err != nil {
		return nil, err
	}
	ctx, p, done, err := enter(ctx, s, actor, &answer, &err)
	if err != nil {
		return nil, err
	}
	defer done()
	limit := r.Limit
	if limit == 0 {
		limit = defaultLimit
	}
	unwritten := p.store.Unwritten()
	found, err := p.search(ctx, filter, r, limit+1)
	if err != nil {
		return nil, p.failure(ctx, err)
	}
	result := &SearchResult{Exchanges: []Exchange{}}
	for _, id := range unwritten {
		result.Unwritten = append(result.Unwritten, sequenceID(id))
	}
	for i, e := range found {
		if i == limit {
			result.Before = result.Exchanges[limit-1].ID
			break
		}
		result.Exchanges = append(result.Exchanges, newExchange(e))
	}
	if result.Total = len(result.Exchanges); result.Before != "" || filter.Before != 0 {
		if result.Total, err = p.total(ctx, filter, r); err != nil {
			return nil, p.failure(ctx, err)
		}
	}
	var from time.Time
	if result.Before != "" {
		from = found[limit-1].At
	}
	to := time.Now()
	if filter.Before != 0 {
		if e, err := p.store.Exchange(ctx, filter.Before); err == nil {
			to = e.At
		}
	}
	if result.Recording, err = p.recording(ctx, from, to); err != nil {
		return nil, p.failure(ctx, err)
	}
	return result, nil
}

// search reads the bytes of the exchanges that match the rest of the filter,
// until it has enough. There is no index of the text: it would weigh more than
// the traffic, and several cores read a large project in a few seconds.
//
// For an agent, what matches is what it would see: a search for a guessed secret
// finds nothing, whether the guess is right or not.
func (p *reader) search(ctx context.Context, filter store.Filter, r SearchRequest, limit int) ([]store.Exchange, error) {
	t := &textSearch{reader: p, text: []byte(r.Text), in: r.In, exact: r.Exact, bodies: map[bodyKey]bool{}}
	t.labels = bytes.Contains(t.text, []byte("[secret:"))
	if !t.exact {
		t.text = lower(t.text)
	}
	only, err := p.only(ctx, r)
	if err != nil {
		return nil, err
	}
	if only == nil {
		return t.search(ctx, filter, limit)
	}
	if filter.Before != 0 {
		end, _ := slices.BinarySearch(only, filter.Before)
		only = only[:end]
	}
	// The last ones first, and most of the time they are enough.
	var found []store.Exchange
	for end := len(only); end > 0 && len(found) < limit; end -= searchPart {
		part := filter
		part.Only = only[max(end-searchPart, 0):end]
		more, err := t.search(ctx, part, limit-len(found))
		if err != nil {
			return nil, err
		}
		found = append(found, more...)
	}
	return found, nil
}

// total counts the exchanges that match, wherever the reader is in them, or returns 0 when
// they are too many to look at, or have to be read for a text.
func (p *reader) total(ctx context.Context, filter store.Filter, r SearchRequest) (int, error) {
	if r.Text != "" {
		return 0, nil
	}
	only, err := p.only(ctx, r)
	if err != nil {
		return 0, err
	}
	filter.Before, filter.Only = 0, only
	count, err := p.store.Count(ctx, filter)
	if err != nil || !p.hides(filter) || count > maxCounted {
		if p.hides(filter) {
			count = 0
		}
		return count, err
	}
	// What is hidden from the reader may match.
	t := &textSearch{reader: p}
	found, err := t.search(ctx, filter, maxCounted)
	return len(found), err
}

// hides reports whether the filter may match something that the reader does not see.
func (p *reader) hides(f store.Filter) bool {
	return p.secrets != nil && f.Path+f.Type+f.Method+f.Tag != ""
}

// only returns the exchanges of the route and of the identity asked for, in order, or nil
// when the search asks for neither.
func (p *reader) only(ctx context.Context, r SearchRequest) (only []int64, err error) {
	if r.Route != "" {
		id, err := parseExchangeID(r.Route)
		if err != nil {
			return nil, err
		}
		if only, err = p.exchanges(ctx, id); err != nil {
			return nil, err
		}
	}
	if r.As == "" {
		return only, nil
	}
	identities, err := p.store.Identities(ctx)
	if err != nil {
		return nil, err
	}
	if err := knownAccount(r.As, identities); err != nil {
		return nil, err
	}
	of, err := p.madeAs(ctx, r.As)
	if err != nil || only == nil {
		return of, err
	}
	return slices.DeleteFunc(only, func(id int64) bool {
		_, found := slices.BinarySearch(of, id)
		return !found
	}), nil
}

// search looks for the text, if any, in the exchanges that the filter keeps.
func (t *textSearch) search(ctx context.Context, filter store.Filter, limit int) ([]store.Exchange, error) {
	p := t.reader
	if len(t.text) == 0 && !p.hides(filter) {
		return p.store.Search(ctx, filter, limit)
	}
	var found []store.Exchange
	for {
		page, err := p.store.Search(ctx, filter, searchPage)
		if err != nil {
			return nil, err
		}
		matches := []bool(nil) // all of them, without a text
		if len(t.text) > 0 {
			if matches, err = t.matches(ctx, page); err != nil {
				return nil, err
			}
		}
		for i, e := range page {
			if (matches == nil || matches[i]) && p.shows(&e, filter) {
				if found = append(found, e); len(found) == limit {
					return found, nil
				}
			}
		}
		if len(page) < searchPage {
			return found, nil
		}
		filter.Before = page[len(page)-1].ID
	}
}

// shows reports whether the filter matches what the reader sees of an exchange,
// and not what is masked.
func (p *reader) shows(e *store.Exchange, f store.Filter) bool {
	if p.secrets == nil {
		return true
	}
	has := func(value, part string) bool {
		return part == "" || strings.Contains(strings.ToLower(p.secrets.String(value)), strings.ToLower(part))
	}
	return has(e.Path, f.Path) && has(e.Type, f.Type) && has(e.Method, f.Method) && (f.Tag == "" || p.secrets.String(f.Tag) == f.Tag)
}

type textSearch struct {
	*reader
	text  []byte
	in    string
	exact bool
	// labels is true when the text looked for has a label: only masked contents
	// have it.
	labels bool

	mu     sync.Mutex
	bodies map[bodyKey]bool // the same page comes back a hundred times
}

// A bodyKey is a body with the headers that say how to read it.
type bodyKey struct {
	blob              int64
	framing, encoding string
	complete          bool
}

func (t *textSearch) matches(ctx context.Context, page []store.Exchange) ([]bool, error) {
	matches, failures := make([]bool, len(page)), make([]error, len(page))
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), 8) {
		wg.Go(func() {
			for i := range next {
				matches[i], failures[i] = t.match(ctx, &page[i])
			}
		})
	}
	for i := range page {
		next <- i
	}
	close(next)
	wg.Wait()
	return matches, errors.Join(failures...)
}

func (t *textSearch) match(ctx context.Context, e *store.Exchange) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if t.in != sideResponse {
		stored, err := t.store.Request(ctx, e.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return false, err
		}
		if err == nil {
			req := newRequest(parseRequest(stored.Bytes, stored.Listing), stored)
			content, _, problem := req.content()
			if t.contains(req.head(), !req.Complete && len(req.Body.Bytes) == 0) || t.contains(content, problem != "" || !req.Complete) {
				return true, nil
			}
		}
	}
	if len(e.Rules) > 0 {
		sent, received, err := t.store.BrowserSide(ctx, e.ID)
		if err != nil {
			return false, err
		}
		if sent != nil && t.in != sideResponse && t.has(t.form(sent, false)) || received != nil && t.in != sideRequest && t.has(t.form(received, true)) {
			return true, nil
		}
	}
	if e.Status == http.StatusSwitchingProtocols {
		found := false
		err := t.store.Messages(ctx, e.ID, 1, func(m store.Message) bool {
			found = (t.in == "" || m.Outgoing == (t.in == sideRequest)) && t.contains(m.Data, m.Size > int64(len(m.Data)))
			return !found && ctx.Err() == nil
		})
		if found || err != nil {
			return found, err
		}
	}
	if t.in == sideRequest {
		return false, nil
	}
	if len(e.Callbacks) > 0 {
		all, err := t.store.Interactions(ctx, store.InteractionFilter{Exchange: e.ID}, -1)
		if err != nil {
			return false, err
		}
		for i := range all {
			content, _ := received(&all[i])
			if t.has([]byte(all[i].Source)) || (t.labels || t.has(content.bytes())) && t.has(t.callback(content)) {
				return true, nil
			}
		}
	}
	responses, err := t.store.Responses(ctx, e.ID)
	if err != nil {
		return false, err
	}
	for i := range responses {
		r := &responses[i]
		if t.contains(r.Head, !r.Complete && r.Blob == 0) || t.body(r) {
			return true, nil
		}
	}
	leftover, err := t.store.Leftover(ctx, e.ID)
	if err != nil || leftover == nil {
		return false, err
	}
	data, _ := t.leftover(leftover)
	return t.has(data), nil
}

func (t *textSearch) body(r *store.Response) bool {
	if r.Blob == 0 {
		return false
	}
	head := parseResponse(r.Head, r.Listing, r.Method)
	key := bodyKey{blob: r.Blob, framing: string(head.Framing), complete: r.Complete}
	for _, h := range head.Lookup("Content-Encoding") {
		key.encoding += h.Value.String() + ","
	}
	t.mu.Lock()
	known, seen := t.bodies[key]
	t.mu.Unlock()
	if seen {
		return known
	}
	content, _, problem := newResponse(r).content()
	found := t.contains(content, problem != "" || !r.Complete)
	t.mu.Lock()
	t.bodies[key] = found
	t.mu.Unlock()
	return found
}

// contains looks in a content. cut tells that its end is missing: it may be the
// start of a secret.
func (t *textSearch) contains(data []byte, cut bool) bool {
	found := t.has(data)
	if t.secrets == nil || !found && !t.labels {
		return found
	}
	return t.has(t.masked(data, cut).Bytes)
}

func (t *textSearch) has(data []byte) bool {
	if !t.exact {
		data = lower(data)
	}
	return bytes.Contains(data, t.text)
}
