package service

import (
	"bytes"
	"context"
	"errors"
	"math"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JoshuaMart/voight/engine"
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
	// NotSent keeps the sends that did not leave when true, the others when false.
	NotSent  *bool  `json:"not_sent,omitzero"`
	Sequence string `json:"sequence,omitzero"`
	// Text is looked for in the heads and the decoded bodies, ignoring the case of
	// ASCII letters unless Exact is set. In keeps it to the "request" or the
	// "response", interim ones and leftover included. So are the messages of a
	// WebSocket each way, and what the browser had when a rule changed it.
	Text  string `json:"text,omitzero"`
	Exact bool   `json:"exact,omitzero"`
	In    string `json:"in,omitzero"`
	// Before keeps the exchanges older than this one, to read on.
	Before string `json:"before,omitzero"`
	Limit  int    `json:"limit,omitzero"` // 30 by default
}

const (
	defaultLimit = 30
	maxLimit     = 1000
	// searchPage is how many exchanges are read at once to look for a text.
	searchPage = 200
)

// A SearchResult is the exchanges found, the last ones first.
type SearchResult struct {
	Exchanges []Exchange `json:"exchanges"`
	// Before is what to give to read on, when there are more.
	Before string `json:"before,omitzero"`
	// Unwritten are the sequences that are over and whose exchanges are not here,
	// since they cannot be written yet.
	Unwritten []string `json:"unwritten,omitempty"`
	// Recording says what is missing from the browser's traffic, over the time
	// that these exchanges cover.
	Recording Recording `json:"recording,omitzero"`
}

func (r *SearchRequest) filter() (store.Filter, error) {
	f := store.Filter{Path: r.Path, Method: r.Method, Type: r.Type, Actor: r.Actor, Tag: r.Tag, Unsent: r.NotSent}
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
	switch {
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
func (s *Service) Search(ctx context.Context, r SearchRequest) (*SearchResult, error) {
	filter, err := r.filter()
	if err != nil {
		return nil, err
	}
	ctx, p, release, err := s.use(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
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
func (p *project) search(ctx context.Context, filter store.Filter, r SearchRequest, limit int) ([]store.Exchange, error) {
	if r.Text == "" {
		return p.store.Search(ctx, filter, limit)
	}
	t := &textSearch{project: p, text: []byte(r.Text), in: r.In, exact: r.Exact, bodies: map[bodyKey]bool{}}
	if !t.exact {
		t.text = lower(t.text)
	}
	var found []store.Exchange
	for {
		page, err := p.store.Search(ctx, filter, searchPage)
		if err != nil {
			return nil, err
		}
		matches, err := t.matches(ctx, page)
		if err != nil {
			return nil, err
		}
		for i, e := range page {
			if matches[i] {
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

type textSearch struct {
	project *project
	text    []byte
	in      string
	exact   bool

	mu     sync.Mutex
	bodies map[bodyKey]bool // the same page comes back a hundred times
}

// A bodyKey is a body with the headers that say how to read it.
type bodyKey struct {
	blob              int64
	framing, encoding string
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
		stored, err := t.project.store.Request(ctx, e.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return false, err
		}
		if err == nil {
			parsed, _ := engine.ParseRequest(stored.Bytes)
			req := newRequest(parsed, stored)
			content, _, _ := req.content()
			if t.contains(req.head()) || t.contains(content) {
				return true, nil
			}
		}
	}
	if len(e.Rules) > 0 {
		sent, received, err := t.project.store.BrowserSide(ctx, e.ID)
		if err != nil {
			return false, err
		}
		if sent != nil && t.in != sideResponse && t.contains(sent.Bytes) || received != nil && t.in != sideRequest && t.contains(received.Bytes) {
			return true, nil
		}
	}
	if e.Status == http.StatusSwitchingProtocols {
		found := false
		err := t.project.store.Messages(ctx, e.ID, 1, func(m store.Message) bool {
			found = (t.in == "" || m.Outgoing == (t.in == sideRequest)) && t.contains(m.Data)
			return !found && ctx.Err() == nil
		})
		if found || err != nil {
			return found, err
		}
	}
	if t.in == sideRequest {
		return false, nil
	}
	responses, err := t.project.store.Responses(ctx, e.ID)
	if err != nil {
		return false, err
	}
	for i := range responses {
		if t.contains(responses[i].Head) || t.body(&responses[i]) {
			return true, nil
		}
	}
	leftover, err := t.project.store.Leftover(ctx, e.ID)
	return leftover != nil && t.contains(leftover.Bytes), err
}

func (t *textSearch) body(r *store.Response) bool {
	if r.Blob == 0 {
		return false
	}
	head, _ := engine.ParseResponse(r.Head, r.Method)
	key := bodyKey{blob: r.Blob, framing: string(head.Framing)}
	for _, h := range head.Lookup("Content-Encoding") {
		key.encoding += h.Value.String() + ","
	}
	t.mu.Lock()
	known, seen := t.bodies[key]
	t.mu.Unlock()
	if seen {
		return known
	}
	content, _, _ := newResponse(r).content()
	found := t.contains(content)
	t.mu.Lock()
	t.bodies[key] = found
	t.mu.Unlock()
	return found
}

func (t *textSearch) contains(data []byte) bool {
	if !t.exact {
		data = lower(data)
	}
	return bytes.Contains(data, t.text)
}
