package sitemap

import (
	"cmp"
	"slices"
	"strings"
)

// A View is the routes at a moment. It does not change.
type View struct {
	// Routes are in the order of their origin, then of their path.
	Routes []*Route
	calls  []Call
	of     []int32 // the route of each call
}

// Of returns the route of an exchange, or nil when it has none.
func (v *View) Of(id int64) *Route {
	at, known := find(v.calls, id)
	if !known {
		return nil
	}
	return v.Routes[v.of[at]]
}

// Finder returns what finds the routes of a path that may not be in the history, one for
// each method: those of the most precise template that takes it. A segment that has value
// is of any value, and only a parameter takes it. With loose, what comes before the path is
// not known either: any route that ends with it will do.
func (v *View) Finder(value string) func(origin Origin, target string, loose bool) []*Route {
	type place struct {
		origin Origin
		length int
	}
	places, origins := map[place][]*Route{}, map[Origin][]*Route{}
	for _, r := range v.Routes {
		at := place{r.Origin, len(r.Template)}
		places[at] = append(places[at], r)
		origins[r.Origin] = append(origins[r.Origin], r)
	}
	return func(origin Origin, target string, loose bool) (found []*Route) {
		path, best := segments(target), -1
		among := places[place{origin, len(path)}]
		if loose {
			path, among = path[1:], origins[origin] // without what is before the first slash
		}
		for _, r := range among {
			if len(r.Template) < len(path) {
				continue
			}
			literals := 0
			for i, s := range r.Template[len(r.Template)-len(path):] {
				if any := value != "" && strings.Contains(path[i], value); any && s.Kind == Literal || !any && !s.takes(path[i]) {
					literals = -1
					break
				}
				if s.Kind == Literal {
					literals++
				}
			}
			switch {
			case literals < best || literals < 0 || loose && literals == 0:
			case literals > best:
				found, best = []*Route{r}, literals
			default:
				found = append(found, r)
			}
		}
		return found
	}
}

// Methods returns the routes of the same path with other methods.
func (v *View) Methods(r *Route) (all []*Route) {
	for _, other := range v.Routes {
		if other != r && other.Origin == r.Origin && other.path == r.path {
			all = append(all, other)
		}
	}
	return all
}

// Calls gives those of a route, in their order.
func (v *View) Calls(r *Route) func(yield func(*Call) bool) {
	return func(yield func(*Call) bool) {
		for _, at := range r.calls {
			if !yield(&v.calls[at]) {
				return
			}
		}
	}
}

// sort puts the routes and their parameters in the order that a reader expects.
func (v *View) sort() {
	order := make([]int32, len(v.Routes))
	for i := range order {
		order[i] = int32(i)
	}
	parts := map[string]int{PartPath: 1, "query": 2, "form": 3, "json": 4, "body": 5}
	names := make([]string, len(v.Routes))
	for i, r := range v.Routes {
		names[i] = r.Template.String()
		slices.Sort(r.Types)
		slices.Sort(r.Formats)
		slices.SortStableFunc(r.Params, func(a, b *Tried) int { return cmp.Or(parts[a.Part]-parts[b.Part], a.At-b.At) })
	}
	slices.SortFunc(order, func(a, b int32) int {
		x, y := v.Routes[a], v.Routes[b]
		return cmp.Or(strings.Compare(x.Origin.Host, y.Origin.Host), strings.Compare(x.Origin.Scheme, y.Origin.Scheme), x.Origin.Port-y.Origin.Port,
			strings.Compare(names[a], names[b]), strings.Compare(x.path, y.path), strings.Compare(x.Method, y.Method))
	})
	routes, to := make([]*Route, len(order)), make([]int32, len(order))
	for i, from := range order {
		routes[i], to[from] = v.Routes[from], int32(i)
	}
	v.Routes = routes
	for i := range v.of {
		v.of[i] = to[v.of[i]]
	}
}
