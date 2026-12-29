package text

import (
	"strings"
	"testing"

	"github.com/JoshuaMart/voight/internal/service"
)

func TestSitemapText(t *testing.T) {
	route := service.Route{
		Example: "e4", Scheme: "https", Host: "lab.test", Port: 443, Method: "GET", Path: "/a/{id}\n", Exchanges: 3, Replays: 1,
		Called: []service.Called{{As: "bob", Statuses: map[int]int{200: 2, 0: 1}}}, NotCalled: []string{"alice", "anonymous"},
		Parameters: []service.Parameter{{Part: "query", Name: "q\x1b"}, {Part: "path", Name: "{id}", Tried: 1, As: map[string]int{"bob": 1}}}, ParameterCount: 9, NotTried: 4,
	}
	got := Sitemap(&service.Sitemap{Routes: []service.Route{route}, Count: 5, From: 1, Next: 2, NotSent: 1})
	want := `0 routes, 0 not replayed; 0 parameters, 0 not tried; 0 routes that an identity never called
e4  GET https://lab.test/a/{id}\n  bob 1 x no response, 2 x 200  never as alice, anonymous  1 replay  not tried: query q\x1b, 3 more  tried: path {id}, 4 more
cut: 3 of 5 routes left, read on with the same filters and --from 2
not counted: 1 request that did not leave
`
	if got != want {
		t.Errorf("got\n%s", got)
	}
	probed := service.Route{Example: "e9", Scheme: "https", Host: "lab.test", Port: 443, Method: "PUT", Path: "/a", Probed: true,
		Called: []service.Called{{As: "bob", Statuses: map[int]int{405: 1}}}, Parameters: []service.Parameter{{Part: "query", Name: "q"}}, ParameterCount: 1, NotTried: 1}
	for name, test := range map[string]struct {
		answer service.Sitemap
		want   string
	}{
		"apart":        {service.Sitemap{Coverage: service.Coverage{Probed: 2}}, "no route matches\nset apart: 2 that only tries made up, all answered 404, 405, or a page that says so. List them with: sitemap --probed\n"},
		"past the end": {service.Sitemap{Count: 3, From: 5}, "3 routes match, none from 5\n"},
		"listed":       {service.Sitemap{Routes: []service.Route{probed}, Count: 1, Coverage: service.Coverage{Probed: 1}}, "e9  PUT https://lab.test/a  bob 1 x 405\n"},
	} {
		if _, got, _ := strings.Cut(Sitemap(&test.answer), "\n"); got != test.want {
			t.Errorf("%s: got\n%s", name, got)
		}
	}
	if got := Sitemap(&service.Sitemap{Route: &probed}); !strings.Contains(got, "set apart: only tries made it up") || strings.Contains(got, "NOT") {
		t.Errorf("got\n%s", got)
	}
	route.Methods = []service.MethodSeen{{Method: "PUT", Example: "e9", Probed: true}, {Method: "POST", Example: "e5"}}
	route.Replayed = []service.Replayed{{Actor: "agent:a", Count: 3, Same: 1, Changed: []service.Changed{{Part: "path", Name: "{id}", Count: 2}, {Part: "body", Count: 1}}}}
	route.Written = []service.Written{{Actor: "owner", Count: 1}}
	route.Corrected, route.Formats, route.Types, route.Parameters[1].Added = true, []string{"form"}, []string{"json", "x\n"}, true
	got = Sitemap(&service.Sitemap{Route: &route, As: "bob"})
	for _, line := range []string{
		"never called as: alice, anonymous", "other method: PUT  e9  only tries, nothing there\n", "other method: POST  e5\n", `query q\x1b: NOT TRIED as bob`, "path {id}: tried by 1 replay as bob  (bob 1)  only replays have it", "3 exchanges  path corrected by hand", "bodies sent: form", `answers: json, x\n`, "its exchanges: search --route e4", "cut: 7 more parameters",
		"replayed by agent:a: 3 times, changed path {id} (2), body, 1 with no other value", "owner wrote 1 request to it",
	} {
		if !strings.Contains(got, line) {
			t.Errorf("no %q in\n%s", line, got)
		}
	}
	got = Sitemap(&service.Sitemap{Route: &service.Route{Example: "e1", Method: "GET", Scheme: "http", Host: "a", Port: 80, Path: "/", Exchanges: 1}, As: "bob"})
	if want := "GET http://a/  1 exchange\nno parameter\nNOT REPLAYED as bob\nits exchanges: search --route e1\n"; got != want {
		t.Errorf("got\n%s", got)
	}
}

// How a parameter was tried is said, as far as it is known for one identity.
func TestTries(t *testing.T) {
	for _, test := range []struct {
		tried, sent int
		as, want    string
	}{{1, 0, "", "1 replay"}, {3, 3, "", "3 sends"}, {3, 1, "", "2 replays and 1 send"}, {2, 1, "bob", "2 requests"}} {
		if got := tries(&service.Parameter{Tried: test.tried, Sent: test.sent}, test.as); got != test.want {
			t.Errorf("%+v: got %q", test, got)
		}
	}
}
