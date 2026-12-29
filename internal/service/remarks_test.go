package service

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// answering is a server that gives each path its answer.
func answering(t *testing.T, answer func(w http.ResponseWriter, r *http.Request)) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(answer))
	t.Cleanup(server.Close)
	return server.URL
}

// Places that are close come in one text, which nothing repeats, and all of them count.
func TestGrepJoinsWhatIsClose(t *testing.T) {
	s := newTest(t)
	near := "a=(word-1)&b=(word-2)&c=(word-3)"
	mustSend(t, s, served(t, nil, []byte(strings.Repeat(".", 500)+near+strings.Repeat("_", 500)+"(word-4)"+strings.Repeat("-", 500)+strings.Repeat("word-5 "+strings.Repeat("x", 30), 100))))
	v, err := s.Read(t.Context(), agent, ReadRequest{ID: "e1", Side: "response", Grep: `word-\d`, Regexp: true, Length: 12})
	if err != nil {
		t.Fatal(err)
	}
	first, _ := v.Matches[0].Around.Data()
	if *v.Found != 104 || v.Matches[0].Here != 2 || string(first) != strings.Repeat(".", 9)+near+strings.Repeat("_", 11) || v.Matches[1].Here != 0 {
		t.Errorf("found %d, %d here, %q", *v.Found, v.Matches[0].Here, first)
	}
	// A long run is several texts, with nothing twice.
	v, err = s.Read(t.Context(), agent, ReadRequest{ID: "e1", Side: "response", Grep: "(?:word-5 x|x{9} )", Regexp: true, Length: 40})
	if err != nil {
		t.Fatal(err)
	}
	last, places := 0, 0
	for _, m := range v.Matches {
		text, _ := m.Around.Data()
		if places += 1 + m.Same + m.Here; len(text) > 2*40+maxLonger || m.Offset < last {
			t.Errorf("%d bytes from %d, after %d", len(text), m.Offset, last)
		}
		last = m.Offset
	}
	if places+max(0, *v.Found-max(v.Next, places)) != *v.Found && v.Next == 0 {
		t.Errorf("%d places told of %d, next %d", places, *v.Found, v.Next)
	}
}

// A common word and the name of an element are said to be what they are, and a value that is
// somewhere else too is shown there.
func TestReflectionsByChance(t *testing.T) {
	page := []byte(strings.Repeat(" ", 10) + `<ns:GetThings>x</ns:GetThings> flag = true <Other a="Other"/> <b>zqxw</b>`)
	all, _ := reflections([]string{"GetThings", "true", "Other", "zqxw"}, page, 0, 0)
	var got []string
	for _, r := range all {
		got = append(got, fmt.Sprintf("%s %d %q %t", r.Value, r.Offset, r.Chance, r.Around != nil))
	}
	want := []string{`GetThings 14 "the name of an element" false`, `true 48 "a common word" false`, `Other 63 "" true`, `zqxw 75 "" true`}
	if !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}

// One page for two paths says that any may get it only when nothing else explains it.
func TestTwinsWithAReason(t *testing.T) {
	s := newTest(t)
	page := strings.Repeat("the same page ", 20)
	url := answering(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch {
		case strings.HasSuffix(r.URL.Path, ".png"):
			w.Header().Set("Content-Type", "image/png")
		case strings.HasPrefix(r.URL.Path, "/file"):
			w.Header().Set("ETag", `"`+r.URL.Path+`"`)
		case strings.HasPrefix(r.URL.Path, "/busy"):
			w.WriteHeader(http.StatusServiceUnavailable)
		case strings.HasPrefix(r.URL.Path, "/no"):
			w.WriteHeader(http.StatusNotFound)
		}
		io.WriteString(w, r.URL.Query().Get("page")+page+strings.SplitN(r.URL.Path+"/", "/", 3)[1][:1])
	})
	for _, test := range []struct{ one, two, want string }{
		{"/a1", "/a2", "e%d true"},
		{"/b/index.html", "/b/", "e%d false"},
		{"/c.png", "/c2.png", "e%d false"},
		{"/file1", "/file2", "e%d false"},
		{"/d1?q=zq", "/d2?q=zq", "e%d false"},
		{"/busy", "/busy", "e%d false"},
		{"/no1", "/no2", "none"},
	} {
		first := mustSend(t, s, SendRequest{URL: url + test.one}).Exchanges[0]
		got := "none"
		if twin := mustSend(t, s, SendRequest{URL: url + test.two}).Exchanges[0].Twin; twin != nil {
			got = fmt.Sprintf("%s %t", twin.ID, twin.Any)
		}
		if want := strings.ReplaceAll(test.want, "e%d", first.ID); got != want {
			t.Errorf("%s then %s: got %s, not %s", test.one, test.two, got, want)
		}
	}
}

// A page that starts like an earlier one is shown from where it leaves it.
func TestPagesThatStartAlike(t *testing.T) {
	s := newTest(t)
	menu := "<body>" + strings.Repeat("<a href=/menu>menu</a>\n", 200)
	url := answering(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/other" {
			io.WriteString(w, "<body>nothing like it"+menu)
			return
		}
		fmt.Fprintf(w, "%s<h1>page %s</h1>%s", menu, r.URL.Path, strings.Repeat("its text\n", 400))
	})
	send := func(path string) Answer { return mustSend(t, s, SendRequest{URL: url + path}).Exchanges[0] }
	if first := send("/one"); first.Like != nil || first.Body.From != 0 {
		t.Errorf("got %+v for the first one", first.Like)
	}
	second := send("/two")
	if second.Like == nil || second.Like.ID != "e1" || second.Like.Until != len(menu)+len("<h1>") || second.Body.From != second.Like.Until {
		t.Fatalf("got %+v", second.Like)
	}
	if text, _ := second.Body.Content.Data(); !strings.HasPrefix(string(text), "page /two") {
		t.Errorf("got %q", text)
	}
	// The same page again, and one that starts otherwise, are shown from their start.
	for _, path := range []string{"/two", "/other"} {
		if again := send(path); again.Like != nil || again.Body.From != 0 {
			t.Errorf("%s: got %+v from %d", path, again.Like, again.Body.From)
		}
	}
}

// Where nothing ever answered, there is no request that worked to send again.
func TestNearAStopOfAHostThatNeverAnswered(t *testing.T) {
	s := newTest(t)
	configure(t, s, ConfigureRequest{StopAfter: new(2)})
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	_, err = s.Send(t.Context(), agent, SendRequest{URL: "http://" + closed.Addr().String()})
	if err == nil || !strings.Contains(err.Error(), "nothing has ever worked there") {
		t.Errorf("got %v", err)
	}
}

// The method is that of the call that gets the variable, when it is close and nothing else
// was put there.
func TestReadScriptMethodOfAVariable(t *testing.T) {
	for script, want := range map[string]string{
		`var e=E+"mail/send?to="+t;return go.a.post(e)`:     "POST +mail/send?to=+",
		`let u = "/a/b"; x.open('PUT', u, true)`:            "PUT /a/b",
		`e="/a/b";e="/c/d";go.delete(e,{})`:                 "/a/b | DELETE /c/d",
		`e="/a/b";go.post(f)`:                               "/a/b",
		`e="/a/b";if(e=="x"){go.put(e)}`:                    "PUT /a/b",
		`e="/a/b";` + strings.Repeat(" ", 400) + `x.get(e)`: "/a/b",
	} {
		if got := mentionsOf(script); got != want {
			t.Errorf("%s\ngot %s\nnot %s", script, got, want)
		}
	}
}

// A link that lacks its scheme is a mistake of the site, and no program to try.
func TestMistakenLinks(t *testing.T) {
	s := newTest(t)
	server := newNamedSite(t, map[string]string{"/cgi-bin/page": `<a href="www.example.com">a</a> <a href="someone@example.com">b</a> <a href="www.example.com">c</a> <a href="other.cgi">d</a> <a href="www.html">e</a>`})
	mustSend(t, s, SendRequest{URL: server.URL + "/cgi-bin/page"})
	named := mustNamed(t, s, agent, SitemapRequest{})
	want := []string{"www.example.com", "someone@example.com"}
	if got := namedOf(named, server.URL); !slices.Equal(named.Mistaken, want) || got != "program  /cgi-bin/other.cgi e1\nprogram  /cgi-bin/www.html e1\n" {
		t.Errorf("got %q and\n%s", named.Mistaken, got)
	}
	// The links of the page still have them, as a browser would.
	if links := mustLinks(t, s, agent, ReadRequest{ID: "e1"}); !slices.Equal(links.Mistaken, want) || links.Count != 4 {
		t.Errorf("got %q, %d links", links.Mistaken, links.Count)
	}
}

// A short value that another answer has without being sent it is not of the request.
func TestShortValuesThatAreThereAnyway(t *testing.T) {
	s := newTest(t)
	url := answering(t, func(w http.ResponseWriter, r *http.Request) {
		switch v := r.FormValue("v"); v {
		case "1":
			io.WriteString(w, "fine")
		case "7'":
			io.WriteString(w, "bad value: 7'")
		default:
			io.WriteString(w, "<error version='1.0'>")
		}
	})
	mustSend(t, s, SendRequest{URL: url + "/?v=1"})
	for _, order := range [][]string{{"0'", "./x", "7'"}, {"./x", "0'", "7'"}} {
		r := mustReplay(t, s, ReplayRequest{ID: "e1", Tries: []Try{values("query", "v", order...)}})
		if got, want := groupsOf(r.Tries), "same | 200 v="+order[0]+" v="+order[1]+" | 200 v=7'~"; got != want {
			t.Errorf("got %s, not %s", got, want)
		}
	}
}

// A page that has only a part of the value says which one.
func TestTriesShowAPartOfTheValue(t *testing.T) {
	s := newTest(t)
	url := answering(t, func(w http.ResponseWriter, r *http.Request) {
		v := r.FormValue("v")
		if v == "1" {
			io.WriteString(w, "fine")
			return
		}
		before, _, _ := strings.Cut(v, "(")
		_, before, _ = strings.Cut(before, ",")
		fmt.Fprintf(w, "no axis %s here, see the manual", strings.NewReplacer("<", "&lt;", ">", "&gt;").Replace(before))
	})
	mustSend(t, s, SendRequest{URL: url + "/?v=1"})
	for value, want := range map[string]string{
		"lat,zqxw<b>(1,2)": "[the page, in part, as zqxw&lt;b&gt;]",
		"lat,manu(1,2)":    "[the page, in part, as manu]",
		"zq,y(1)":          "[]",
	} {
		r := mustReplay(t, s, ReplayRequest{ID: "e1", Tries: []Try{values("query", "v", value)}})
		if got := fmt.Sprint(r.Tries.Groups[1].Tries[0].Shown); got != want {
			t.Errorf("%s: got %s, not %s", value, got, want)
		}
	}
}

// The original sent again says what differs, and repeats nothing of the page. A parameter
// that the request has not is refused with what to do.
func TestReferenceWithoutEdits(t *testing.T) {
	s := newTest(t)
	visit := 0
	url := answering(t, func(w http.ResponseWriter, r *http.Request) {
		visit++
		fmt.Fprintf(w, "visit %d\n%s%s", visit, strings.Repeat("a line of the page\n", 100), r.FormValue("name"))
	})
	mustSend(t, s, SendRequest{URL: url + "/?name=somebody&v=1"})
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Tries: []Try{values("query", "v", "2")}})
	first := r.Tries.Reference.Exchanges[0]
	if first.Reflections != nil || first.Body.Length() == 0 || first.Body.Length() > replayBody/plainShare || r.Tries.Reference.Comparison == nil {
		t.Errorf("got %+v, %d bytes", first.Reflections, first.Body.Length())
	}
	_, err := s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", Tries: []Try{values("query", "sld", "2")}})
	if err == nil || !strings.Contains(err.Error(), "add it with an edit first") {
		t.Errorf("got %v", err)
	}
}

// A route whose every answer sends to another host is told, and one that answers is not.
func TestRoutesBehindALogin(t *testing.T) {
	s := newTest(t)
	url := answering(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/closed"), r.URL.Path == "/half" && !r.URL.Query().Has("in"):
			http.Redirect(w, r, "https://login.example.test/?back="+r.URL.Path, http.StatusFound)
		case r.URL.Path == "/here":
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		}
	})
	for _, path := range []string{"/closed?a=1", "/closed?a=2", "/half", "/half?in=1", "/here", "/open"} {
		mustSend(t, s, SendRequest{URL: url + path})
	}
	m := mustMap(t, s, agent, SitemapRequest{})
	var got []string
	for _, r := range m.Routes {
		got = append(got, r.Path+" "+r.Leads)
	}
	slices.Sort(got)
	if want := []string{"/closed login.example.test", "/half ", "/here ", "/open "}; !slices.Equal(got, want) || m.Coverage.Elsewhere != 1 {
		t.Errorf("got %q, %d", got, m.Coverage.Elsewhere)
	}
}
