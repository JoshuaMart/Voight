package service

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func mustMap(t *testing.T, s *Service, actor string, r SitemapRequest) *Sitemap {
	t.Helper()
	m, err := s.Sitemap(t.Context(), actor, r)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// routesOf writes a route a line: its name, who called it, and what was tried.
func routesOf(m *Sitemap) string {
	var b strings.Builder
	for _, r := range m.Routes {
		fmt.Fprintf(&b, "%s %s %s |", r.Example, r.Method, r.Path)
		for _, c := range r.Called {
			fmt.Fprintf(&b, " %s:%v", c.As, slices.Sorted(maps.Keys(c.Statuses)))
		}
		fmt.Fprintf(&b, " | never %v | %d replays |", r.NotCalled, r.Replays)
		for _, p := range r.Parameters {
			fmt.Fprintf(&b, " %s %s=%d", p.Part, p.Name, p.Tried)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func compareText(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s: got\n%s\nand not\n%s", what, got, want)
	}
}

func TestSitemap(t *testing.T) {
	s := newTest(t)
	_, request := newShop(t)
	mustSend(t, s, request("/orders/7?view=full&lang=fr", "Cookie: session="+aliceSession)) // e1
	mustSend(t, s, request("/login"))                                                       // e2
	mustSend(t, s, request("/orders/8", "Cookie: session=somebody-else-0123456789"))        // e3
	mustSend(t, s, request("/orders/me", "Cookie: session="+aliceSession))                  // e4
	mustConfigure(t, s, ConfigureRequest{Identities: []IdentityRequest{
		{Name: "alice", From: "e1", Take: []string{"cookie.session"}},
		{Name: "bob", From: "e2", Take: []string{"set-cookie.session"}},
		{Name: "elsewhere", Hosts: []string{"other.test"}, Cookies: []string{"session=for-another-host-01"}},
	}})
	compareText(t, "at first", routesOf(mustMap(t, s, agent, SitemapRequest{})), `e2 GET /login | anonymous:[200] | never [alice bob] | 0 replays |
e4 GET /orders/me | alice:[200] | never [bob anonymous] | 0 replays |
e1 GET /orders/{id} | alice:[200] undeclared:[302] | never [bob anonymous] | 0 replays | path {id}=0 query view=0 query lang=0
`)

	mustReplay(t, s, ReplayRequest{ID: "e1", As: []string{"bob", Anonymous}})                                                                 // e5, e6: no value changed
	mustReplay(t, s, ReplayRequest{ID: "e1", Edits: edits(t, `{"op":"set","part":"query","name":"view","value":"1'"}`)})                      // e7
	mustReplay(t, s, ReplayRequest{ID: "e7", Edits: edits(t, `{"op":"set","part":"path","value":"/orders/7'"}`)})                             // e8: a chain
	mustReplay(t, s, ReplayRequest{ID: "e1", Edits: edits(t, `{"op":"add","part":"query","name":"debug","value":"1"}`), As: []string{"bob"}}) // e9
	compareText(t, "after replays", routesOf(mustMap(t, s, agent, SitemapRequest{Path: "/orders/{id}"})),
		`e1 GET /orders/{id} | alice:[200] bob:[200] anonymous:[302] undeclared:[302] | never [] | 5 replays | path {id}=1 query view=2 query lang=0 query debug=1
`)
	compareText(t, "as bob", routesOf(mustMap(t, s, agent, SitemapRequest{Path: "/orders/{id}", As: "bob"})),
		`e1 GET /orders/{id} | alice:[200] bob:[200] anonymous:[302] undeclared:[302] | never [] | 2 replays | path {id}=0 query view=0 query lang=0 query debug=1
`)
	for left, want := range map[string]string{leftRoute: "/login /orders/me", leftParameter: "/orders/{id}", leftIdentity: "/login /orders/me"} {
		m := mustMap(t, s, agent, SitemapRequest{NotTried: left})
		var paths []string
		for _, r := range m.Routes {
			paths = append(paths, r.Path)
		}
		if got := strings.Join(paths, " "); got != want || m.Coverage != (Coverage{Routes: 3, NotReplayed: 2, NotCalled: 2, Parameters: 4, NotTried: 1}) {
			t.Errorf("%s: got %s, %+v", left, got, m.Coverage)
		}
	}

	r := mustMap(t, s, agent, SitemapRequest{ID: "e8"}).Route
	if r == nil || r.Path != "/orders/{id}" || r.Exchange == nil || r.Exchange.ID != "e1" || len(r.Replayed) != 1 {
		t.Fatalf("got %+v", r)
	}
	if by := r.Replayed[0]; by.Actor != agent || by.Count != 5 || by.Same != 2 || fmt.Sprint(by.Changed) != "[{query view 2} {path {id} 1} {query debug 1}]" {
		t.Errorf("got %+v", by)
	}
	if got := search(t, s, SearchRequest{Route: "e8"}); got != "e9 e8 e7 e6 e5 e3 e1" {
		t.Errorf("the exchanges of the route are %s", got)
	}
	if got := search(t, s, SearchRequest{Route: "e8", Status: []string{"302"}}); got != "e6 e3" {
		t.Errorf("the exchanges of the route are %s", got)
	}
}

// The search by identity goes by the secrets that a request had, whoever sent it, and has
// those that did not leave too.
func TestSearchByIdentity(t *testing.T) {
	s := newTest(t)
	_, request := newShop(t)
	mustSend(t, s, request("/orders/7", "Cookie: session="+aliceSession))            // e1
	mustSend(t, s, request("/login"))                                                // e2
	mustSend(t, s, request("/orders/8", "Cookie: session=somebody-else-0123456789")) // e3
	mustConfigure(t, s, ConfigureRequest{Identities: []IdentityRequest{
		{Name: "alice", From: "e1", Take: []string{"cookie.session"}},
		{Name: "bob", From: "e2", Take: []string{"set-cookie.session"}},
	}})
	mustReplay(t, s, ReplayRequest{ID: "e1", As: []string{"bob", Anonymous}}) // e4, e5
	excluded := []string{"127.0.0.1"}
	configure(t, s, ConfigureRequest{Excluded: &excluded})
	s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", As: []string{"bob"}}) // e6 is refused
	configure(t, s, ConfigureRequest{Excluded: &[]string{}})
	mustReplay(t, s, ReplayRequest{ID: "e2", As: []string{"bob"}}) // e7

	yes, no := true, false
	for _, test := range []struct {
		r    SearchRequest
		want string
	}{
		{SearchRequest{As: "alice"}, "e1"},
		{SearchRequest{As: "bob"}, "e7 e6 e4"},
		{SearchRequest{As: Anonymous}, "e5 e2"},
		{SearchRequest{As: "undeclared"}, "e3"},
		{SearchRequest{As: "bob", NotSent: &yes}, "e6"},
		{SearchRequest{As: "bob", NotSent: &no, Path: "orders"}, "e4"},
		{SearchRequest{As: "bob", Route: "e1"}, "e4"},
		{SearchRequest{As: "alice", Route: "e2"}, ""},
		{SearchRequest{As: "bob", Text: "/login"}, "e7"},
		{SearchRequest{As: "bob", Before: "e6"}, "e4"},
	} {
		for _, actor := range []string{Owner, agent} {
			found, err := s.Search(t.Context(), actor, test.r)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, e := range found.Exchanges {
				ids = append(ids, e.ID)
			}
			if got := strings.Join(ids, " "); got != test.want {
				t.Errorf("%s, %+v: got %q, not %q", actor, test.r, got, test.want)
			}
		}
	}
	if found, err := s.Search(t.Context(), agent, SearchRequest{As: "bob", Limit: 2}); err != nil || len(found.Exchanges) != 2 || found.Before != "e6" {
		t.Errorf("got %+v, %v", found, err)
	}
	if _, err := s.Search(t.Context(), agent, SearchRequest{As: "carol"}); kindOf(err) != KindInvalid || !strings.Contains(err.Error(), `"carol"`) {
		t.Errorf("got %v", err)
	}

	// Who made a request follows what is declared.
	mustConfigure(t, s, ConfigureRequest{Identities: []IdentityRequest{{Name: "carol", From: "e3", Take: []string{"cookie.session"}}}})
	if got := search(t, s, SearchRequest{As: "carol"}); got != "e3" {
		t.Errorf("carol made %s", got)
	}
	if got := search(t, s, SearchRequest{As: "undeclared"}); got != "" {
		t.Errorf("nobody declares %s", got)
	}
}

// An account may have made most of a long history, which is then looked at in parts.
func TestSearchByIdentityReadsParts(t *testing.T) {
	s := newTest(t)
	l := newLab(t, response("", "ok"))
	mustSend(t, s, rawRequest(l.Target, "GET /orders/first HTTP/1.1\r\nHost: a\r\n\r\n"))
	var all strings.Builder
	const count = 2*searchPart + 10
	for i := range count {
		fmt.Fprintf(&all, "GET /orders/%d HTTP/1.1\r\nHost: a\r\n\r\n", i)
	}
	sent := rawRequest(l.Target, all.String())
	sent.TimeoutMS = 300
	mustSend(t, s, sent)
	for _, r := range []SearchRequest{{As: Anonymous, Path: "first"}, {As: Anonymous, Text: "/orders/first"}} {
		if got := search(t, s, r); got != "e1" {
			t.Errorf("%+v: got %q", r, got)
		}
	}
	seen, before := 0, ""
	for {
		found, err := s.Search(t.Context(), agent, SearchRequest{As: Anonymous, Limit: searchPart - 1, Before: before})
		if err != nil {
			t.Fatal(err)
		}
		seen += len(found.Exchanges)
		if before = found.Before; before == "" {
			break
		}
	}
	if seen != count+1 {
		t.Errorf("%d exchanges were read, not %d", seen, count+1)
	}
}

// A request that did not leave tries nothing. Nor does one that a conversion rewrote.
func TestSitemapCountsWhatLeft(t *testing.T) {
	s := newTest(t)
	_, request := newShop(t)
	r := request("/echo", "Content-Type: application/x-www-form-urlencoded")
	body := NewBytes([]byte("name=bob&role=user"))
	r.Method, r.Body = "POST", &body
	mustSend(t, s, r)
	mustReplay(t, s, ReplayRequest{ID: "e1", Edits: edits(t, `{"op":"convert","to":"json"}`)})
	excluded := []string{"127.0.0.1"}
	configure(t, s, ConfigureRequest{Excluded: &excluded})
	s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", Edits: edits(t, `{"op":"set","part":"form","name":"role","value":"admin"}`)})
	configure(t, s, ConfigureRequest{Excluded: &[]string{}})
	nowhere := Target{Scheme: "http", Host: "127.0.0.1", Port: 2}
	s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", Target: &nowhere, Edits: edits(t, `{"op":"set","part":"form","name":"role","value":"admin"}`)})
	m := mustMap(t, s, Owner, SitemapRequest{})
	compareText(t, "the map", routesOf(m), "e1 POST /echo | anonymous:[200] | never [] | 1 replays | form name=0 form role=0 json name=0 json role=0\n")
	if m.NotSent != 2 {
		t.Errorf("%d did not leave", m.NotSent)
	}
	if _, err := s.Sitemap(t.Context(), Owner, SitemapRequest{ID: "e3"}); err == nil || !strings.Contains(err.Error(), "did not leave") {
		t.Errorf("got %v", err)
	}
}

// The corrections are of the project: they stay after a restart, in a copy, and with new
// traffic.
func TestSitemapCorrections(t *testing.T) {
	s := newTest(t)
	_, request := newShop(t)
	for _, path := range []string{"/pages/about", "/pages/contact", "/users/1", "/users/2"} {
		mustSend(t, s, request(path))
	}
	paths := func(s *Service) string {
		var all []string
		for _, r := range mustMap(t, s, Owner, SitemapRequest{}).Routes {
			all = append(all, r.Path)
		}
		return strings.Join(all, " ")
	}
	expect := func(s *Service, want string) {
		t.Helper()
		if got := paths(s); got != want {
			t.Errorf("got %s and not %s", got, want)
		}
	}
	m := mustMap(t, s, agent, SitemapRequest{Merge: []string{"e1", "e2"}})
	if m.Route == nil || m.Route.Path != "/pages/{slug}" || !m.Route.Corrected || m.Route.Exchanges != 2 {
		t.Fatalf("got %+v", m.Route)
	}
	if m := mustMap(t, s, Owner, SitemapRequest{Split: "e4"}); m.Route.Path != "/users/2" {
		t.Errorf("got %+v", m.Route)
	}
	expect(s, "/pages/{slug} /users/2 /users/{id}")
	mustSend(t, s, request("/pages/new"))
	mustSend(t, s, request("/users/3"))
	expect(s, "/pages/{slug} /users/2 /users/{id}")

	c, err := s.Configure(t.Context(), Owner, ConfigureRequest{History: true})
	if err != nil {
		t.Fatal(err)
	}
	if last := c.Changes[1]; last.Name != "route 1" || last.Actor != agent || !strings.Contains(string(last.Value), `"/pages/{slug}"`) {
		t.Errorf("got %+v", last)
	}

	// A copy next to the projects is one of them.
	if _, err := s.Export(t.Context(), Owner, filepath.Join(s.projectsDir(), "copy.db")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open("copy", MustExist); err != nil {
		t.Fatal(err)
	}
	expect(s, "/pages/{slug} /users/2 /users/{id}")
	if _, err := s.Open("other", MayCreate); err != nil {
		t.Fatal(err)
	}
	expect(s, "")
	if _, err := s.Open("test", MustExist); err != nil {
		t.Fatal(err)
	}
	expect(s, "/pages/{slug} /users/2 /users/{id}")

	mustMap(t, s, Owner, SitemapRequest{Split: "e3", All: true})
	expect(s, "/pages/{slug} /users/1 /users/2 /users/3")
	mustMap(t, s, Owner, SitemapRequest{Undo: "e1"})
	mustMap(t, s, Owner, SitemapRequest{Undo: "e3"})
	expect(s, "/pages/about /pages/contact /pages/new /users/{id}")
	for _, wrong := range []SitemapRequest{
		{Undo: "e1"}, {Split: "e1"}, {Merge: []string{"e1"}}, {Merge: []string{"e3", "e4"}}, {Merge: []string{"e1", "e2"}, Split: "e1"},
		{All: true}, {Split: "e99"}, {ID: "e1", Host: "a"}, {As: "nobody"}, {NotTried: "all"}, {From: -1}, {Limit: 5000},
	} {
		if _, err := s.Sitemap(t.Context(), Owner, wrong); kindOf(err) != KindInvalid && kindOf(err) != KindNotFound {
			t.Errorf("%+v: got %v", wrong, err)
		}
	}
}

func TestSitemapIsCut(t *testing.T) {
	s := newTest(t)
	_, request := newShop(t)
	for i := range 45 {
		mustSend(t, s, request(fmt.Sprintf("/section-%d/%d?%s=1", i, i, strings.Repeat("name", 30))))
	}
	seen := 0
	for from, pages := 0, 0; ; pages++ {
		m := mustMap(t, s, agent, SitemapRequest{From: from})
		if m.Count != 45 || m.Coverage.Routes != 45 || pages > 5 {
			t.Fatalf("got %+v", m)
		}
		seen += len(m.Routes)
		if from = m.Next; from == 0 {
			break
		}
		if from != seen || len(m.Routes) > 30 {
			t.Fatalf("read on from %d after %d", from, seen)
		}
	}
	if seen != 45 {
		t.Errorf("%d routes", seen)
	}
	if m := mustMap(t, s, agent, SitemapRequest{Limit: 45}); len(m.Routes) != 45 || m.Next != 0 {
		t.Errorf("%d routes", len(m.Routes))
	}
}

// A secret in a path is hidden in the route too, even when a slash cuts it. So is one in the
// name of a parameter, even when an ampersand does.
func TestSitemapHidesSecrets(t *testing.T) {
	s := newTest(t)
	const slashed, pair, plain = "s3cret/of-alice/778899", "amper&sand-1234567", "simple-secret-abcdef"
	_, request := newShop(t)
	mustSend(t, s, request("/echo", "Cookie: slashed="+slashed+"; pair="+pair+"; plain="+plain))
	for _, path := range []string{
		"/reset/" + slashed + "/end", "/download/" + plain, "/q?" + pair + "=1", "/q?" + plain + "=" + plain, "/q?a=" + url.QueryEscape(slashed),
	} {
		mustSend(t, s, request(path))
	}
	mustReplay(t, s, ReplayRequest{ID: "e4", Edits: edits(t, `{"op":"add","part":"query","name":"b","value":"1"}`)})
	mustMap(t, s, Owner, SitemapRequest{Split: "e2"}) // so that a correction has it
	pieces := []string{"s3cret", "of-alice", "778899", "amper", "sand-1234567", "simple-secret"}
	check := func(what string, answer any, err error) {
		t.Helper()
		text, failed := json.Marshal(answer)
		if failed != nil {
			t.Fatal(failed)
		}
		for _, piece := range pieces {
			if strings.Contains(string(text), piece) || err != nil && strings.Contains(err.Error(), piece) {
				t.Errorf("%s: the answer has %q: %s %v", what, piece, text, err)
			}
		}
	}
	m, err := s.Sitemap(t.Context(), agent, SitemapRequest{})
	check("the list", m, err)
	if got := routesOf(m); !strings.Contains(got, "/download/[secret:cookie.plain]") || !strings.Contains(got, hiddenName) {
		t.Errorf("got %s", got)
	}
	for i := range 7 {
		one, err := s.Sitemap(t.Context(), agent, SitemapRequest{ID: fmt.Sprintf("e%d", i+1)})
		check(fmt.Sprintf("e%d", i+1), one, err)
	}
	// A filter does not tell whether a guess is right.
	for _, guess := range []string{"s3cret", "of-alice", plain} {
		if m := mustMap(t, s, agent, SitemapRequest{Path: guess}); m.Count != 0 || m.Coverage.Routes != 0 {
			t.Errorf("%s was found", guess)
		}
		if m := mustMap(t, s, Owner, SitemapRequest{Path: guess}); m.Count == 0 {
			t.Errorf("the owner does not find %s", guess)
		}
	}
	c, err := s.Configure(t.Context(), agent, ConfigureRequest{History: true})
	check("the changes", c, err)
	file := exported(t, s, agent)
	for _, piece := range pieces {
		if strings.Contains(file, piece) {
			t.Errorf("the copy of the agent has %q", piece)
		}
	}
}

func TestSitemapFollowsTraffic(t *testing.T) {
	s := newTest(t)
	_, request := newShop(t)
	mustSend(t, s, request("/orders/7"))
	first := mustMap(t, s, Owner, SitemapRequest{})
	mustSend(t, s, request("/orders/8"))
	if n := mustMap(t, s, Owner, SitemapRequest{}).Routes[0].Exchanges; n != 2 || first.Routes[0].Exchanges != 1 {
		t.Errorf("%d exchanges", n)
	}
	if _, err := s.Rebuild(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := mustMap(t, s, Owner, SitemapRequest{}).Routes[0].Exchanges; n != 2 {
		t.Errorf("%d exchanges", n)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Sitemap(canceled, Owner, SitemapRequest{}); err == nil {
		t.Error("a caller that left got an answer")
	}
}

// A project of the version before opens, and its history has its routes. What a replay was
// asked as is not known there: the values that it sent say it.
func TestSitemapOfAnOlderProject(t *testing.T) {
	s := newTest(t)
	_, request := newShop(t)
	mustSend(t, s, request("/orders/7", "Cookie: session="+aliceSession))
	mustConfigure(t, s, ConfigureRequest{Identities: []IdentityRequest{{Name: "alice", From: "e1", Take: []string{"cookie.session"}}}})
	mustReplay(t, s, ReplayRequest{ID: "e1", As: []string{Anonymous}})
	before := routesOf(mustMap(t, s, Owner, SitemapRequest{}))
	path := s.project.store.Path()
	if _, err := s.Open("other", MayCreate); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fmt.Sprintf("ALTER TABLE sequence DROP COLUMN sent_as; PRAGMA user_version = %d", version-1)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open("test", MustExist); err != nil {
		t.Fatal(err)
	}
	compareText(t, "the older project", routesOf(mustMap(t, s, Owner, SitemapRequest{})), before)
	mustReplay(t, s, ReplayRequest{ID: "e1", As: []string{Anonymous}})
}

// One request may have hundreds of parameters with long names.
func TestSitemapStaysShort(t *testing.T) {
	s := newTest(t)
	_, request := newShop(t)
	for i := range 30 {
		var names []string
		for j := range 200 {
			names = append(names, fmt.Sprintf("a-rather-long-name-of-a-parameter-%d-%d=1", i, j))
		}
		mustSend(t, s, request(fmt.Sprintf("/section-%d?%s", i, strings.Join(names, "&"))))
	}
	size := func(m *Sitemap) (n int) {
		for i := range m.Routes {
			n += m.Routes[i].size()
		}
		return n
	}
	m := mustMap(t, s, agent, SitemapRequest{})
	if n := size(m); n > routesBudget+1000 || m.Next == 0 || m.Routes[0].ParameterCount != 200 || len(m.Routes[0].Parameters) != routeParameters {
		t.Errorf("%d routes, %d bytes, next %d", len(m.Routes), n, m.Next)
	}
	if r := mustMap(t, s, agent, SitemapRequest{ID: "e1"}).Route; len(r.Parameters) != detailParameters {
		t.Errorf("%d parameters", len(r.Parameters))
	}
	if r := mustMap(t, s, agent, SitemapRequest{ID: "e1", Limit: 500}).Route; len(r.Parameters) != 200 {
		t.Errorf("%d parameters", len(r.Parameters))
	}
}
