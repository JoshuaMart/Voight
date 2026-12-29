package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/internal/sitemap"
	"github.com/JoshuaMart/voight/internal/store"
)

// namedOf writes the view in short, a line each.
func namedOf(n *Named, server string) string {
	var b strings.Builder
	for _, a := range n.Shown {
		fmt.Fprintf(&b, "%s %s %s %s", a.Kind, a.Method, strings.ReplaceAll(a.Address, server, ""), a.By)
		if a.Exchange != "" {
			fmt.Fprintf(&b, " =%s new%v %t", a.Exchange, a.New, a.Gone)
		}
		if a.Alike > 0 {
			fmt.Fprintf(&b, " +%d %s", a.Alike, a.Path)
		}
		if len(a.Fields) > 0 {
			fmt.Fprintf(&b, " %v", a.Fields)
		}
		if a.Files > 0 {
			fmt.Fprintf(&b, " %d%s in %s", a.Files, a.Extension, a.Folder)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func mustNamed(t *testing.T, s *Service, actor string, r SitemapRequest) *Named {
	t.Helper()
	r.Named = true
	return mustMap(t, s, actor, r).Named
}

func newNamedSite(t *testing.T, pages map[string]string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, there := pages[r.URL.Path]
		if !there {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		if strings.HasSuffix(r.URL.Path, ".js") {
			w.Header().Set("Content-Type", "text/javascript")
		}
		io.WriteString(w, page)
	}))
	t.Cleanup(server.Close)
	return server
}

// What the pages of a host name is told once, whichever of them does, and what somebody
// requested is left out.
func TestNamed(t *testing.T) {
	s := newTest(t)
	configure(t, s, ConfigureRequest{Allowed: &[]string{"127.0.0.1", "other.test"}})
	menu := `<a href="/">home</a><a href="/about">about</a><a href="/docs/a.html">a</a><a href="/docs/b.html">b</a><a href="/docs/c.html">c</a><img src="/logo.png">
<form action="/search" method="get"><input name="q"><input name="page"></form>`
	server := newNamedSite(t, map[string]string{
		"/": menu + `<a href="/old/plot.html">plot</a><a href="/list?sort=up">l</a><a href="/users/12">u</a><a href="/users/13">u</a>
<a href="http://other.test/x">o</a><a href="http://outside.test/x">o</a><script src="/app.js"></script><script src="/more.js?v=2"></script>`,
		"/docs/a.html": menu + `<a href="/cgi-bin/draw?w=1">d</a><a href="d.eps">d</a><!-- <a href="/tool.php">t</a> --><form action="/send.do" method="post"><input name="mail"></form>`,
		"/search":      menu + `<a href="/list?page=2">2</a>`,
		"/app.js":      `A.post("/api/login",e);A.get("/list");go("/about")`,
		"/list":        "<p>nothing</p>",
	})
	for _, path := range []string{"/", "/docs/a.html", "/search", "/old/plot.html", "/list", "/app.js"} {
		mustSend(t, s, SendRequest{URL: server.URL + path})
	}
	// A page that a try changed says nothing of the site.
	mustReplay(t, s, ReplayRequest{ID: "e1", Edits: edits(t, `{"op":"add","part":"query","name":"x","value":"<a href=/made/up.php>"}`)})
	sent := search(t, s, SearchRequest{})
	n := mustNamed(t, s, agent, SitemapRequest{})
	compareText(t, "what is named", namedOf(n, server.URL), `form GET /search e1 =e3 new[q page] false [q page]
form POST /send.do e2 [mail]
program  /list?sort=up e1 =e5 new[sort page] false +1 /list
program  /users/12 e1 +1 /users/{id}
program  /cgi-bin/draw?w=1 e2
program  /tool.php e2
gone  /old/plot.html e1 =e4 new[] true
text POST /api/login e6
files  /more.js?v=2 e1 1.js in /
files  /about e1 1 in /
files  /docs/b.html e1 2.html in /docs/
files  /docs/d.eps e2 1.eps in /docs/
`)
	if n.Pages != 4 || n.Scripts != 1 || n.Files != 5 || n.Assets != 1 || n.Outside != 1 || len(n.Elsewhere) != 1 || n.Elsewhere[0].Host != "other.test" || n.Unread != 0 || n.Left || n.Next != 0 {
		t.Errorf("got %+v", n)
	}
	if got := search(t, s, SearchRequest{}); got != sent {
		t.Errorf("the history is %s, and was %s", got, sent)
	}
	// By parts, and with the filters.
	var all []NamedAddress
	for from := 0; ; {
		one := mustNamed(t, s, agent, SitemapRequest{From: from, Limit: 5})
		all = append(all, one.Shown...)
		if from = one.Next; from == 0 {
			break
		}
	}
	if got := namedOf(&Named{Shown: all}, ""); got != namedOf(n, "") {
		t.Errorf("by parts, got %s", got)
	}
	compareText(t, "a path", namedOf(mustNamed(t, s, agent, SitemapRequest{Path: "/DOCS/"}), server.URL), "files  /docs/b.html e1 2.html in /docs/\nfiles  /docs/d.eps e2 1.eps in /docs/\n")
	if n := mustNamed(t, s, agent, SitemapRequest{Host: "other.test"}); n.Pages != 0 || len(n.Shown) != 0 {
		t.Errorf("got %+v", n)
	}
	// Once requested, it goes.
	mustSend(t, s, SendRequest{URL: server.URL + "/tool.php"})
	mustSend(t, s, SendRequest{URL: server.URL + "/about"})
	if got := namedOf(mustNamed(t, s, agent, SitemapRequest{}), server.URL); strings.Contains(got, "program  /tool.php") || !strings.Contains(got, "gone  /tool.php e2") || !strings.Contains(got, "gone  /about e1") {
		t.Errorf("got %s", got)
	}
	for _, r := range []SitemapRequest{{ID: "e1"}, {Probed: true}, {NotTried: leftRoute}, {Method: "GET"}, {Type: "html"}, {As: Anonymous}, {Split: "e1"}} {
		if r.Named = true; true {
			if _, err := s.Sitemap(t.Context(), agent, r); kindOf(err) != KindInvalid {
				t.Errorf("%+v: got %v", r, err)
			}
		}
	}
}

// A page of another address is read a few times only, and a secret stays hidden.
func TestNamedHidesSecretsAndReadsAFew(t *testing.T) {
	s := newTest(t)
	const secret = "k3v9x2q8w7r5t1y6"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<a href="/item-%s.pdf"></a><a href="/%s/x.php?t=%s"></a><form action="/f/%s"><input name="%s"></form>`, r.URL.Query().Get("id"), secret, secret, secret, secret)
	}))
	t.Cleanup(server.Close)
	for i := range 8 {
		mustSend(t, s, SendRequest{URL: fmt.Sprintf("%s/show?id=%c", server.URL, 'a'+i), Headers: []Field{{"Cookie", "session=" + secret}}})
	}
	n := mustNamed(t, s, agent, SitemapRequest{})
	got := namedOf(n, server.URL)
	if strings.Contains(got, secret) || strings.Contains(got, labelStart) || !strings.Contains(got, "[secret:") {
		t.Errorf("got %s", got)
	}
	if n.Pages != pagesOfRoute || n.Files != pagesOfRoute || !strings.Contains(got, "/item-h.pdf") {
		t.Errorf("got %+v", n)
	}
}

// An old link in HTTP names what was requested in HTTPS.
func TestNamedInHTTP(t *testing.T) {
	s := newTest(t)
	configure(t, s, ConfigureRequest{Allowed: &[]string{"lab.test"}})
	var x sitemap.Index
	x.Put(sitemap.Call{ID: 1, Origin: sitemap.Origin{Scheme: "https", Host: "lab.test", Port: 443}, Method: "GET", Target: "/a.html", Status: 200, Type: "text/html", Actor: Owner, As: []string{Anonymous}})
	_, project, release, err := s.use(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	p, err := project.readFor(t.Context(), Owner)
	if err != nil {
		t.Fatal(err)
	}
	r := newLinkReader(p, x.View(nil))
	r.wanted = func(string) bool { return true }
	doc := r.open(store.Exchange{ID: 1, Scheme: "https", Host: "lab.test", Port: 443, Path: "/a.html"},
		[]byte(`<a href="http://lab.test/a.html"></a><a href="http://lab.test/b.html"></a><a href="http://lab.test:8080/a.html"></a>`), false)
	r.addresses(&Links{}, doc)
	compareText(t, "the addresses", namedOf(&Named{Shown: r.unasked()}, ""), "files  http://lab.test/b.html e1 1.html in /\nfiles  http://lab.test:8080/a.html e1 1.html in /\n")
}

// A program with several pages is one route: what a script asks it is compared by the
// values. The variable is in the page, and its use in another script of it.
func TestNamedPutTogether(t *testing.T) {
	s := newTest(t)
	configure(t, s, ConfigureRequest{Allowed: &[]string{"127.0.0.1"}})
	server := newNamedSite(t, map[string]string{
		"/show": `<script>var PAGE = "/show?doc=1";</script><script>get(PAGE + "&c=list&day=" + d);get(PAGE + "&c=sent&day=" + d);p = p + "&mode=IR";
get(PAGE + "&c=posted");get(PAGE + "&day=" + d)</script><script src="/view.js"></script>`,
		"/other":   `<script>var PAGE = "/other?doc=9"</script>`,
		"/view.js": `get(PAGE + "&c=plot");get(OTHER + "&c=save&x=" + x);get(OTHER + "&c=sent");q = q + "&zoom=2"`,
	})
	for _, path := range []string{"/show?doc=1", "/other?doc=9", "/view.js", "/show?doc=1&c=sent&day=2"} {
		mustSend(t, s, SendRequest{URL: server.URL + path})
	}
	body := NewBytes([]byte("doc=1&c=posted"))
	mustSend(t, s, SendRequest{Method: "POST", URL: server.URL + "/show", Headers: []Field{{"Content-Type", "application/x-www-form-urlencoded"}}, Body: &body})
	n := mustNamed(t, s, agent, SitemapRequest{})
	compareText(t, "what is named", namedOf(n, server.URL), `program  /show?doc=1&c=list&day=... e4 =e1 new[c=list] false
program  /show?doc=1&c=plot e3 =e1 new[c=plot] false
text  ...&c=save&x=... e3
`)
	if !n.Shown[0].Completed || n.Shown[2].Completed {
		t.Errorf("got %+v", n.Shown)
	}
	// In a page alone, the same lines are there.
	l := mustLinks(t, s, agent, ReadRequest{ID: "e1"})
	var got []string
	for _, a := range l.Code {
		got = append(got, fmt.Sprintf("%s =%s %v", a.Address, a.Exchange, a.New))
	}
	if text := strings.Join(got, "\n"); !strings.Contains(text, "/show?doc=1&c=list&day=... =e1 [c=list]") || !strings.Contains(text, "/show?doc=1&c=sent&day=... =e4 []") {
		t.Errorf("got %s", text)
	}
}

// A script may add a lot, to a route with many requests.
func TestNamedPutTogetherHostile(t *testing.T) {
	s := newTest(t)
	const secret = "k3v9x2q8w7r5t1y6"
	var many strings.Builder
	many.WriteString(`<script>var PAGE = "/show?doc=1";get(PAGE + "&c=` + secret + `&a=1");get("` + secret + `" + PAGE + "&c=` + secret + `");`)
	for i := range 20_000 {
		fmt.Fprintf(&many, `get(PAGE + "&c=x%d");`, i)
	}
	many.WriteString("</script>")
	server := newNamedSite(t, map[string]string{"/show": many.String()})
	mustSend(t, s, SendRequest{URL: server.URL + "/show?doc=1", Headers: []Field{{"Cookie", "session=" + secret}}})
	start := time.Now()
	got := namedOf(mustNamed(t, s, agent, SitemapRequest{Limit: 1000}), "")
	if strings.Contains(got, secret) || strings.Contains(got, labelStart) || !strings.Contains(got, "c=x9") {
		t.Errorf("got %.2000s", got)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("it took %s", took)
	}
}
