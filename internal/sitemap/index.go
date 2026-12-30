// Package sitemap finds the routes of a target in the exchanges of its history, and
// counts what was tried on each. It reads no bytes and no database: see [Call].
package sitemap

import (
	"cmp"
	"slices"
	"strings"
)

// Threshold is from how many values, seen at one place of a path with the same method,
// status and type, they are taken for the values of a parameter. The page of the sitemap
// in docs/agents says where it comes from.
const Threshold = 40

// An Origin is where a request goes.
type Origin struct {
	Scheme string `json:"scheme"`
	Host   string `json:"host"`
	Port   int    `json:"port"`
}

// The parts of a [Param] beside those of an edit.
const (
	PartPath   = "path"
	PartHeader = "header"
	PartCookie = "cookie"
)

// A Param is a named value of a request. In the path, it has no name: At is its segment.
type Param struct {
	Part string
	Name string
	At   int
}

// Fields are the parameters of a request, the path aside, in their order. Requests with
// the same ones share them.
type Fields struct {
	Params []Param
	// Seen is an exchange that has them.
	Seen int64
}

// A Call is an exchange whose request left.
type Call struct {
	ID     int64
	Origin Origin
	Method string
	// Target is as it was sent, with its query.
	Target string
	Status int // 0 without an answer
	// Type is that of the response, and Format that of the body of the request.
	Type, Format string
	Actor        string
	// As are the accounts whose secrets were in the request, [Anonymous] or
	// [Undeclared]. There is one at least.
	As     []string
	Fields *Fields
	// Values has one number for the value of each parameter of Fields, to tell two values
	// apart, and 0 for one that says nothing, such as a secret. A replay has none.
	Values []uint64
	// Original is what the call is a replay of, and nil for any other one. Changed are
	// then the parameters, headers and cookies that it sent with another value. Those of
	// the path are not there: they depend on the routes.
	Original *Original
	Changed  []Param
	// Written is true for a request that somebody made up: neither a replay, nor one of
	// the browser.
	Written bool
	// Page tells the pages of an origin apart, and is 0 when nothing does.
	Page int64
	// Empty is true for a success without a body.
	Empty bool
	// To is the host that a redirection leads to, when it is another one.
	To string
}

type pageKey struct {
	origin Origin
	page   int64
}

// An Original is the first exchange of a chain of replays.
type Original struct {
	ID     int64
	Origin Origin
	Target string
}

const (
	// Anonymous is a request without anything that authenticates.
	Anonymous = "anonymous"
	// Undeclared is one with something that seems to authenticate, and that no identity
	// declares.
	Undeclared = "undeclared"
)

// An Index has the calls of a project. It is for one goroutine at a time, and its views
// for all.
type Index struct {
	calls  []Call // by ID
	shared map[string]*Fields
	view   *View // of the calls there are, nil after a change
	lent   bool  // a view reads the array of the calls
	gone   map[pageKey]bool
}

// Put adds a call, or replaces the one of the same exchange.
func (x *Index) Put(c Call) {
	if n := len(x.calls); n == 0 || x.calls[n-1].ID < c.ID {
		x.calls, x.view = append(x.calls, c), nil // past the end of what a view reads
		return
	}
	at, known := find(x.calls, c.ID)
	if known && x.calls[at].same(&c) {
		return
	}
	if x.view = nil; x.lent {
		x.calls, x.lent = slices.Clone(x.calls), false
	}
	if known {
		x.calls[at] = c
	} else {
		x.calls = slices.Insert(x.calls, at, c)
	}
}

func find(calls []Call, id int64) (at int, known bool) {
	return slices.BinarySearchFunc(calls, id, func(c Call, id int64) int { return cmp.Compare(c.ID, id) })
}

// same reports whether nothing changed. A response in progress is read again each time.
func (c *Call) same(other *Call) bool {
	return c.Origin == other.Origin && c.Method == other.Method && c.Target == other.Target && c.Status == other.Status &&
		c.Type == other.Type && c.Format == other.Format && c.Actor == other.Actor && slices.Equal(c.As, other.As) &&
		c.Fields == other.Fields && slices.Equal(c.Values, other.Values) && slices.Equal(c.Changed, other.Changed) && c.Written == other.Written && c.Page == other.Page && c.To == other.To &&
		(c.Original == nil) == (other.Original == nil) && (c.Original == nil || *c.Original == *other.Original)
}

// Share returns the fields of an exchange, those of an earlier one when they are the same.
func (x *Index) Share(id int64, params []Param) *Fields {
	var b strings.Builder
	for _, p := range params {
		b.WriteString(p.Part)
		b.WriteByte(0)
		b.WriteString(p.Name)
		b.WriteByte(0)
	}
	if known := x.shared[b.String()]; known != nil {
		return known
	}
	if x.shared == nil {
		x.shared = map[string]*Fields{}
	}
	f := &Fields{Params: params, Seen: id}
	x.shared[b.String()] = f
	return f
}

// From returns the exchanges of an account, in order, and never nil.
func (x *Index) From(account string) []int64 {
	all := []int64{}
	for i := range x.calls {
		if slices.Contains(x.calls[i].As, account) {
			all = append(all, x.calls[i].ID)
		}
	}
	return all
}

// Gone says that a page of an origin only tells that nothing is there, whatever its status.
func (x *Index) Gone(origin Origin, page int64) {
	if x.gone == nil {
		x.gone = map[pageKey]bool{}
	}
	x.gone[pageKey{origin, page}], x.view = true, nil
}

// Forget makes the next view a new one, for fixes that changed.
func (x *Index) Forget() { x.view = nil }

// View returns the routes as they are now.
func (x *Index) View(fixes []Fix) *View {
	if x.view == nil {
		x.view, x.lent = newView(x.calls, fixes, Threshold, x.gone), true
	}
	return x.view
}
