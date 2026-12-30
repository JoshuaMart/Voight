package service

import (
	"crypto/rand"
	"encoding/json/jsontext"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/hookd/hookdtest"
)

// A program is a page with parameters, as an old one checks them.
func newProgram(t *testing.T) (url string, asked func() string) {
	t.Helper()
	var mu sync.Mutex
	var all []string
	visits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		all = append(all, r.URL.RawQuery)
		visits++
		visit := visits
		mu.Unlock()
		q := r.URL.Query()
		filler := strings.Repeat("a line of the page\n", 40)
		switch month := q.Get("month"); month {
		case "12", "12zq":
		case "99":
			w.WriteHeader(http.StatusInternalServerError)
			return
		case "busy":
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case "cut":
			panic(http.ErrAbortHandler)
		case "slow":
			time.Sleep(1100 * time.Millisecond)
		case "away":
			w.Header().Set("Location", "/login")
			w.WriteHeader(http.StatusFound)
			return
		case "split":
			w.Header().Set("X-Injected", "1")
		default:
			fmt.Fprintf(w, "Bad month %s, not 1 to 12", html.EscapeString(month))
			return
		}
		if q.Has("changing") {
			fmt.Fprintf(w, "visit %d\n", visit)
		}
		if cookie, err := r.Cookie("session"); err == nil {
			fmt.Fprintf(w, "session %s\n", cookie.Value)
		}
		fmt.Fprintf(w, "%s<input name=site value=%s>\n%s", filler, q.Get("site"), filler)
	}))
	server.Config.ErrorLog = nil
	t.Cleanup(server.Close)
	return server.URL, func() string {
		mu.Lock()
		defer mu.Unlock()
		out := strings.Join(all, " ")
		all = nil
		return out
	}
}

func values(part, name string, all ...string) Try {
	t := Try{Part: part, Name: name}
	for _, value := range all {
		text, _ := jsontext.AppendQuote(nil, value)
		t.Values = append(t.Values, text)
	}
	return t
}

// groupsOf writes the groups in short: the status, then the values, with * for one that
// the answer shows, ~ for one that it may show by chance, and ! for a slow one.
func groupsOf(t *Tries) string {
	var all []string
	for _, g := range t.Groups {
		text := fmt.Sprint(g.First.Status)
		if g.Same {
			text = "same"
		}
		for _, one := range g.Tries {
			text += " " + one.Value
			if len(one.Shown) > 0 && strings.HasSuffix(one.Shown[len(one.Shown)-1], byChance) {
				text += "~"
			} else if len(one.Shown) > 0 {
				text += "*"
			}
			if one.Slow {
				text += "!"
			}
		}
		all = append(all, text)
	}
	return strings.Join(all, " | ")
}

// Each value leaves alone, in the order given, and the answers alike come together.
func TestTries(t *testing.T) {
	s := newTest(t)
	url, asked := newProgram(t)
	mustSend(t, s, SendRequest{URL: url + "/?month=12&site=GSFC"})
	asked()
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Tries: []Try{
		values("query", "month", "{}zq", "13", "14", "99", "slow", "away", "split"), values("query", "site", "{}zq", "<b>", ".."),
	}})
	if got, want := asked(), "month=12&site=GSFC month=12zq&site=GSFC month=13&site=GSFC month=14&site=GSFC month=99&site=GSFC month=slow&site=GSFC month=away&site=GSFC month=split&site=GSFC month=12&site=GSFCzq month=12&site=%3Cb%3E month=12&site=.."; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	found := r.Tries
	if got, want := groupsOf(found), "same month={}zq month=slow! site={}zq* site=<b>* site=..* | 200 month=13~ month=14* | 500 month=99 | 302 month=away | 200 month=split"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if found.Total != 10 || found.Sent != 10 || found.Next != nil || found.Stopped != "" || r.Sequence != nil || found.Reference.Exchanges[0].ID != "e2" {
		t.Errorf("got %+v", found)
	}
	if g := found.Groups[1]; g.Body == nil || !strings.HasPrefix(*g.Body.Content.Text, "Bad month 13") {
		t.Errorf("the refusal is not shown: %+v", g)
	}
	if g := found.Groups[3]; fmt.Sprint(g.Headers) != "[{location /login}]" {
		t.Errorf("got %+v", g)
	}
	if g := found.Groups[4]; fmt.Sprint(g.Headers) != "[{x-injected 1}]" || g.Body != nil {
		t.Errorf("got %+v", g)
	}
	// They are replays like any other: the map counts them.
	m, err := s.Sitemap(t.Context(), agent, SitemapRequest{ID: "e1"})
	if err != nil || m.Route == nil || m.Route.Replays != 11 {
		t.Fatalf("got %+v, %v", m, err)
	}
}

// A series ends at the first sign of trouble, says where, and goes on from there.
func TestTriesEnd(t *testing.T) {
	s := newTest(t)
	url, asked := newProgram(t)
	mustSend(t, s, SendRequest{URL: url + "/?month=12&site=a"})
	try := []Try{values("query", "month", "13", "cut", "99", "busy", "13")}
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Tries: try})
	if got := r.Tries; got.Sent != 2 || got.Next == nil || *got.Next != 2 || got.Stopped != "try 1 (month=cut) got no answer, as e4" {
		t.Errorf("got %+v", got)
	}
	r = mustReplay(t, s, ReplayRequest{ID: "e1", Tries: try, From: 2})
	if got := r.Tries; got.Sent != 2 || got.Next == nil || *got.Next != 4 || got.Stopped != "try 3 (month=busy) got 503, as e7" {
		t.Errorf("got %+v", got)
	}
	asked()
	r = mustReplay(t, s, ReplayRequest{ID: "e1", Tries: try, KeepGoing: true})
	if got := groupsOf(r.Tries); got != "same | 200 month=13~ month=13~ | 0 month=cut | 500 month=99 | 503 month=busy" || r.Tries.Next != nil {
		t.Errorf("got %s", got)
	}
	// The host that the project stops ends it, whatever the caller said.
	configure(t, s, ConfigureRequest{StopAfter: new(1)})
	r = mustReplay(t, s, ReplayRequest{ID: "e1", Tries: try, KeepGoing: true})
	if got := r.Tries; got.Sent != 2 || !strings.Contains(got.Stopped, "configure --stop-after 1") {
		t.Errorf("got %+v", got)
	}
	configure(t, s, ConfigureRequest{StopAfter: new(0)})

	// Neither the time nor the number of a call is a reason to lose the rest.
	defer func(usual time.Duration) { callTime = usual }(callTime)
	callTime = 0
	for i := range 2 { // each call goes on, however slow the host is
		r = mustReplay(t, s, ReplayRequest{ID: "e1", Tries: []Try{values("query", "month", "13", "14", "15")}, From: i})
		if got := r.Tries; got.Sent != 1 || got.Next == nil || *got.Next != i+1 || got.Stopped != "" {
			t.Errorf("got %+v", got)
		}
	}
	callTime = 5 * time.Minute
	many := values("query", "month")
	for i := range maxTries + 5 {
		many.Values = append(many.Values, jsontext.Value(fmt.Sprintf(`"m%d"`, i)))
	}
	r = mustReplay(t, s, ReplayRequest{ID: "e1", Tries: []Try{many}})
	if got := r.Tries; got.Sent != maxTries || *got.Next != maxTries || len(got.Groups) != 2 {
		t.Errorf("got %d sent, %d groups", got.Sent, len(got.Groups))
	}
	r = mustReplay(t, s, ReplayRequest{ID: "e1", Tries: []Try{many}, From: maxTries})
	if got := r.Tries; got.Sent != 5 || got.Next != nil {
		t.Errorf("got %+v", got)
	}
}

// Nothing leaves when one of the values has no place.
func TestTriesErrors(t *testing.T) {
	s := newTest(t)
	url, asked := newProgram(t)
	mustSend(t, s, SendRequest{URL: url + "/?month=12"})
	asked()
	raw := NewBytes([]byte("GET / HTTP/1.1\r\n\r\n"))
	good := []Try{values("query", "month", "1")}
	for _, test := range []struct {
		request ReplayRequest
		want    string
	}{
		{ReplayRequest{Tries: []Try{values("query", "month", "1"), values("query", "day", "1")}}, "nothing was sent, try 1 (day=1)"},
		{ReplayRequest{Tries: []Try{values("query", "month")}}, "try 1 has no values"},
		{ReplayRequest{Tries: good, From: 1}, "from goes from 0 to 0"},
		{ReplayRequest{Tries: good, From: -1}, "0 or after"},
		{ReplayRequest{From: 1}, `go with "tries"`},
		{ReplayRequest{Against: "e1"}, `go with "tries"`},
		{ReplayRequest{Tries: good, Against: "e1", Noise: true}, "give one"},
		{ReplayRequest{Tries: good, Against: "x"}, "x"},
		{ReplayRequest{Tries: good, As: []string{"bob", "anonymous"}}, "one identity"},
		{ReplayRequest{Tries: good, Raw: &raw}, "raw bytes"},
		{ReplayRequest{Tries: good, Responses: 2}, "one response"},
	} {
		test.request.ID = "e1"
		if _, err := s.Replay(t.Context(), agent, test.request); kindOf(err) != KindInvalid || !strings.Contains(err.Error(), test.want) {
			t.Errorf("got %v, not %q", err, test.want)
		}
	}
	if got := asked(); got != "" {
		t.Errorf("%s left", got)
	}
	configure(t, s, ConfigureRequest{Allowed: &[]string{"lab.test"}})
	if _, err := s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", Tries: good}); kindOf(err) != KindNotSent {
		t.Errorf("got %v", err)
	}
}

// What changes at each send does not make a group of each try, once it is known.
func TestTriesWithNoise(t *testing.T) {
	s := newTest(t)
	url, _ := newProgram(t)
	mustSend(t, s, SendRequest{URL: url + "/?month=12&site=a&changing=1"})
	try := []Try{values("query", "changing", "2", "3"), values("query", "month", "13")}
	if got := groupsOf(mustReplay(t, s, ReplayRequest{ID: "e1", Tries: try, Noise: true}).Tries); got != "same changing=2 changing=3 | 200 month=13~" {
		t.Errorf("got %s", got)
	}
}

// A number that is not the one of the original does not make a group of each try. Anything
// else that changed since is shown, and never left out.
func TestTriesKnowTheOriginal(t *testing.T) {
	s := newTest(t)
	visits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visits++
		w.Header().Set("Content-Type", "text/html")
		q := r.URL.Query().Get("q")
		state := "closed"
		if visits == 1 || q == "open" {
			state = "open"
		}
		role := "user"
		if q == "admin" {
			role = "admin"
		}
		fmt.Fprintf(w, "<p>visit %d</p>\n<p>level %s 1</p>\n<i title=%q>x</i>\n", visits, role, q)
		if r.URL.Path == "/door" {
			fmt.Fprintf(w, "<p>the door is %s</p>\n", state)
		}
		if r.URL.Path == "/form" {
			fmt.Fprintf(w, "<input name=csrf value=%x>\n", visits*7919+1000003)
		}
	}))
	t.Cleanup(server.Close)
	series := func(path string) *Tries {
		visits = 0
		id := mustSend(t, s, SendRequest{URL: server.URL + path + "?q=first"}).Exchanges[0].ID
		return mustReplay(t, s, ReplayRequest{ID: id, Tries: []Try{values("query", "q", "second", "third", "admin", "open")}}).Tries
	}
	for path, want := range map[string]string{
		"/":     "same q=second* q=third* q=open* | 200 q=admin* [line 1] false",
		"/door": "same q=second* q=third* | 200 q=admin* | 200 q=open* [line 1] true",
		"/form": "same | 200 q=second* | 200 q=third* | 200 q=admin* | 200 q=open* [] true",
	} {
		found := series(path)
		if got := fmt.Sprintf("%s %v %v", groupsOf(found), found.Varying, found.Unsure); got != want {
			t.Errorf("%s:\ngot  %s\nwant %s", path, got, want)
		}
	}
}

// What left is told when {} stood for a part of it, unless a secret may be there. An answer
// that only shows the value is not said to be the same.
func TestTriesSayWhatLeft(t *testing.T) {
	s := newTest(t)
	url, _ := newProgram(t)
	const secret = "k3v9x2q8w7r5t1y6"
	mustSend(t, s, SendRequest{URL: url + "/?month=12&site=G%2f&copy=" + secret, Headers: []Field{{"X-Role", "user"}, {"Cookie", "session=" + secret}}})
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Tries: []Try{
		values("query", "site", "a{}zq", "b"), values("query", "month", "12"), values("header", "X-Role", "{}zq"), values("query", "copy", "{}zq"),
	}})
	var all []string
	for _, one := range r.Tries.Groups[0].Tries {
		all = append(all, fmt.Sprintf("%s|%s|%v", one.Value, one.Sent, one.Echoed))
	}
	if got, want := strings.Join(all, " "), "site=a{}zq|aG%2fzq|true site=b||true month=12||false header X-Role={}zq||false copy={}zq||false"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if text := fmt.Sprintf("%+v", *r.Tries); strings.Contains(text, secret) {
		t.Errorf("the secret is there: %s", text)
	}
	found, err := s.Search(t.Context(), agent, SearchRequest{})
	if err != nil || found.Exchanges[0].BasePath != "/?month=12&site=G%2f&copy=[secret:cookie.session]" || found.Exchanges[5].BasePath != "" {
		t.Errorf("got %+v, %v", found, err)
	}
	r = mustReplay(t, s, ReplayRequest{ID: "e1", Literal: true, Tries: []Try{values("query", "site", "{}")}})
	if one := r.Tries.Groups[0].Tries[0]; one.Sent != "" {
		t.Errorf("a literal {} is told as %q", one.Sent)
	}
}

// The line of a replay tells what it changed where its address does not.
func TestReplaysSayWhatChanged(t *testing.T) {
	s := newTest(t)
	url, _ := newProgram(t)
	const secret = "k3v9x2q8w7r5t1y6"
	mustSend(t, s, SendRequest{URL: url + "/?month=12", Method: "POST", Headers: []Field{{"Content-Type", "application/x-www-form-urlencoded"}, {"Cookie", "session=" + secret}, {"X-Old", "1"}}, Body: new(NewBytes([]byte("a=1&b=2&copy=" + secret)))})
	last := func(want string) {
		t.Helper()
		found, err := s.Search(t.Context(), agent, SearchRequest{Limit: 1})
		if err != nil || found.Exchanges[0].Changed != want {
			t.Errorf("got %+v, %v, want %s", found, err, want)
		}
	}
	last("")
	for change, want := range map[string]string{
		`{"op":"set","part":"form","name":"a","value":"x y"}`:                                    "form a=x y",
		`{"op":"set","part":"query","name":"month","value":"13"}`:                                "",
		`{"op":"remove","part":"header","name":"X-Old"}`:                                         "without header X-Old",
		`{"op":"add","part":"header","name":"X-New","value":"` + strings.Repeat("n", 101) + `"}`: "header X-New=(101 bytes)",
		`{"op":"set","part":"form","name":"a","value":"` + secret + `"}`:                         "form a=[secret:cookie.session]",
		`{"op":"set","part":"form","name":"a","base64":"AAE="}`:                                  "form a=(2 bytes)",
		`{"op":"convert","to":"json"}`:                                                           "a conversion to json",
	} {
		mustReplay(t, s, ReplayRequest{ID: "e1", Edits: edits(t, change)})
		last(want)
	}
	for _, test := range []struct {
		try  Try
		want string
	}{
		{values("form", "b", "{}zq"), "without header X-Old, form b=2zq"},
		{values("form", "copy", "{}zq"), "without header X-Old, form copy=[secret:cookie.session]zq"},
		{values("cookie", "session", "{}zq"), "without header X-Old, cookie session={}zq"},
	} {
		mustReplay(t, s, ReplayRequest{ID: "e1", Edits: edits(t, `{"op":"remove","part":"header","name":"X-Old"}`), Tries: []Try{test.try}})
		last(test.want)
	}
	// A refused one says it too.
	configure(t, s, ConfigureRequest{Allowed: &[]string{"lab.test"}})
	if _, err := s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", Edits: edits(t, `{"op":"set","part":"form","name":"a","value":"9"}`)}); kindOf(err) != KindNotSent {
		t.Errorf("got %v", err)
	}
	last("form a=9")
}

// Nothing tells what changes by itself when the reference is recorded: many answers alone
// in their group are a sign of it.
func TestTriesAgainstAPageThatChanges(t *testing.T) {
	s := newTest(t)
	visits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visits++
		if r.URL.Query().Has("still") {
			visits = 0
		}
		fmt.Fprintf(w, "image %x.jpg", visits*7919+1000003)
	}))
	t.Cleanup(server.Close)
	for path, want := range map[string]bool{"/?q=1": true, "/?q=1&still": false} {
		id := mustSend(t, s, SendRequest{URL: server.URL + path}).Exchanges[0].ID
		r := mustReplay(t, s, ReplayRequest{ID: id, Against: id, Tries: []Try{values("query", "q", "2", "3", "4")}})
		if r.Tries.Unsure != want {
			t.Errorf("%s: got %t, %s", path, r.Tries.Unsure, groupsOf(r.Tries))
		}
	}
}

// The original of a recorded reference tells what changes by itself, when it is the same
// request. A header that only numbers the answers does not count in any case.
func TestTriesAgainstASecondSend(t *testing.T) {
	s := newTest(t)
	visits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visits++
		w.Header().Set("X-Amz-Apigw-Id", fmt.Sprintf("JJZ9%dx", visits))
		w.Header().Set("Via", fmt.Sprintf("1.1 node%d (cache)", visits))
		if r.URL.Path == "/own" {
			w.Header().Set("X-Node", fmt.Sprintf("n%d", visits))
			fmt.Fprintf(w, "visit %d\n", visits)
		}
		if r.URL.Query().Get("q") == "7" {
			fmt.Fprint(w, "seven")
		} else {
			fmt.Fprint(w, "nothing")
		}
	}))
	t.Cleanup(server.Close)
	first := mustSend(t, s, SendRequest{URL: server.URL + "/own?q=1"}).Exchanges[0].ID
	again := mustReplay(t, s, ReplayRequest{ID: first}).Exchanges[0].ID
	other := mustReplay(t, s, ReplayRequest{ID: first, Edits: edits(t, `{"op":"set","part":"query","name":"q","value":"55"}`)}).Exchanges[0].ID
	plain := mustSend(t, s, SendRequest{URL: server.URL + "/plain?q=1"}).Exchanges[0].ID
	for _, test := range []struct{ id, against, want string }{
		{first, again, "same q=2 q=3 q=4 | 200 q=7"},
		{again, first, "same q=2 q=3 q=4 | 200 q=7"},
		{again, again, "same q=2 q=3 q=4 | 200 q=7"},
		{first, other, "same | 200 q=2 | 200 q=3 | 200 q=4 | 200 q=7"}, // another request: nothing tells
		{plain, plain, "same q=2 q=3 q=4 | 200 q=7"},
	} {
		sent := visits
		r := mustReplay(t, s, ReplayRequest{ID: test.id, Against: test.against, Tries: []Try{values("query", "q", "2", "3", "4", "7")}})
		if got := groupsOf(r.Tries); got != test.want || visits-sent != 4 {
			t.Errorf("%s against %s: got %s, with %d sent", test.id, test.against, got, visits-sent)
		}
	}
}

// An ETag that changes at each answer says nothing that the body does not.
func TestTriesWithATagForEachAnswer(t *testing.T) {
	s := newTest(t)
	visits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visits++
		w.Header().Set("ETag", fmt.Sprintf(`"%d"`, visits))
		if r.URL.Query().Get("q") == "7" {
			fmt.Fprint(w, "seven")
		} else {
			fmt.Fprint(w, "nothing")
		}
	}))
	t.Cleanup(server.Close)
	mustSend(t, s, SendRequest{URL: server.URL + "/?q=1"})
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Against: "e1", Tries: []Try{values("query", "q", "2", "3", "7", "8")}})
	if got := groupsOf(r.Tries); got != "same q=2 q=3 q=8 | 200 q=7" || visits != 5 {
		t.Errorf("got %s, with %d sent", got, visits)
	}
}

// A session opened by each answer does not part them, an edited reference included, which no
// second send tells of. What a try changes in a cookie does.
func TestTriesWithASessionForEachAnswer(t *testing.T) {
	s := newTest(t)
	visits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visits++
		q := r.URL.Query().Get("q")
		w.Header().Add("Set-Cookie", fmt.Sprintf("JSESSIONID=8F03AB5C%d1E7D2B9A4C6.lab; Path=/; Expires=Wed, 30 Dec 2026 08:38:%02d GMT; HttpOnly", 1000+visits, visits))
		switch q {
		case "admin":
			w.Header().Add("Set-Cookie", "role=admin")
		case "open":
			w.Header().Set("Set-Cookie", "JSESSIONID=8F03AB5C99991E7D2B9A4C6.lab; Path=/")
			w.Header().Add("Set-Cookie", "role=guest")
		default:
			w.Header().Add("Set-Cookie", "role=guest")
		}
		fmt.Fprint(w, "nothing")
	}))
	t.Cleanup(server.Close)
	mustSend(t, s, SendRequest{URL: server.URL + "/"})
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Edits: edits(t, `{"op":"add","part":"query","name":"q","value":"1"}`), Tries: []Try{values("query", "q", "2", "admin", "3", "open")}})
	if got := groupsOf(r.Tries); got != "same q=2 q=3 | 200 q=admin* | 200 q=open" {
		t.Errorf("got %s", got)
	}
}

func TestRenewed(t *testing.T) {
	const one, two = "s=8f03ab5c1e7d2b9a", "s=77d0c2e4b1a95f36"
	for name, test := range map[string]struct {
		a, b string
		want bool
	}{
		"the same":            {"a=1; Path=/", "a=1; Path=/", true},
		"a session":           {one + "; Path=/", two + "; Path=/", true},
		"with a word alone":   {one + "; Secure | HttpOnly", two + "; Secure | HttpOnly", true},
		"another end":         {one + "; expires=Wed, 30 Dec 2026", two + "; Expires=Thu, 31 Dec 2026", true},
		"of Laravel":          {"s=eyJpdiI6IjFhMmIzYzRkNWU2%3D%3D", "s=eyJpdiI6Ijk4NzZmZTU0%3D", true},
		"that can be read":    {"s=eyJ1c2VyIjoiYm9iIiwibiI6MTIzfQ", "s=eyJ1c2VyIjoicm9vdCIsIm4iOjEyM30", false},
		"of Express":          {"s=s%3Ab1Qx9TzK4mW7nR2c.pL0", "s=s%3Az8Hy3VdN6jF5gS1e.kM4", true},
		"another path":        {one + "; Path=/", two + "; Path=/admin", false},
		"less protected":      {one + "; HttpOnly", two, false},
		"another name":        {one, "t=77d0c2e4b1a95f36", false},
		"one more":            {one, two + " | role=admin", false},
		"a word":              {"role=guest", "role=admin", false},
		"a number":            {"uid=1000000000000002", "uid=1000000000000003", false},
		"a text with parts":   {"p=theme:dark:123456789", "p=theme:blue:123456789", false},
		"removed":             {one, "s=", false},
		"a session to a word": {one, "s=deleted", false},
	} {
		if got := renewed(test.a, test.b); got != test.want {
			t.Errorf("%s: got %t", name, got)
		}
	}
}

// What names its own parameter makes no page that changes: no advice for one value each.
func TestTriesThatNameTheirPlace(t *testing.T) {
	s := newTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		for _, name := range []string{"a", "b", "c", "d"} {
			if q.Get(name) != "1" {
				fmt.Fprintf(w, "%s is wrong: %d signs", name, len(q.Get(name)))
				return
			}
		}
		fmt.Fprint(w, "all is well")
	}))
	t.Cleanup(server.Close)
	mustSend(t, s, SendRequest{URL: server.URL + "/?a=1&b=1&c=1&d=1"})
	for _, test := range []struct {
		tries []Try
		want  bool
	}{
		{[]Try{values("query", "a", "2"), values("query", "b", "2"), values("query", "c", "2"), values("query", "d", "2")}, false},
		{[]Try{values("query", "a", "2", "22"), values("query", "b", "2")}, true},
		{[]Try{values("query", "a", "2", "22")}, false},
	} {
		if r := mustReplay(t, s, ReplayRequest{ID: "e1", Against: "e1", Tries: test.tries}); r.Tries.Unsure != test.want {
			t.Errorf("got %t, %s", r.Tries.Unsure, groupsOf(r.Tries))
		}
	}
}

// The answer says which signs of a value it has encoded, whatever its way to do it.
func TestTriesSayWhatIsEncoded(t *testing.T) {
	s := newTest(t)
	quot := strings.NewReplacer("<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		q := r.URL.Query()
		v := q.Get("v")
		switch q.Get("how") {
		case "quot":
			v = quot.Replace(v)
		case "php":
			v = strings.ReplaceAll(quot.Replace(v), "&#39;", "&#039;")
		case "text":
			v = strings.NewReplacer("<", "&lt;", ">", "&gt;").Replace(v)
		case "both":
			v = quot.Replace(v) + " then " + v
		}
		fmt.Fprintf(w, "<p>it&#39;s %s</p>", v)
	}))
	t.Cleanup(server.Close)
	for how, want := range map[string]string{
		"quot": `(< " ' encoded)`, "php": `(< " ' encoded)`, "text": `(< encoded, " ' as is)`, "both": `(< " ' as is)`, "none": `(< " ' as is)`,
	} {
		id := mustSend(t, s, SendRequest{URL: server.URL + "/?how=" + how + "&v=abc"}).Exchanges[0].ID
		r := mustReplay(t, s, ReplayRequest{ID: id, Against: id, Tries: []Try{values("query", "v", `zq<b>"'`, "plain", "", "'")}})
		var all []string
		for _, g := range r.Tries.Groups {
			for _, one := range g.Tries {
				all = append(all, fmt.Sprint(one.Shown))
			}
		}
		if got := strings.Join(all, " "); got != "[the page "+want+"] [the page] [] [the page]" {
			t.Errorf("%s: got %s", how, got)
		}
	}
}

// An answer that has nothing of the reference is read at its message, not at its head.
func TestTriesShowTheMessage(t *testing.T) {
	s := newTest(t)
	head := "<HTML>\n<HEAD><TITLE>Message</TITLE></HEAD>\n<!-- version 7 " + strings.Repeat("SUPPORTS=ALL ", 40) + "-->\n<BODY BGCOLOR=\"#FFFFFF\">\n"
	menu := strings.Repeat("<a href=/x>a menu</a>\n", 40)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		w.Header().Set("Content-Type", "text/html")
		switch q {
		case "1":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "all is well")
		case "2", "3":
			fmt.Fprintf(w, "%sparse(): no such %s\n</BODY></HTML>", head, map[string]string{"2": "name", "3": "place"}[q])
		case "4", "5":
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprintf(w, "%s%s<p>nothing is %s</p></BODY></HTML>", head, menu, map[string]string{"4": "here", "5": "there"}[q])
		case "6":
			w.Header().Set("Content-Type", "text/xml")
			fmt.Fprintf(w, "<?xml version='1.0'?>\n<!DOCTYPE Report SYSTEM \"%s\">\n<Report>\n<Exception>\n<![CDATA[not a number]]></Exception></Report>", strings.Repeat("http://a.test/", 40))
		case "7":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"error":"seven"}`)
		}
	}))
	t.Cleanup(server.Close)
	mustSend(t, s, SendRequest{URL: server.URL + "/?q=1"})
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Tries: []Try{values("query", "q", "2", "3", "4", "5", "6", "7")}})
	want := []string{"parse(): no such name", "parse(): no such place", "nothing is here", "nothing is there", "<![CDATA[not a number", `{"error":"seven"}`}
	if len(r.Tries.Groups) != len(want)+1 {
		t.Fatalf("got %s", groupsOf(r.Tries))
	}
	for i, start := range want {
		if body := r.Tries.Groups[i+1].Body; body == nil || !strings.HasPrefix(*body.Content.Text, start) {
			t.Errorf("group %d is not read from %s", i+1, start)
		}
	}
}

// What a filter left of a value is told as it is there.
func TestTriesSayWhatAFilterLeft(t *testing.T) {
	s := newTest(t)
	word := regexp.MustCompile(`[^A-Za-z0-9_-]`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := r.FormValue("v")
		switch r.URL.Path {
		case "/word":
			v = word.ReplaceAllString(v, "")
		case "/tags":
			v = html.EscapeString(regexp.MustCompile("<[^>]*>").ReplaceAllString(v, ""))
		case "/slashes":
			v = strings.NewReplacer("'", `\'`, `"`, `\"`).Replace(v)
		case "/address":
			v = url.QueryEscape(v)
			v = strings.ReplaceAll(v, "%27", "")
		case "/none":
			v = "none"
		case "/attribute":
			v = `<input value="` + word.ReplaceAllString(v, "") + `">`
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, "<p>name 00%s, not found</p>", v)
	}))
	t.Cleanup(server.Close)
	const secret = "k3v9x2q8w7r5t1y6"
	for _, test := range []struct{ path, value, want string }{
		{"/word", `zqx<b>"'./`, "[the page, as zqxb]"},
		{"/word", `zq<b>"'./`, "[the page, as zqb (short, so maybe by chance)]"},
		{"/word", `zq'`, "[]"},
		{"/tags", `plot<b>"'`, "[the page, as plot&#34;&#39;]"},
		{"/slashes", `month'"`, `[the page, as month\'\"]`},
		{"/address", `a<cd'e`, "[the page, as a%3Ccde]"},
		{"/none", `zqx<b>"'./`, "[]"},
		{"/attribute", `zqx<b>"`, `[the page, as zqxb (beside ", which may be of the page)]`},
		{"/attribute", `"zqx<b>"`, `[the page, as zqxb (beside " ", which may be of the page)]`},
		{"/none", "none'", "[]"},                                   // it was there before
		{"/word", "{{e1.cookie.session}}'", "[the page, changed]"}, // the mask would not know it
	} {
		id := mustSend(t, s, SendRequest{URL: server.URL + test.path + "?v=1", Headers: []Field{{"Cookie", "session=" + secret}}}).Exchanges[0].ID
		r, err := s.Replay(t.Context(), agent, ReplayRequest{ID: id, Against: id, Tries: []Try{values("query", "v", test.value)}})
		if err != nil {
			t.Fatal(err)
		}
		last := r.Tries.Groups[len(r.Tries.Groups)-1]
		if got := fmt.Sprint(last.Tries[0].Shown); got != test.want {
			t.Errorf("%s %s: got %s, want %s", test.path, test.value, got, test.want)
		}
	}
}

// From one program to another, what is told is where the edits come back, and no answer
// is a sign of a page that changes.
func TestTriesOfPrograms(t *testing.T) {
	s := newTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := r.FormValue("v")
		if r.URL.Path != "/raw" {
			v = strings.NewReplacer("<", "", ">", "", "'", "").Replace(v)
		}
		if r.URL.Path == "/none" {
			v = ""
		}
		fmt.Fprintf(w, "program %s: %s", r.URL.Path, v)
	}))
	t.Cleanup(server.Close)
	mustSend(t, s, SendRequest{URL: server.URL + "/first", Method: "POST", Headers: []Field{{"Content-Type", "application/x-www-form-urlencoded"}}, Body: new(NewBytes([]byte("v=1&w=2")))})
	for _, change := range []string{`{"op":"set","part":"form","name":"v","value":"zq<b>'"}`, `{"op":"set","part":"body","value":"v=zq%3Cb%3E%27&w=2"}`} {
		r := mustReplay(t, s, ReplayRequest{ID: "e1", Against: "e1", Edits: edits(t, change), Tries: []Try{values("path", "", "/raw", "/two", "/none", "/three")}})
		var all []string
		for _, g := range r.Tries.Groups {
			for _, one := range g.Tries {
				all = append(all, fmt.Sprint(one.Edited))
			}
		}
		if got := strings.Join(all, " "); got != "[the page (< ' as is)] [the page, as zqb] [the page, as zqb] []" || r.Tries.Unsure {
			t.Errorf("got %s, %t", got, r.Tries.Unsure)
		}
	}
}

// Two answers that begin alike are read where they part, when nothing of them is like the
// reference. Else the first one says how both leave it.
func TestTriesReadEachGroupElsewhere(t *testing.T) {
	s := newTest(t)
	warning := "<br /><b>Warning</b>: the header is too long\n" + strings.Repeat("<div>the menu</div>\n", 200)
	account := "<p>all is well</p>\n<p>welcome, admin</p>\n" + strings.Repeat("<div>an entry</div>\n", 200)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch q := r.URL.Query().Get("q"); q {
		case "1":
			fmt.Fprint(w, "<p>all is well</p>\n<p>welcome, guest</p>")
		case "2":
			fmt.Fprint(w, warning, "<p>no such name</p>")
		case "3":
			fmt.Fprint(w, warning, "<p>no such place</p>")
		case "4":
			fmt.Fprint(w, account, "<p>one</p>")
		case "5":
			fmt.Fprint(w, account, "<p>two</p>")
		}
	}))
	t.Cleanup(server.Close)
	mustSend(t, s, SendRequest{URL: server.URL + "/?q=1"})
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Tries: []Try{values("query", "q", "2", "3", "4", "5")}})
	want := []string{"no such name", "no such place", "welcome, admin", "two</p>"}
	if len(r.Tries.Groups) != len(want)+1 {
		t.Fatalf("got %s", groupsOf(r.Tries))
	}
	for i, text := range want {
		if body := r.Tries.Groups[i+1].Body; body == nil || !strings.Contains(*body.Content.Text, text) {
			t.Errorf("group %d does not show %s", i+1, text)
		}
	}
}

// An answer may be the start of another one, to its last byte.
func TestTriesOfAnAnswerThatStopsShort(t *testing.T) {
	s := newTest(t)
	start := "<p>the report</p>\n" + strings.Repeat("<div>an entry of it</div>\n", 60)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Query().Get("q") {
		case "1":
			fmt.Fprint(w, "<h1>nothing</h1>")
		case "2":
			fmt.Fprint(w, start)
		case "3":
			fmt.Fprint(w, start, "<p>and its end</p>")
		case "4":
			fmt.Fprint(w, start, " \n")
		}
	}))
	t.Cleanup(server.Close)
	mustSend(t, s, SendRequest{URL: server.URL + "/?q=1"})
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Tries: []Try{values("query", "q", "2", "3", "4")}})
	if len(r.Tries.Groups) != 4 || r.Tries.Late {
		t.Fatalf("got %s", groupsOf(r.Tries))
	}
	for i, want := range []string{"an entry of it", "and its end", "an entry of it"} {
		if body := r.Tries.Groups[i+1].Body; body == nil || !strings.Contains(*body.Content.Text, want) {
			t.Errorf("group %d does not show %s: %+v", i+1, want, body)
		}
	}
}

// A long timeout leaves no time for a second try, and the answer says so.
func TestTriesThatAreLate(t *testing.T) {
	s := newTest(t)
	url, _ := newProgram(t)
	mustSend(t, s, SendRequest{URL: url + "/?month=12"})
	r := mustReplay(t, s, ReplayRequest{ID: "e1", TimeoutMS: 60_000, Tries: []Try{values("query", "month", "13", "14")}})
	if r.Tries.Sent != 1 || !r.Tries.Late || r.Tries.Next == nil || *r.Tries.Next != 1 {
		t.Errorf("got %+v", r.Tries)
	}
}

// A program that writes its first bytes at once may still be slow.
func TestTimeOfAWholeAnswer(t *testing.T) {
	s := newTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "one ")
		w.(http.Flusher).Flush()
		if r.URL.Query().Get("q") == "2" {
			time.Sleep(1300 * time.Millisecond)
		}
		fmt.Fprint(w, "two")
	}))
	t.Cleanup(server.Close)
	if first := mustSend(t, s, SendRequest{URL: server.URL + "/?q=1"}).Exchanges[0]; first.WholeMS != nil {
		t.Errorf("got %v and %v", *first.WaitMS, *first.WholeMS)
	}
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Tries: []Try{values("query", "q", "2", "3")}})
	if got := groupsOf(r.Tries); got != "same q=2! q=3" {
		t.Errorf("got %s", got)
	}
	if one := r.Tries.Groups[0].Tries[0]; one.WholeMS == nil || *one.WholeMS < 1300 || *one.WaitMS > 1000 {
		t.Errorf("got %+v", one)
	}
}

// With an exchange to compare with, only the values leave.
func TestTriesAgainst(t *testing.T) {
	s := newTest(t)
	url, asked := newProgram(t)
	mustSend(t, s, SendRequest{URL: url + "/?month=12&site=GSFC"})
	mustSend(t, s, SendRequest{URL: url + "/?month=13&site=GSFC"})
	asked()
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Against: "e2", Tries: []Try{values("query", "month", "13", "14", "{}zq")}})
	if got, want := asked(), "month=13&site=GSFC month=14&site=GSFC month=12zq&site=GSFC"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	found := r.Tries
	if got := groupsOf(found); got != "same month=13 | 200 month=14~ | 200 month={}zq" || !found.Recorded || found.Reference.Exchanges[0].ID != "e2" || found.Sent != 3 {
		t.Errorf("got %s, %+v", got, found)
	}
	// An exchange without an answer is no base, and nothing leaves.
	if _, err := s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", Edits: []edit.Edit{{Op: "set", Part: "query", Name: "month", Value: jsontext.Value(`"cut"`)}}}); err != nil {
		t.Fatal(err)
	}
	asked()
	_, err := s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", Against: "e6", Tries: []Try{values("query", "month", "13")}})
	if kindOf(err) != KindInvalid || !strings.Contains(err.Error(), "e6 has no response") || asked() != "" {
		t.Errorf("got %v", err)
	}
}

func TestStandsAlone(t *testing.T) {
	for _, test := range []struct {
		text, value string
		want        bool
	}{
		{"month 13, bad", "13", true}, {"13", "13", true}, {"2013 130 a13", "13", false}, {"2013 13", "13", true},
		{"<a href=../x>", "..", true}, {"wait...", "..", false}, {"é13", "13", false}, {"x=-1;", "-1", true}, {"", "13", false},
	} {
		if got := standsAlone([]byte(test.text), []byte(test.value)); got != test.want {
			t.Errorf("%q in %q: %v", test.value, test.text, got)
		}
	}
}

// The value of a cookie is used and not told: neither in the names of the tries, nor in the
// pages of the groups.
func TestTriesHideSecrets(t *testing.T) {
	s := newTest(t)
	url, _ := newProgram(t)
	const secret = "k3v9x2q8w7r5t1y6"
	mustSend(t, s, SendRequest{URL: url + "/?month=12&site=a", Headers: []Field{{"Cookie", "session=" + secret}}})
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Tries: []Try{values("cookie", "session", "{}zq", "other-value-of-it")}})
	// The other value is a cookie of a request as well, once sent.
	if got := groupsOf(r.Tries); got != "same cookie session={}zq* cookie session=[secret:cookie.session#3]*" {
		t.Errorf("got %s", got)
	}
	if text := fmt.Sprintf("%+v", *r.Tries) + fmt.Sprintf("%+v", *r.Tries.Reference.Sequence); strings.Contains(text, secret) {
		t.Errorf("the secret is there: %s", text)
	}
	if found := search(t, s, SearchRequest{Text: secret + "zq", In: "response"}); found != "e3" {
		t.Errorf("the value sent is in %q", found)
	}
}

// Two pages are the same but for the value, whatever the way they write it.
func TestEchoes(t *testing.T) {
	forms := func(all ...string) (out [][]byte) {
		for _, one := range all {
			out = append(out, []byte(one))
		}
		return out
	}
	for _, test := range []struct {
		a, b   string
		va, vb [][]byte
		want   bool
	}{
		{"x aot y aot", "x aotzq y aotzq", forms("aot"), forms("aotzq"), true},
		{"x aotzq y", "x aot y", forms("aotzq"), forms("aot"), true},
		{"x aot y", "x aotzq z", forms("aot"), forms("aotzq"), false},
		{"13x", "133x", forms("1"), forms("13"), true},
		{"year 1999, 99", "year 1999, 13", forms("99"), forms("13"), true},
		{"value=", "value=zq", forms(""), forms("zq"), true},
		{"v=&lt;b&gt;, v=<b>", "v=1, v=1", forms("%3Cb%3E", "<b>", "&lt;b&gt;"), forms("1", "1", "1"), true},
		{"same", "same", forms("a"), forms("b"), false},
		{"aaaa", "aaaaa", forms("aa"), forms("aaa"), true},
		{"one", "two", nil, nil, false},
	} {
		if got := echoes([]byte(test.a), []byte(test.b), test.va, test.vb); got != test.want {
			t.Errorf("%q and %q: %v", test.a, test.b, got)
		}
	}
}

// What differs in a header is a difference, and a value sent is found wherever it comes
// back.
func TestTriesInHeaders(t *testing.T) {
	s := newTest(t)
	visits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visits++
		origin, q := r.Header.Get("Origin"), r.URL.Query().Get("q")
		if origin == "https://closed.test" {
			origin = "null"
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Set-Cookie", fmt.Sprintf("visit=v%d; Path=/", visits))
		w.Header().Set("X-Request-Id", fmt.Sprint(visits))
		switch q {
		case "a", "b":
			fmt.Fprint(w, "the page")
		default:
			fmt.Fprintf(w, "another page, %s you asked for %s", strings.Repeat("long ", 200), html.EscapeString(q))
		}
	}))
	t.Cleanup(server.Close)
	mustSend(t, s, SendRequest{URL: server.URL + "/?q=a", Headers: []Field{{"Origin", "https://good.test"}, {"Cookie", "session=k3v9x2q8w7r5t1y6"}}})
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Tries: []Try{
		values("header", "Origin", "https://evil.test", "https://closed.test"), values("query", "q", "b", "<script>", "{{e1.cookie.session}}"),
	}})
	if got, want := groupsOf(r.Tries), "same header Origin=https://evil.test* q=b | 200 header Origin=https://closed.test | 200 q=<script>* q={{e1.cookie.session}}*"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if got := fmt.Sprint(r.Tries.Groups[0].Tries[0].Shown, r.Tries.Groups[1].Headers, r.Tries.Groups[2].Tries[0].Shown); got != "[the header access-control-allow-origin] [{access-control-allow-origin null}] [the page (< encoded)]" {
		t.Errorf("got %s", got)
	}
}

// The address of a hook is another one in each request: the page that shows it is the same.
func TestTriesOfHooks(t *testing.T) {
	server := hookdtest.NewFake(t, true)
	s := withHookd(t, t.TempDir(), server.Config)
	url, _ := newProgram(t)
	mustSend(t, s, SendRequest{URL: url + "/?month=12&site=a&other=b"})
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Tries: []Try{values("query", "site", "http://{{oob}}/", "{}{{oob.http}}"), values("query", "other", "{{oob}}")}})
	if got := groupsOf(r.Tries); got != "same site=http://{{oob}}/* site={}{{oob.http}}* other={{oob}}" {
		t.Errorf("got %s", got)
	}
}

// A redirection that changes at each send is known by its other parts.
func TestTriesOfARedirection(t *testing.T) {
	s := newTest(t)
	visits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visits++
		to := "/sso"
		if r.URL.Query().Get("q") == "admin" {
			to = "/admin"
		}
		w.Header().Set("Location", fmt.Sprintf("%s?state=%x&from=home", to, 1000+visits*7919))
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(server.Close)
	mustSend(t, s, SendRequest{URL: server.URL + "/?q=a"})
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Noise: true, Tries: []Try{values("query", "q", "b", "c", "admin", "d")}})
	if got := groupsOf(r.Tries); got != "same q=b q=c q=d | 302 q=admin*" {
		t.Errorf("got %s", got)
	}
}

// What left is never said to be left to send.
func TestTriesThatFail(t *testing.T) {
	s := newTest(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// It answers twice, and nobody listens any more from the second time on.
	go func() {
		for i := range 2 {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conn.Read(make([]byte, 1<<12))
			if i == 1 {
				listener.Close()
			}
			io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
			conn.Close()
		}
	}()
	mustSend(t, s, SendRequest{URL: "http://" + listener.Addr().String() + "/?q=a"})
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Noise: true, Tries: []Try{values("query", "q", "b", "c")}})
	if got := r.Tries; got.Reference.Exchanges[0].ID != "e2" || got.Sent != 0 || got.Next == nil || *got.Next != 0 || !strings.Contains(got.Stopped, "the second send of the reference: not sent: ") {
		t.Errorf("got %+v", got)
	}
}

// A try whose answer cannot be written has left: a second one could act twice.
func TestTriesOnAFullDisk(t *testing.T) {
	s := newTest(t)
	noise := make([]byte, 1<<20)
	rand.Read(noise)
	got := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") == "big" {
			got++
			w.Write(noise)
		}
	}))
	t.Cleanup(server.Close)
	mustSend(t, s, SendRequest{URL: server.URL + "/?q=a"})
	s.project.store.LimitSize(60 * 4096)
	defer s.project.store.LimitSize(0)
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Tries: []Try{values("query", "q", "b", "big", "c")}})
	if found := r.Tries; got != 1 || found.Sent != 2 || found.Next == nil || *found.Next != 2 || !strings.Contains(found.Stopped, "try 1 (q=big) left, and its answer cannot be told: s4 ran") {
		t.Errorf("%d received, got %+v", got, found)
	}
}
