package sitemap

import (
	"encoding/json/v2"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"testing"
)

var site = Origin{"https", "lab.test", 443}

// A history writes calls in a few words.
type history struct {
	Index
	calls []Call
}

// add records a call from "METHOD target status type", and returns its number.
func (h *history) add(line string, change ...func(*Call)) int64 {
	var c Call
	fmt.Sscan(line, &c.Method, &c.Target, &c.Status, &c.Type)
	c.ID, c.Origin, c.Actor, c.As = int64(len(h.calls)+1), site, "proxy", []string{"alice"}
	for _, f := range change {
		f(&c)
	}
	h.calls = append(h.calls, c)
	h.Put(c)
	return c.ID
}

func (h *history) replay(of int64, line string, change ...func(*Call)) int64 {
	base := h.calls[of-1]
	return h.add(line, append([]func(*Call){func(c *Call) {
		c.Actor, c.Original = "agent:x", &Original{base.ID, base.Origin, base.Target}
	}}, change...)...)
}

func as(names ...string) func(*Call)   { return func(c *Call) { c.As = names } }
func changed(all ...Param) func(*Call) { return func(c *Call) { c.Changed = all } }
func query(names ...string) (all []Param) {
	for _, name := range names {
		all = append(all, Param{Part: "query", Name: name})
	}
	return all
}
func (h *history) fields(names ...string) func(*Call) {
	return func(c *Call) { c.Fields = h.Share(c.ID, query(names...)) }
}

func list(v *View) string {
	var all []string
	for _, r := range v.Routes {
		all = append(all, fmt.Sprintf("%s %s %d", r.Method, r.Template, r.Exchanges()))
	}
	return strings.Join(all, "\n")
}

func expect(t *testing.T, got string, want ...string) {
	t.Helper()
	if all := strings.Join(want, "\n"); got != all {
		t.Errorf("got\n%s\nwant\n%s", got, all)
	}
}

func TestShapes(t *testing.T) {
	for text, want := range map[string]string{
		"12": "{id}", "0": "{id}", "-1": "-1", "1.5": "1.5", "v2": "v2", "me": "me", "12.pdf": "{id}.pdf", "a.pdf": "a.pdf",
		"550e8400-e29b-41d4-a716-446655440000": "{uuid}", "550E8400-E29B-41D4-A716-446655440000.PNG": "{uuid}.PNG",
		"550e8400-e29b-41d4-a716":    "550e8400-e29b-41d4-a716",
		"01ARZ3NDEKTSV4RRFFQ69G5FAV": "{ulid}", "91ARZ3NDEKTSV4RRFFQ69G5FAV": "91ARZ3NDEKTSV4RRFFQ69G5FAV",
		"507f1f77bcf86cd799439011": "{hex}", "facade": "facade", "20a4": "20a4", "deadbeefdeadbeef": "deadbeefdeadbeef",
		"d41d8cd98f00b204e9800998ecf8427e": "{hex}", "index-BX3f2a1b.js": "index-BX3f2a1b.js", "": "", "{id}": "{id}",
	} {
		if got := read(text).String(); got != want {
			t.Errorf("%q: got %s, want %s", text, got, want)
		}
	}
	if (Template{{Text: "{id}"}}).key() == (Template{{Kind: ID}}).key() {
		t.Error("a segment written {id} is taken for an identifier")
	}
	for target, want := range map[string]string{
		"/a/b?c=/d": "/a/b", "http://h/a?b": "/a", "http://h?b": "", "*": "*", "/": "/", "h:443": "h:443", "/a?u=http://x/y": "/a", "": "",
	} {
		if start, end := Path(target); target[start:end] != want {
			t.Errorf("%q: got %q", target, target[start:end])
		}
	}
}

func TestRoutes(t *testing.T) {
	var h history
	for _, line := range []string{
		"GET /users/12 200 json", "GET /users/98?page=1 200 json", "GET /users/me 200 json", "DELETE /users/12 403 json",
		"GET /orders/550e8400-e29b-41d4-a716-446655440000/items 200 json", "GET /orders/12/items 200 json", "GET /orders/12/items/ 200 json",
		"GET /users 200 json", "GET http://lab.test/users 200 json", "OPTIONS * 200 json",
	} {
		h.add(line)
	}
	h.add("GET /users/12 200 json", func(c *Call) { c.Origin.Port = 8443 })
	expect(t, list(h.View(nil)), "OPTIONS * 1", "GET /orders/{id}/items 1", "GET /orders/{id}/items/ 1", "GET /orders/{uuid}/items 1",
		"GET /users 2", "GET /users/me 1", "DELETE /users/{id} 1", "GET /users/{id} 2", "GET /users/{id} 1")
	v := h.View(nil)
	if r := v.Of(2); r.Example != 2 || len(v.Methods(r)) != 1 || v.Methods(r)[0].Method != "DELETE" || v.Of(99) != nil {
		t.Errorf("got %+v", r)
	}
}

// many adds a call for each of n values.
func (h *history) many(n int, format, answer string) {
	for i := range n {
		// Letters only, like a word: nothing in its shape says that it is a value.
		text := string([]byte{'a' + byte(i/26), 'a' + byte(i%26)})
		h.add(fmt.Sprintf(format, text) + " " + answer)
	}
}

func TestManyValues(t *testing.T) {
	for name, test := range map[string]struct {
		make func(*history)
		want []string
	}{
		"enough": {func(h *history) { h.many(Threshold, "GET /blog/post-%s", "200 html"); h.add("GET /blog 200 html") },
			[]string{"GET /blog 1", fmt.Sprintf("GET /blog/{slug} %d", Threshold)}},
		"another method follows": {func(h *history) {
			h.many(Threshold, "GET /blog/post-%s", "200 html")
			h.add("PUT /blog/post-aa 403 html")
		},
			[]string{fmt.Sprintf("GET /blog/{slug} %d", Threshold), "PUT /blog/{slug} 1"}},
		"another type stays apart": {func(h *history) { h.many(Threshold, "GET /blog/post-%s", "200 html"); h.add("GET /blog/feed 200 xml") },
			[]string{"GET /blog/feed 1", fmt.Sprintf("GET /blog/{slug} %d", Threshold)}},
		"another status stays apart": {func(h *history) {
			h.many(Threshold, "GET /%s", "404 html")
			h.add("GET /login 200 html")
			h.add("GET /zz 200 html")
			h.add("GET /zz 404 html")
		},
			[]string{"GET /login 1", "GET /zz 2", fmt.Sprintf("GET /{slug} %d", Threshold)}},
		"a cached page": {func(h *history) { h.many(Threshold, "GET /blog/post-%s", "200 html"); h.add("GET /blog/post-aa 304") },
			[]string{fmt.Sprintf("GET /blog/{slug} %d", Threshold+1)}},
		"answers in another order": {func(h *history) {
			h.many(Threshold/2, "GET /blog/post-%s", "200 html")
			h.many(Threshold, "GET /blog/post-%s", "500 html")
			h.many(Threshold, "GET /blog/post-%s", "200 html")
		},
			[]string{fmt.Sprintf("GET /blog/{slug} %d", 5*Threshold/2)}},
		"with a slash at the end": {func(h *history) {
			h.many(Threshold, "GET /%s/", "200 html")
			h.add("GET /docs/ 200 html")
			h.add("GET /docs/start 200 html")
		},
			[]string{"GET /docs/ 1", "GET /docs/start 1", fmt.Sprintf("GET /{slug}/ %d", Threshold)}},
		"replays are tries": {func(h *history) {
			h.many(Threshold, "GET /blog/post-%s", "200 html")
			for _, line := range []string{"GET /blog/post-aa 500 html", "GET /blog/post-ab' 404 html", "GET /blog/other 200 json"} {
				h.replay(1, line)
			}
		},
			[]string{fmt.Sprintf("GET /blog/{slug} %d", Threshold+3)}},
		"in the middle": {func(h *history) {
			h.many(Threshold, "GET /p/%s/reviews", "200 html")
			h.add("GET /p/aa 200 html")
			h.add("GET /p/new 200 html")
		},
			[]string{"GET /p/new 1", "GET /p/{slug} 1", fmt.Sprintf("GET /p/{slug}/reviews %d", Threshold)}},
		"a section is no value": {func(h *history) {
			h.many(Threshold, "GET /%s", "200 html")
			h.add("GET /docs 200 html")
			h.add("GET /docs/start 200 html")
		},
			[]string{"GET /docs 1", "GET /docs/start 1", fmt.Sprintf("GET /{slug} %d", Threshold)}},
	} {
		var h history
		test.make(&h)
		t.Run(name, func(t *testing.T) { expect(t, list(h.View(nil)), test.want...) })
	}
	// One less, or as many collections, and each keeps its route.
	var few, api history
	few.many(Threshold-1, "GET /blog/post-%s", "200 html")
	api.many(2*Threshold, "GET /api/%s", "200 json")
	api.many(2*Threshold, "GET /api/%s/12", "200 json")
	if n, m := len(few.View(nil).Routes), len(api.View(nil).Routes); n != Threshold-1 || m != 4*Threshold {
		t.Errorf("got %d and %d routes", n, m)
	}
}

// What a replay sends in place of an identifier tests it, and makes no other route.
func TestReplaysStay(t *testing.T) {
	var h history
	first := h.add("GET /users/12 200 json")
	h.add("GET /users/export 200 json")
	files := h.add("GET /files/7/raw 200 json")
	for _, line := range []string{
		"GET /users/13 403 json", "GET /users/12'%20or%201=1 500 json", "GET /users/admin 404 json", "GET /users/12 200 json", "GET /users/../../etc/passwd 400 json",
		"GET /users/me 200 json", "GET /users/me 401 json", "GET /users/export 200 json", "GET /users/12/roles 200 json", "GET /users/13/roles 200 json",
		"GET /users/login 302 html", "GET /users/nobody 0", "GET /admin/12 200 json", "DELETE /users/12 200 json",
	} {
		h.replay(first, line)
	}
	h.replay(files, "GET /files/7'/raw 200 json")
	v := h.View(nil)
	expect(t, list(v), "GET /admin/{id} 1", "GET /files/{id}/raw 2", "GET /users/export 2", "GET /users/me 2", "DELETE /users/{id} 1", "GET /users/{id} 8", "GET /users/{id}/roles 2")
	if r := v.Of(first); r.Params[0].Count != 6 || r.Replayed != 7 || r.Replays["agent:x"].Same != 1 {
		t.Errorf("got %+v, %+v", r.Params[0], r.Replays["agent:x"])
	}
	for id, want := range map[int64]int{files: 1, h.calls[len(h.calls)-2].ID: 0} {
		if got := v.Of(id).Params[0].Count; got != want {
			t.Errorf("e%d: %d values tried, want %d", id, got, want)
		}
	}
}

// The path of a replay may have less segments than the one of its original.
func TestShorterPath(t *testing.T) {
	var h history
	first := h.add("GET /7/8 200 json")
	h.replay(first, "GET /.. 400 html")
	v := h.View(nil)
	expect(t, list(v), "GET /{id}/{id} 2")
	for _, p := range v.Of(first).Params {
		if p.Count != 1 {
			t.Errorf("got %+v", p)
		}
	}
}

// The example of a route is what is best to replay: an answer of the target to the
// browser, that succeeded, and the last one of them.
func TestExample(t *testing.T) {
	var h history
	other := h.add("GET /b 200 json")
	var best int64
	for _, step := range []struct {
		line           string
		replay, better bool
	}{
		{"GET /a 500 json", true, true}, {"GET /a 200 json", true, true}, {"GET /a 403 json", true, false},
		{"GET /a 302 html", false, true}, {"GET /a 200 json", true, false},
		{"GET /a 204", false, true}, {"GET /a 200 json", false, true}, {"GET /a 500 json", false, false}, {"GET /a 300 json", false, false},
	} {
		add := h.add
		if step.replay {
			add = func(line string, _ ...func(*Call)) int64 { return h.replay(other, line) }
		}
		id := add(step.line)
		if step.better {
			best = id
		}
		if got := h.View(nil).Of(id).Example; got != best {
			t.Errorf("after %+v: got e%d, want e%d", step, got, best)
		}
	}
}

func TestCoverage(t *testing.T) {
	var h history
	first := h.add("GET /items/5?page=1&sort=a 200 json", h.fields("page", "sort"))
	h.add("GET /items/6?page=1 200 json", h.fields("page"), as(Undeclared))
	h.replay(first, "GET /items/5?page=2&sort=a 200 json", h.fields("page", "sort"), changed(query("page")...))
	h.replay(first, "GET /items/6?page=1&sort=a 403 json", h.fields("page", "sort"), as("bob"))
	h.replay(first, "GET /items/5?page=1&sort=a&debug=1 0", h.fields("page", "sort", "debug"), as("bob"), changed(query("debug")...))
	h.replay(first, "GET /items/5?page=1&sort=a 401 json", h.fields("page", "sort"), as(Anonymous), changed(Param{Part: PartHeader, Name: "X-Role"}, Param{Part: PartCookie, Name: "lang"}))
	h.add("GET /items/7 200 html", func(c *Call) { c.Written, c.Actor, c.Format = true, "owner", "json" })
	r := h.View(nil).Of(first)
	names := func(all []*Tried) string {
		var out []string
		for _, p := range all {
			out = append(out, strings.TrimSpace(p.Part+" "+p.Name))
		}
		return strings.Join(out, ", ")
	}
	for who, want := range map[string]string{"": "query sort", "alice": "path, query sort, query debug", "bob": "query page, query sort", Anonymous: "path, query page, query sort, query debug"} {
		if got := names(r.Untried(who)); got != want {
			t.Errorf("as %q: got %q, want %q", who, got, want)
		}
	}
	if got := r.Uncalled([]string{"alice", "bob", "carol", Anonymous}); !slices.Equal(got, []string{"carol"}) {
		t.Errorf("got %v", got)
	}
	if got := fmt.Sprint(r.Statuses); got != "map[alice:map[200:3] anonymous:map[401:1] bob:map[0:1 403:1] undeclared:map[200:1]]" {
		t.Errorf("got %s", got)
	}
	by := r.Replays["agent:x"]
	if by.Count != 4 || by.Same != 0 || by.Changed[Param{Part: PartHeader, Name: "X-Role"}].Seen != 6 || r.Written["owner"] != 1 || !maps.Equal(r.ReplaysAs, map[string]int{"alice": 1, "bob": 2, Anonymous: 1}) {
		t.Errorf("got %+v, %v, %v", by, r.Written, r.ReplaysAs)
	}
	if fmt.Sprint(r.Types, r.Formats) != "[html json] [json]" {
		t.Errorf("got %q, %q", r.Types, r.Formats)
	}
	for _, p := range r.Params {
		if p.Added != (p.Name == "debug") {
			t.Errorf("got %+v", p)
		}
	}
}

func TestFixes(t *testing.T) {
	template := func(parts ...string) (t Template) {
		t = Template{{}}
		for _, p := range parts {
			if kind, found := strings.CutPrefix(p, "$"); found {
				t = append(t, Segment{Kind: Kind(kind)})
			} else {
				t = append(t, Segment{Text: p})
			}
		}
		return t
	}
	var h history
	h.many(Threshold, "GET /api/%s", "200 json")
	for _, line := range []string{"GET /users/12 200 json", "GET /users/13 200 json", "GET /users/me 200 json", "GET /a/one/5 200 json", "GET /a/two/6 200 json", "GET /a/two/x 200 json"} {
		h.add(line)
	}
	me := int64(Threshold + 3)
	for name, test := range map[string]struct {
		fixes []Fix
		want  []string
	}{
		"merged":            {[]Fix{{1, site, template("users", "$slug")}}, []string{"GET /users/{slug} 3"}},
		"one apart":         {[]Fix{{1, site, template("users", "12")}}, []string{"GET /users/12 1", "GET /users/me 1", "GET /users/{id} 1"}},
		"merged but one":    {[]Fix{{1, site, template("users", "$slug")}, {2, site, template("users", "me")}}, []string{"GET /users/me 1", "GET /users/{slug} 2"}},
		"precise one first": {[]Fix{{1, site, template("users", "me")}, {2, site, template("users", "$slug")}}, []string{"GET /users/me 1", "GET /users/{slug} 2"}},
		"last one":          {[]Fix{{1, site, template("users", "$slug")}, {2, site, template("users", "$each")}}, []string{"GET /users/12 1", "GET /users/13 1", "GET /users/me 1"}},
		"another origin":    {[]Fix{{1, Origin{"http", "lab.test", 80}, template("users", "$slug")}}, []string{"GET /users/me 1", "GET /users/{id} 2"}},
		"two places":        {[]Fix{{1, site, template("a", "$slug", "$id")}}, []string{"GET /a/two/x 1", "GET /a/{slug}/{id} 2"}},
		"what comes later":  {[]Fix{{1, site, template("a", "$slug", "$slug")}}, []string{"GET /a/{slug}/{slug} 3"}},
	} {
		h.Forget()
		v := h.View(test.fixes)
		var got []string
		prefix := "GET /" + strings.Split(test.want[0], "/")[1] + "/"
		for _, line := range strings.Split(list(v), "\n") {
			if strings.HasPrefix(line, prefix) {
				got = append(got, line)
			}
		}
		if !slices.Equal(got, test.want) {
			t.Errorf("%s: got %q, want %q", name, got, test.want)
		}
	}
	h.Forget()
	if v := h.View([]Fix{{3, site, template("api", "$each")}}); len(v.Routes) != Threshold+6-1 || v.Of(1).Fix != 3 || v.Of(me).Fix != 0 {
		t.Errorf("got\n%s", list(v))
	}
	wide, narrow := Fix{1, site, template("a", "$slug", "$id")}, Fix{2, site, template("a", "two", "$id")}
	other, longer := Fix{3, Origin{"http", "lab.test", 80}, narrow.Template}, Fix{4, site, template("a", "two", "$id", "x")}
	if !wide.Covers(&narrow) || narrow.Covers(&wide) || wide.Covers(&other) || wide.Covers(&longer) {
		t.Error("wrong covers")
	}
}

// A view does not change once it is given, whatever comes after.
func TestViewsStay(t *testing.T) {
	var h history
	h.add("GET /a 0", func(c *Call) { c.Status = 0 })
	h.add("GET /b 200 json")
	before := h.View(nil)
	h.Put(h.calls[0])
	if h.View(nil) != before {
		t.Error("the same call made another view")
	}
	c := h.calls[0]
	c.Status = 500
	h.Put(c)
	h.add("GET /c 200 json")
	if got := fmt.Sprint(before.Of(1).Statuses, len(before.Routes), before.calls[0].Status); got != "map[alice:map[0:1]] 2 0" {
		t.Errorf("the first view changed: %s", got)
	}
	if v := h.View(nil); len(v.Routes) != 3 || v.Of(1).Statuses["alice"][500] != 1 {
		t.Errorf("got\n%s", list(v))
	}
	// Whatever changes in a call, the next view has it.
	for name, change := range map[string]func(*Call){
		"origin": func(c *Call) { c.Origin.Port = 8443 }, "method": func(c *Call) { c.Method = "PUT" }, "target": func(c *Call) { c.Target = "/z" },
		"type": func(c *Call) { c.Type = "html" }, "format": func(c *Call) { c.Format = "form" }, "actor": func(c *Call) { c.Actor = "owner" },
		"account": func(c *Call) { c.As = []string{"bob"} }, "fields": h.fields("q"), "changed": changed(query("q")...),
		"written": func(c *Call) { c.Written = true }, "original": func(c *Call) { c.Original = &Original{2, site, "/b"} },
	} {
		before, c := h.View(nil), h.calls[2]
		change(&c)
		h.Put(c)
		if h.View(nil) == before {
			t.Errorf("another %s made no other view", name)
		}
		h.Put(h.calls[2])
	}
	// One that comes late has its place.
	h.Put(Call{ID: 7, Origin: site, Method: "GET", Target: "/late/7", As: []string{"bob"}})
	h.Put(Call{ID: 5, Origin: site, Method: "GET", Target: "/late/5", As: []string{"bob"}})
	if v := h.View(nil); v.Of(5) == nil || v.Of(5) != v.Of(7) || v.Of(5).Example != 7 || !slices.Equal(h.From("bob"), []int64{5, 7}) {
		t.Errorf("got\n%s\nfrom bob %v", list(v), h.From("bob"))
	}
}

// Requests share their fields only when they have the same.
func TestShare(t *testing.T) {
	var x Index
	first := x.Share(1, query("a", "b"))
	if got := x.Share(2, query("a", "b")); got != first || got.Seen != 1 {
		t.Errorf("got %+v", got)
	}
	for _, other := range [][]Param{query("a", "c"), query("ab"), query("b", "a"), {{Part: "form", Name: "a"}, {Part: "query", Name: "b"}}, nil} {
		if got := x.Share(3, other); got == first || !slices.Equal(got.Params, other) {
			t.Errorf("%v: got %+v", other, got)
		}
	}
}

func TestMergeAndSplit(t *testing.T) {
	var h history
	about, contact := h.add("GET /pages/about 200 html"), h.add("GET /pages/contact 200 html")
	order, other := h.add("GET /users/1/orders/7.pdf 200 pdf"), h.add("GET /users/2/orders/8.pdf 200 pdf")
	slash, deep := h.add("GET /pages/ 200 html"), h.add("GET /pages/a/b 200 html")
	odd := h.add("GET /pages/{slug} 200 html")
	v := h.View(nil)
	merged, err := Merge([]*Route{v.Of(about), v.Of(contact)})
	if err != nil || merged.String() != "/pages/{slug}" {
		t.Fatalf("got %s, %v", merged, err)
	}
	for _, ids := range [][]int64{{about}, {about, deep}, {about, slash}, {order, other}} {
		var routes []*Route
		for _, id := range ids {
			routes = append(routes, v.Of(id))
		}
		if got, err := Merge(routes); err == nil {
			t.Errorf("%v: got %s", ids, got)
		}
	}
	if got := v.Split(order, false).String(); got != "/users/1/orders/7.pdf" {
		t.Errorf("got %s", got)
	}
	if got := v.Split(about, false); got != nil {
		t.Errorf("got %s", got)
	}
	each := v.Split(order, true)
	if each.String() != "/users/{each}/orders/{each}" {
		t.Errorf("got %s", each)
	}
	fixes := []Fix{{1, site, merged}, {2, site, each}}
	// A fix is read as it was written, also when a segment of the path looks like a value.
	fixes = append(fixes, Fix{3, site, v.Of(odd).Template})
	for i, f := range fixes {
		data, err := json.Marshal(f)
		var back Fix
		if err != nil || json.Unmarshal(data, &back) != nil || back.ID != f.ID || back.Origin != f.Origin || !slices.Equal(back.Template, f.Template) {
			t.Errorf("%d: %s gives %+v, %v", i, data, back, err)
		}
	}
	var broken Template
	if err := json.Unmarshal([]byte(`{"path":"/a","values":{"1":"id"}}`), &broken); err == nil {
		t.Errorf("got %s", broken)
	}
	h.Forget()
	v = h.View(fixes)
	if v.Of(about) != v.Of(contact) || v.Of(order) == v.Of(other) || v.Of(odd) == v.Of(about) || v.Of(odd).Template[2].Kind != Literal {
		t.Errorf("got\n%s", list(v))
	}
	// Values that are no identifier are split first, and the identifiers beside them stay.
	h = history{}
	for i := range Threshold {
		h.add(fmt.Sprintf("GET /users/name-%c%c/orders/%d 200 json", 'a'+i/26, 'a'+i%26, i))
	}
	me := h.add("GET /users/me/orders/3 200 json")
	v = h.View(nil)
	if got := v.Split(me, false).String(); got != "/users/me/orders/{id}" {
		t.Errorf("got %s from\n%s", got, list(v))
	}
}

// A target chooses its paths, and one may have as many segments as a head can hold: the
// work follows its length, not the square of it.
func TestLongPath(t *testing.T) {
	var h history
	h.add("GET /users/12 200 json")
	long := h.add("GET " + strings.Repeat("/a", 20_000) + " 200 json")
	ids := h.add("GET " + strings.Repeat("/1", 20_000) + " 200 json")
	h.replay(ids, "GET "+strings.Repeat("/2", 20_000)+" 200 json")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	v := h.View(nil)
	runtime.ReadMemStats(&after)
	if used := (after.TotalAlloc - before.TotalAlloc) >> 20; used > 100 {
		t.Errorf("%d MB for three paths of 40 KB", used)
	}
	if len(v.Routes) != 3 || len(v.Of(long).Template) != 20_001 {
		t.Errorf("%d routes", len(v.Routes))
	}
}

// A path that only somebody's tries made up, and that is not there, is no route left to test.
func TestProbed(t *testing.T) {
	var h history
	written := func(c *Call) { c.Written, c.Actor = true, "agent:x" }
	base := h.add("GET /users/12 200 json")
	h.replay(base, "DELETE /users/12 405 json")
	h.replay(base, "DELETE /users/12 0")
	h.replay(base, "GET /admin 404 html")
	h.add("GET /backup 404 html", written)
	h.add("GET /backup 0", written) // says nothing more
	h.add("GET /secret 403 html", written)
	h.add("GET /silent 0", written)
	h.add("GET /gone 404 html") // a page of the target asked for it
	h.replay(base, "GET /users/12 404 json")
	probed := func() string {
		var all []string
		for _, r := range h.View(nil).Routes {
			if r.Probed() {
				all = append(all, r.Method+" "+r.Template.String())
			}
		}
		return strings.Join(all, ", ")
	}
	if got := probed(); got != "GET /admin, GET /backup, DELETE /users/{id}" {
		t.Errorf("got %s", got)
	}
	// It is one as soon as something is there.
	h.add("GET /admin 200 html", written)
	h.add("GET /backup 404 html")
	if got := probed(); got != "DELETE /users/{id}" {
		t.Errorf("got %s", got)
	}
}
