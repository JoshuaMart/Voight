package text

import (
	"regexp"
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
		"elsewhere":    {service.Sitemap{Count: 1, Coverage: service.Coverage{Routes: 1, Elsewhere: 1}, Routes: []service.Route{{Example: "e1", Scheme: "http", Host: "a", Port: 80, Method: "GET", Path: "/x", Leads: "b"}}}, "1 of them only redirect to another host: a login, or a site that moved\ne1  GET http://a/x    always redirects to b  NOT REPLAYED\n"},
		"apart":        {service.Sitemap{Coverage: service.Coverage{Probed: 2}}, "no route matches\nset apart: 2 requested only by hand or by a replay, all answered 404, 405, or a page that says so. List them with: sitemap --probed\n"},
		"past the end": {service.Sitemap{Count: 3, From: 5}, "3 routes match, none from 5\n"},
		"listed":       {service.Sitemap{Routes: []service.Route{probed}, Count: 1, Coverage: service.Coverage{Probed: 1}}, "e9  PUT https://lab.test/a  bob 1 x 405\n"},
	} {
		if _, got, _ := strings.Cut(Sitemap(&test.answer), "\n"); got != test.want {
			t.Errorf("%s: got\n%s", name, got)
		}
	}
	if got := Sitemap(&service.Sitemap{Route: &probed}); !strings.Contains(got, "set apart: requested only by hand or by a replay") || strings.Contains(got, "NOT") {
		t.Errorf("got\n%s", got)
	}
	empty := service.Route{Example: "e1", Method: "GET", Scheme: "http", Host: "a", Port: 80, Path: "/x", Empty: true}
	if got := routeLine(&empty); got != "e1  GET http://a/x    EMPTY, maybe not there  NOT REPLAYED" {
		t.Errorf("got %q", got)
	}
	if got := Sitemap(&service.Sitemap{Route: &empty}); !strings.Contains(got, "Send a made-up name beside it to know\n") {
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

// What nobody requested comes by kind, with who names it. A line of the target stays one.
func TestNamedText(t *testing.T) {
	link := func(address string) service.Link { return service.Link{Address: address} }
	form := link("http://a/send")
	form.Method = "POST"
	gone := link("http://a/old")
	gone.Exchange, gone.Gone = "e9", true
	alike := link("http://a/u/1")
	alike.Alike, alike.Path = 3, "/u/{id}"
	inner := link("http://localhost:1/x")
	inner.Inner = true
	n := &service.Named{
		Pages: 2, Scripts: 1, Files: 6, Count: map[string]int{"form": 1, "program": 2, "gone": 1, "files": 3}, Next: 6, Assets: 4, Outside: 1,
		Elsewhere: []service.OutsideHost{{Host: "b", Count: 2}}, MoreElsewhere: 7, Others: []service.NamedAddress{{Kind: "program", Link: alike, By: "e4"}}, MoreOthers: 3,
		Shown: []service.NamedAddress{
			{Kind: "form", Link: form, By: "e1", Fields: []string{"mail", "a\nb"}}, {Kind: "program", Link: alike, By: "e1"}, {Kind: "program", Link: inner, By: "e1"}, {Kind: "gone", Link: gone, By: "e2"},
			{Kind: "files", Link: link("http://a/d/x.eps"), By: "e2", Files: 5, Folder: "/d/", Extension: ".eps"}, {Kind: "files", Link: link("http://a/about"), By: "e2", Files: 1, Folder: "/"},
		},
	}
	got := regexp.MustCompile("(?m)^--- .*\n").ReplaceAllString(Sitemap(&service.Sitemap{Named: n}), "")
	want := `read again: 2 pages and 1 script, nothing sent
forms that nobody sent (1):
NEVER  POST http://a/send  with mail, a\nb  named by e1
addresses with a query, or of a program, that nobody requested (2):
NEVER  http://a/u/1  and 3 more like /u/{id}  named by e1
NEVER  http://localhost:1/x  inner address, its path looked for on the host of the page  named by e1
named, and not there: a program may have been (1):
e9 NOT THERE  http://a/old  named by e2
other addresses that nobody requested, by folder (6 in 3 lines):
5 .eps in /d/, such as http://a/d/x.eps  named by e2
http://a/about  named by e2
cut: 1 of 7 lines left, read on with the same filters and --from 6
other hosts in scope that they name, not listed:
b (2), 7 more
programs of these other hosts, which this one may have too:
NEVER  http://a/u/1  and 3 more like /u/{id}  named by e4
3 more of them: the links of the exchange that names one list them
not listed: 4 images, styles or fonts, 1 host out of scope
`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	for _, test := range []struct {
		n    service.Named
		want string
	}{
		{service.Named{}, "no page of these hosts is in the history: request one first\n"},
		{service.Named{Pages: 1, Unread: 3}, "Give a host to read fewer\nall that they name was requested\n"},
		{service.Named{Pages: 1, From: 9, Count: map[string]int{"text": 2}}, "2 lines match, none from 9\n"},
	} {
		if got := Sitemap(&service.Sitemap{Named: &test.n}); !strings.HasSuffix(got, test.want) {
			t.Errorf("got %s, want %s", got, test.want)
		}
	}
}
