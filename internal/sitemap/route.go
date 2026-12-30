package sitemap

import (
	"maps"
	"slices"
)

// A Route is the calls of one method on the paths of one template.
type Route struct {
	Origin   Origin
	Method   string
	Template Template
	// Fix is the correction that made it, or 0.
	Fix int
	// Example is an exchange to start from: the last one that is no replay and that
	// succeeded, else the best there is.
	Example int64
	// Statuses counts the calls by account and by status.
	Statuses map[string]map[int]int
	Params   []*Tried
	// Replays are by actor, and ReplaysAs by account.
	Replays   map[string]*Replays
	ReplaysAs map[string]int
	Replayed  int
	// Written counts by actor the requests that somebody made up.
	Written        map[string]int
	Types, Formats []string

	path   string // the key of the template
	calls  []int32
	rank   int // of the example
	params map[Param]*Tried
	fields map[*Fields]bool // those seen, true when something else than a replay had them
	// first is the first value of each parameter, in a call that is no replay.
	first map[Param]uint64
	// real is true when something says that the route is there, and absent when an answer
	// said that it is not.
	real, absent bool
	// empty is true when a try got a success without a body, and full when something says
	// more: another answer, or the browser that asked.
	empty, full bool
	// there is true when something answered, and missed when an answer said that nothing is.
	there, missed bool
	// to is the host of the redirections, and stays true when something else answered.
	to    string
	stays bool
}

// Leads is the other host that every answer redirects to, or empty.
func (r *Route) Leads() string {
	if r.stays {
		return ""
	}
	return r.to
}

// Gone reports whether every answer was that nothing is there, whoever asked.
func (r *Route) Gone() bool { return r.missed && !r.there }

// Probed reports whether only tries made the route up, a replay or a request that somebody
// wrote, and every answer was that the path or the method is not there.
func (r *Route) Probed() bool { return r.absent && !r.real }

// Empty reports whether only tries made the route up, and none got more than a success
// without a body. Some servers answer so for any path: it may not be there.
func (r *Route) Empty() bool { return r.empty && !r.full }

// Exchanges is how many calls the route has.
func (r *Route) Exchanges() int { return len(r.calls) }

// Tried is a parameter of a route, with how many tries sent another value: a replay, than
// its original, and a request that somebody wrote, than the first one of the route.
type Tried struct {
	Param
	Count int
	Sent  int // those of Count that are no replay
	As    map[string]int
	// Added is true for one that only replays have.
	Added bool
	// Seen is an exchange that has it.
	Seen int64
}

// Replays are those of an actor.
type Replays struct {
	Count int
	// Changed counts them by what they changed, and Same those that changed nothing.
	Changed map[Param]*Changed
	Same    int
}

// Changed counts the replays that changed a value. Seen is the last one.
type Changed struct {
	Count int
	Seen  int64
}

// add counts a call. status is what its answer means: see [builder.status].
func (r *Route) add(at int32, c *Call, status int, path []string, original *compared) {
	r.calls = append(r.calls, at)
	replay := c.Original != nil
	if status == 404 || status == 410 {
		r.missed = true
	} else if status != 0 {
		r.there = true
	}
	if c.Status != 0 {
		r.stays = r.stays || c.To == "" || r.to != "" && r.to != c.To
		r.to = c.To
	}
	if absent := status == 404 || status == 405; absent && (replay || c.Written) {
		r.absent = true
	} else if absent || c.Status != 0 || !replay && !c.Written {
		r.real = true
	}
	if made := replay || c.Written; made && c.Empty {
		r.empty = true
	} else if !made || c.Status != 0 && status != 404 && status != 405 {
		r.full = true
	}
	success := c.Status >= 200 && c.Status < 300
	rank := 1
	switch {
	case !replay && success:
		rank = 4
	case !replay:
		rank = 3
	case success:
		rank = 2
	}
	if rank >= r.rank {
		r.Example, r.rank = c.ID, rank
	}
	for _, as := range c.As {
		if r.Statuses[as] == nil {
			r.Statuses[as] = map[int]int{}
		}
		r.Statuses[as][c.Status]++
	}
	add := func(list *[]string, value string) {
		if value != "" && !slices.Contains(*list, value) {
			*list = append(*list, value)
		}
	}
	add(&r.Types, c.Type)
	add(&r.Formats, c.Format)
	// Most of the calls have the fields of another one.
	if known, seen := r.fields[c.Fields]; !seen || !known && !replay {
		r.fields[c.Fields] = !replay
		for i, s := range r.Template {
			if s.Kind != Literal {
				r.param(Param{Part: PartPath, At: i}, c.ID, replay)
			}
		}
		if c.Fields != nil {
			for _, p := range c.Fields.Params {
				r.param(p, c.ID, replay)
			}
		}
	}
	if c.Written {
		r.Written[c.Actor]++
	}
	if !replay {
		r.compare(c)
		return
	}
	r.Replayed++
	for _, as := range c.As {
		r.ReplaysAs[as]++
	}
	by := r.Replays[c.Actor]
	if by == nil {
		by = &Replays{Changed: map[Param]*Changed{}}
		r.Replays[c.Actor] = by
	}
	by.Count++
	changed := slices.Concat(r.changed(path, original), c.Changed)
	if len(changed) == 0 {
		by.Same++
	}
	for _, p := range changed {
		if by.Changed[p] == nil {
			by.Changed[p] = &Changed{}
		}
		by.Changed[p].Count++
		by.Changed[p].Seen = c.ID
		if p.Part == PartHeader || p.Part == PartCookie {
			continue // no parameter: a request has too many of them
		}
		t := r.param(p, c.ID, true)
		t.Count++
		for _, as := range c.As {
			t.As[as]++
		}
	}
}

// compare counts what a request that is no replay sent with another value than the first one
// that had it. Only what somebody wrote is a try: the browser goes from page to page. The
// path is left out for the same reason: a reader of /orders/1 then /orders/2 may only follow
// links, and the access to /orders/{id} would look tested.
func (r *Route) compare(c *Call) {
	for i, value := range c.Values {
		p := c.Fields.Params[i]
		switch first, known := r.first[p]; {
		case value == 0:
		case !known:
			r.first[p] = value
		case c.Written && value != first:
			t := r.param(p, c.ID, false)
			t.Count++
			t.Sent++
			for _, as := range c.As {
				t.As[as]++
			}
		}
	}
}

// changed returns the places of the path with another value than the original's. One is
// compared only when what comes before it is the same: the number of an order says
// nothing of the one of an invoice.
func (r *Route) changed(path []string, original *compared) (all []Param) {
	for i, s := range r.Template {
		if i >= len(original.template) {
			break
		}
		if s.Kind != Literal {
			if i >= len(path) || path[i] != original.path[i] {
				all = append(all, Param{Part: PartPath, At: i})
			}
			continue
		}
		if original.template[i] != s {
			break
		}
	}
	return all
}

func (r *Route) param(p Param, id int64, replay bool) *Tried {
	t := r.params[p]
	if t == nil {
		t = &Tried{Param: p, As: map[string]int{}, Added: true, Seen: id}
		r.params[p] = t
		r.Params = append(r.Params, t)
	}
	t.Added = t.Added && replay
	return t
}

// Untried returns the parameters that no try gave another value, as an account
// unless it is empty.
func (r *Route) Untried(as string) (all []*Tried) {
	for _, p := range r.Params {
		if as == "" && p.Count == 0 || as != "" && p.As[as] == 0 {
			all = append(all, p)
		}
	}
	return all
}

// Uncalled keeps the accounts that never called the route.
func (r *Route) Uncalled(accounts []string) (all []string) {
	for _, name := range accounts {
		if len(r.Statuses[name]) == 0 {
			all = append(all, name)
		}
	}
	return all
}

// Actors returns those that replayed the route, in order.
func (r *Route) Actors() []string { return slices.Sorted(maps.Keys(r.Replays)) }
