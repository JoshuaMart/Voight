package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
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
		[]byte(`<a href="http://lab.test/a.html"></a><a href="http://lab.test/b.html"></a><a href="http://lab.test:8080/a.html"></a>`), isHTML)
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

// An application keeps the start of its addresses in short names, and puts the values in
// the middle.
func TestNamedInParts(t *testing.T) {
	s := newTest(t)
	configure(t, s, ConfigureRequest{Allowed: &[]string{"127.0.0.1"}})
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprintf(w, strings.ReplaceAll(`var E="%s/",_="store-1.0/api/",G="log/api/",x="one/",O=BT${window.origin}/dynBT;x="two/";
g.get(E+_+"find/item/"+e+"/"+t+"?kinds="+a);console.log("Query",E+G+"summary?from="+C+" "+v+"&to="+w);g.get(E+G+"summary?from="+C+" "+v+"&to="+w);
g.post(E+x+"other/list?id="+i);g.get(q+G+"first/one");g.get(O+"/safety?a=1&"+z)`, "BT", "`"), server.URL)
	}))
	t.Cleanup(server.Close)
	mustSend(t, s, SendRequest{URL: server.URL + "/app.js"})
	compareText(t, "what is named", namedOf(mustNamed(t, s, agent, SitemapRequest{}), server.URL), `text GET /store-1.0/api/find/item/.../...?kinds=... e1
text GET /log/api/summary?from=...&to=... e1
text POST ...other/list?id=... e1
text GET ...log/api/first/one e1
text GET .../dyn/safety?a=1&... e1
text  .../dyn e1
`)
	mustSend(t, s, SendRequest{URL: server.URL + "/log/api/summary?from=1&to=2"})
	if got := namedOf(mustNamed(t, s, agent, SitemapRequest{}), server.URL); strings.Contains(got, "summary") {
		t.Errorf("got %s", got)
	}
}

// The answers of a service and the texts of a documentation have links too.
func TestNamedInOtherTexts(t *testing.T) {
	s := newTest(t)
	configure(t, s, ConfigureRequest{Allowed: &[]string{"127.0.0.1"}})
	const secret = "k3v9x2q8w7r5t1y6"
	types := map[string]string{"/ows": "application/vnd.ogc.wms+xml", "/sitemap.xml": "text/xml", "/docs/README.md": "text/markdown", "/docs/notes.md": "text/plain", "/notes.txt": "text/plain"}
	pages := map[string]string{
		"/ows": `<?xml version="1.0"?><Caps xmlns="http://127.0.0.1/ns" xsi:schemaLocation="http://127.0.0.1/a http://127.0.0.1/b.xsd"><Title/><Name>x</Name>
<Online xmlns:xlink="http://www.w3.org/1999/xlink" xlink:href="/ows?request=GetLegend&amp;layer=a"/><Online xlink:href="/wcs?"/><use xlink:href="#here"/><!-- <a href="/old.php"/> --></Caps>`,
		"/sitemap.xml":    `<urlset><url><loc> http://HOST/one.php </loc></url><url><loc><![CDATA[http://HOST/two.php]]></loc></url><note>see http://HOST/not.php or not</note></urlset>`,
		"/docs/README.md": "# Docs\n[RD](products/RD.md) and [IFF](<products/IFF.md> \"IFF\"), [a](x_(y).md#z), [k](/k/" + secret + "/x.php)\n\n[ref]: ../api/list?page=2 'List'\nSee http://HOST/v1/run.cgi. <a href=\"/h.php\">h</a> [no] (/no.php)\n",
		"/docs/notes.md":  "[more](more.jsp)",
		"/notes.txt":      "[not](not.jsp)",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", types[r.URL.Path])
		if r.URL.Query().Get("as") == "0" {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<a href="/page.php">p</a>`)
			return
		} else if r.URL.Path == "/both" {
			w.Header().Set("Content-Type", "text/xml")
			io.WriteString(w, `<a href="/answer.php"/>`)
			return
		}
		io.WriteString(w, strings.ReplaceAll(pages[r.URL.Path], "HOST", r.Host))
	}))
	t.Cleanup(server.Close)
	for _, path := range []string{"/ows", "/sitemap.xml", "/docs/README.md", "/docs/notes.md", "/notes.txt"} {
		mustSend(t, s, SendRequest{URL: server.URL + path, Headers: []Field{{"Cookie", "session=" + secret}}})
	}
	n := mustNamed(t, s, agent, SitemapRequest{})
	got := namedOf(n, server.URL)
	if strings.Contains(got, secret) || strings.Contains(got, "not.") || strings.Contains(got, "no.php") || strings.Contains(got, "ns") || n.Pages != 4 {
		t.Errorf("got %d pages and %s", n.Pages, got)
	}
	for _, want := range []string{
		"/ows?request=GetLegend&layer=a e1 =e1 new[request layer]", "/old.php e1", "/wcs? e1", "/one.php e2", "/two.php e2", "/v1/run.cgi e3", "/h.php e3",
		"/api/list?page=2 e3", "/docs/products/RD.md e3 2.md in /docs/products/", "/docs/x_(y).md", "/docs/more.jsp e4", "/k/[secret:",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("%s is not there: %s", want, got)
		}
	}
	// A program that answers in both kinds is read in both.
	for i := range pagesOfRoute + 1 {
		mustSend(t, s, SendRequest{URL: fmt.Sprintf("%s/both?as=%d", server.URL, i)})
	}
	if got := namedOf(mustNamed(t, s, agent, SitemapRequest{}), server.URL); !strings.Contains(got, "/page.php e6") || !strings.Contains(got, "/answer.php") {
		t.Errorf("got %s", got)
	}
	if _, err := s.Read(t.Context(), agent, ReadRequest{ID: "e5", View: viewLinks}); kindOf(err) != KindInvalid || !strings.Contains(err.Error(), "XML and Markdown") {
		t.Errorf("got %v", err)
	}
	if l := mustLinks(t, s, agent, ReadRequest{ID: "e1"}); l.Count != 3 {
		t.Errorf("got %+v", l)
	}
}

// These texts may be made to cost a lot too.
func TestReadHostileTexts(t *testing.T) {
	for name, one := range map[string]struct {
		text string
		as   textKind
	}{
		"opened": {strings.Repeat("](", 2_000_000), isMarkdown}, "parentheses": {"](a" + strings.Repeat("(b", 2_000_000), isMarkdown}, "references": {strings.Repeat("[a", 2_000_000), isMarkdown},
		"links": {strings.Repeat("[a](/b)\n", 500_000), isMarkdown}, "tags": {strings.Repeat("<a><Title/>", 400_000), isXML}, "data": {strings.Repeat(`{"a":"/a/b"},`, 400_000), isJSON}, "names": {strings.Repeat(`"a":`, 1_000_000), isJSON}, "holes": {`"/a` + strings.Repeat("{", 1_900) + `"` + strings.Repeat(`"/a{{{{{{{{{{{{{{{{"`, 200_000), isJSON}, "sections": {strings.Repeat("<![CDATA[", 500_000), isXML},
	} {
		start := time.Now()
		d := readLinks([]byte(one.text), one.as)
		if took := time.Since(start); took > 10*time.Second || len(d.links) > maxAddresses {
			t.Errorf("%s: %s, %d links", name, took, len(d.links))
		}
	}
}

// An address that only the server reaches is often a route of the program itself, and a
// test server often has the programs of the real one.
func TestNamedOnOtherHosts(t *testing.T) {
	s := newTest(t)
	configure(t, s, ConfigureRequest{Allowed: &[]string{"127.0.0.1", "real.test", "docs.test"}})
	const secret = "k3v9x2q8w7r5t1y6"
	server := newNamedSite(t, map[string]string{
		"/": `<a href="http://localhost:3002/admin/list?page=1">l</a><a href="http://10.0.0.7/">i</a><a href="http://docs.test/one?a=1">d</a><a href="http://docs.test/two?a=1">d</a>
<a href="http://docs.test/three?a=1">d</a><a href="http://docs.test/four?a=1">d</a><a href="http://docs.test/five">d</a><a href="http://docs.test/old.php">d</a><script src="/app.js"></script>`,
		"/app.js": "a=\"http://localhost:3002/api/v1/snap\";b=\"http://10.0.0.7:81/api/v1/seen\";c=\"http://localhost:3002\";d=\"http://out.test/api/v1/x?y=1\";" +
			"g.get(`https://real.test/stats?type=${t}&k=" + secret + "`);g.get(`https://real.test/stats?type=${u}&bins=1`);new Worker(\"js/w.js\");e=\"http://build.internal/x/y\"",
		"/api/v1/seen": "x",
	})
	for _, path := range []string{"/", "/app.js", "/api/v1/seen"} {
		mustSend(t, s, SendRequest{URL: server.URL + path, Headers: []Field{{"Cookie", "session=" + secret}}})
	}
	n := mustNamed(t, s, agent, SitemapRequest{})
	got := namedOf(n, server.URL)
	for _, want := range []string{
		"http://localhost:3002/admin/list?page=1 e1", "http://localhost:3002/api/v1/snap e2", "http://build.internal/x/y e2", "GET js/w.js e2",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("%s is not there: %s", want, got)
		}
	}
	if strings.Contains(got, "seen") || strings.Contains(got, "out.test") || strings.Contains(got, "real.test") || n.Outside != 3 {
		t.Errorf("got %d hosts out of scope and %s", n.Outside, got)
	}
	var others []string
	for _, o := range n.Others {
		others = append(others, fmt.Sprintf("%s %s +%d %s", o.Method, o.Address, o.Alike, o.By))
	}
	compareText(t, "the programs of other hosts", strings.Join(others, "\n"), `GET https://real.test/stats?type=${t}&k=[secret:cookie.session] +1 e2
 http://docs.test/one?a=1 +0 e1
 http://docs.test/two?a=1 +0 e1
 http://docs.test/three?a=1 +0 e1`)
	if n.MoreOthers != 2 {
		t.Errorf("got %d more", n.MoreOthers)
	}
	mustSend(t, s, SendRequest{URL: server.URL + "/api/v1/snap"})
	if got := namedOf(mustNamed(t, s, agent, SitemapRequest{}), server.URL); !strings.Contains(got, "gone  http://localhost:3002/api/v1/snap e2") {
		t.Errorf("got %s", got)
	}
	l := mustLinks(t, s, agent, ReadRequest{ID: "e2"})
	seen := false
	for _, one := range l.Code {
		seen = seen || one.Address == "http://10.0.0.7:81/api/v1/seen" && one.Inner && one.Exchange == "e3"
	}
	if !seen || len(l.Outside) != 2 {
		t.Errorf("got %+v", l)
	}

	// In the scope, it is a host like any other.
	configure(t, s, ConfigureRequest{Allowed: &[]string{"127.0.0.1", "localhost"}})
	n = mustNamed(t, s, agent, SitemapRequest{})
	if got := namedOf(n, server.URL); strings.Contains(got, "localhost") || len(n.Others) != 1 || !strings.Contains(n.Others[0].Address, "/admin/list") {
		t.Errorf("got %+v and %s", n.Others, got)
	}
}

func TestReadJSON(t *testing.T) {
	for content, want := range map[string]string{
		`{"next":"/v2/items?page=2","self":{"href":"http:\/\/a.test\/x"},"image/x":"image/jpeg","title":"North/South","at":"/Date(12)/","s":"see /a/b","tmp":"/tmp/x"}`: "link /v2/items?page=2 | link http://a.test/x",
		`{"paths":{"/users/{id}/orders":{"get":{}},"/login":{}},"servers":[{"url":"/api/v1"}]}`:                                                                         "text /users/${id}/orders | link /login | link /api/v1",
		`{"tiles":["https://a.test/t/{z}/{x}.png","https://a.test/t"],"apiUrl":"api/v3","path":"save.php","name":"a/b","load":"data/list.json","v":"1.2/3"}`:            "text https://a.test/t/${z}/${x}.png | link https://a.test/t | text api/v3 | text save.php | text data/list.json",
		"{\"href\":\"/one\"}\n{\"href\":\"/two\"}\n{\"href\":\"/one\"}\n{\"href\":\"/thr":                                                                               "link /one | link /two",
		`)]}',["/a/b","\ud800/x","//cdn","https://","/a b/c"]`:                                                                                                          "link /a/b",
	} {
		d := readJSON(content)
		var got []string
		for _, l := range d.links {
			got = append(got, "link "+l.address)
		}
		for _, m := range d.texts {
			got = append(got, "text "+m.text)
		}
		wanted := strings.Split(want, " | ")
		slices.Sort(got)
		slices.Sort(wanted)
		if !slices.Equal(got, wanted) {
			t.Errorf("%s\ngot %q\nnot %q", content, got, wanted)
		}
	}
}

// The data of an application names what it calls.
func TestNamedInData(t *testing.T) {
	s := newTest(t)
	configure(t, s, ConfigureRequest{Allowed: &[]string{"127.0.0.1"}})
	const secret = "k3v9x2q8w7r5t1y6"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/hal+json; charset=utf-8")
		if r.URL.Path == "/config.json" {
			fmt.Fprintf(w, `{"service":"http://%s/api/snap?size=1","inner":"http://localhost:3002/api/x","out":"https://out.test/x","paths":{"/users/{id}/orders":{},"/users/{id}/keys":{}},"t":"/k/%s/x.php","icon":"/a.png"}`, r.Host, secret)
		}
	}))
	t.Cleanup(server.Close)
	for _, path := range []string{"/config.json", "/users/12/orders"} {
		mustSend(t, s, SendRequest{URL: server.URL + path, Headers: []Field{{"Cookie", "session=" + secret}}})
	}
	got := namedOf(mustNamed(t, s, agent, SitemapRequest{}), server.URL)
	for _, want := range []string{"/api/snap?size=1 e1", "http://localhost:3002/api/x e1", "/users/${id}/keys e1", "/k/[secret:"} {
		if !strings.Contains(got, want) {
			t.Errorf("%s is not there: %s", want, got)
		}
	}
	if strings.Contains(got, secret) || strings.Contains(got, "out.test") || strings.Contains(got, "a.png") || strings.Contains(got, "/orders") {
		t.Errorf("got %s", got)
	}
	if l := mustLinks(t, s, agent, ReadRequest{ID: "e1"}); l.Count != 3 || l.CodeCount != 2 || l.CodeNever != 1 || l.Assets != 1 || len(l.Outside) != 1 {
		t.Errorf("got %+v", l)
	}
}
