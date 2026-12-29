package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const linksPage = `<!DOCTYPE html><html><head><title>Lab</title>
<meta name="csrf-token" content="meta-token-0123456789"><meta name="description" content="not listed">
<link rel="stylesheet" href="/style.css"><script src="/app.js"></script><script>var x = "/api/hidden";</script></head><body>
<a href="/users/12">12</a> <a href="/users/98#top">98</a> <a href='/users/7?tab=orders'>7</a>
<a href="search?q=a&amp;sort=up">search</a> <a href="/pay">pay</a> <a href="#here">here</a>
<a href="mailto:a@lab.test">mail</a> <a href="javascript:go()">go</a> <a href="http://[bad">bad</a>
<a href="https://outside.test/a">o</a> <a href="//outside.test/b">o</a>
<!-- <a href="/old/admin">old</a> <input name="nonce" value="of the comment"> -->
<noscript><a href="/plain">plain</a></noscript>
<form id="f" method="post" action="/pay" enctype="multipart/form-data">
 <input type="hidden" name="nonce" value=" a&amp;b=1 ">
 <input name="amount"><input type="checkbox" name="agree"><input type="radio" name="way" value="card"><input type="radio" name="way" value="cash" checked>
 <select name="cur"><option value="">choose</option><option selected>EUR</option><option value="usd">USD</option></select>
 <select name="first"><option value=""></option><option value="b">b</option></select>
 <textarea name="note">
two
lines</textarea></form>
<form><input name="q" value="x"><button name="go" value="1">Go</button></form>
<input form="f" name="late" value="z"><input name="alone" value="y">
</body></html>`

// newPages is a server with a page of links, whose other paths say what they received.
func newPages(t *testing.T, page string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/docs/index" {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page)
			return
		}
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, "%s %s", r.RequestURI, body)
	}))
	t.Cleanup(server.Close)
	return server
}

func mustLinks(t *testing.T, s *Service, actor string, r ReadRequest) *Links {
	t.Helper()
	r.View = "links"
	reading, err := s.Read(t.Context(), actor, r)
	if err != nil {
		t.Fatal(err)
	}
	return reading.Links
}

// linksOf writes links in short, one a line.
func linksOf(l *Links) string {
	var b strings.Builder
	short := func(address string) string { return strings.TrimPrefix(address, l.Origin) }
	for _, f := range l.Forms {
		fmt.Fprintf(&b, "%s %s %s %q %v:", f.Method, short(f.Address), f.Encoding, f.Exchange, f.Methods)
		for _, c := range f.Fields {
			fmt.Fprintf(&b, " %s/%s=%q", c.Name, c.Kind, c.Value)
			if c.Unchecked {
				b.WriteString("(off)")
			}
		}
		b.WriteByte('\n')
	}
	for _, c := range l.Loose {
		fmt.Fprintf(&b, "loose %s/%s=%q %t\n", c.Name, c.Kind, c.Value, c.Comment)
	}
	for _, a := range l.Shown {
		fmt.Fprintf(&b, "%s %q %v new%v +%d %s %t\n", short(a.Address), a.Exchange, a.Methods, a.New, a.Alike, a.Path, a.Comment)
	}
	return b.String()
}

// The links of a page are those that a browser would follow, and each one says whether
// somebody requested it. Reading them sends nothing.
func TestLinks(t *testing.T) {
	s := newTest(t)
	configure(t, s, ConfigureRequest{Allowed: &[]string{"127.0.0.1"}})
	server := newPages(t, linksPage)
	mustSend(t, s, SendRequest{URL: server.URL + "/docs/index"})
	mustSend(t, s, SendRequest{URL: server.URL + "/users/3"})
	mustSend(t, s, SendRequest{URL: server.URL + "/docs/search?q=b"})
	mustSend(t, s, SendRequest{URL: server.URL + "/pay", Method: "POST", Body: new(NewBytes([]byte("a=1")))})

	l := mustLinks(t, s, agent, ReadRequest{ID: "e1"})
	compareText(t, "the links", linksOf(l), `POST /pay multipart/form-data "e4" []: nonce/hidden=" a&b=1 " amount/text="" agree/checkbox="on"(off) way/radio="card"(off) way/radio="cash" cur/select="EUR" first/select="" note/textarea="two\nlines" late/text="z"
GET /docs/index  "e1" []: q/text="x" go/submit="1"
loose csrf-token/meta="meta-token-0123456789" false
loose nonce/text="of the comment" true
loose alone/text="y" false
/app.js "" [] new[] +0  false
/pay "" [POST] new[] +0  false
/old/admin "" [] new[] +0  true
/plain "" [] new[] +0  false
/users/12 "e2" [] new[tab] +2 /users/{id} false
/docs/search?q=a&sort=up "e3" [] new[sort] +0  false
`)
	if l.Count != 6 || l.Never != 4 || l.Assets != 1 || l.Unread != 1 || len(l.Code) != 1 || l.Code[0].Address != "/api/hidden" || l.Next != 0 || len(l.Outside) != 1 || l.Outside[0] != (OutsideHost{"outside.test", 2}) {
		t.Errorf("got %+v", l)
	}
	if got := search(t, s, SearchRequest{}); got != "e4 e3 e2 e1" {
		t.Errorf("the history is %s", got)
	}

	// All of them come, in as many answers as it takes.
	var all []string
	for from := 0; ; {
		l := mustLinks(t, s, agent, ReadRequest{ID: "e1", From: from, Length: 50})
		for _, a := range l.Shown {
			all = append(all, a.Address)
		}
		if from = l.Next; from == 0 {
			break
		}
	}
	if len(all) != 6 || !strings.HasSuffix(all[5], "/docs/search?q=a&sort=up") {
		t.Errorf("got %q", all)
	}

	for _, r := range []ReadRequest{{ID: "e2", View: "links"}, {ID: "e1", View: "links", Side: "request"}, {ID: "e1", View: "links", Grep: "a"}} {
		if _, err := s.Read(t.Context(), agent, r); kindOf(err) != KindInvalid {
			t.Errorf("%+v: got %v", r, err)
		}
	}
}

// An address goes by the base of the page, an empty action does not, and a secret in an
// address stays hidden: nobody can tell then if it was requested.
func TestLinksOfAMaskedPage(t *testing.T) {
	s := newTest(t)
	const secret = "session-0123456789-abcdef"
	server := newPages(t, `<html><base href="/app/v2/"><a href="list">l</a><a href="`+secret+`/a">s</a><a href="/x?k=`+secret+`">k</a>
<form method="post"><input type="hidden" name="s" value="`+secret+`"></form></html>`)
	mustSend(t, s, SendRequest{URL: server.URL + "/docs/index", Headers: []Field{mustField(t, "Cookie: session="+secret)}})
	l := mustLinks(t, s, agent, ReadRequest{ID: "e1"})
	compareText(t, "the links", linksOf(l), `POST /docs/index  "" [GET]: s/hidden="[secret:cookie.session]"
/app/v2/list "" [] new[] +0  false
/x?k=[secret:cookie.session] "" [] new[] +0  false
/app/v2/[secret:cookie.session]/a "" [] new[] +0  false
`)
	if !l.Shown[2].Hidden || l.Never != 2 {
		t.Errorf("got %+v", l)
	}
	if got := linksOf(mustLinks(t, s, Owner, ReadRequest{ID: "e1"})); !strings.Contains(got, "/app/v2/"+secret+"/a") {
		t.Errorf("the owner reads %s", got)
	}
}

func mustField(t *testing.T, line string) Field {
	t.Helper()
	f, err := ParseField(line)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// The value of a field of a page goes in a request without being read, and to its own host
// only. It works for one that an identity declares, which hides it in every page.
func TestFieldOfAPage(t *testing.T) {
	s := newTest(t)
	server := newPages(t, linksPage)
	mustSend(t, s, SendRequest{URL: server.URL + "/docs/index"})
	mustConfigure(t, s, ConfigureRequest{Identities: []IdentityRequest{{Name: "bob", From: "e1", Take: []string{"field.csrf-token"}}}})
	read := func(actor string, r ReadRequest) string {
		reading, err := s.Read(t.Context(), actor, r)
		if err != nil {
			t.Fatal(err)
		}
		if r.Side == sideRequest {
			return shown(reading.Request.Body)
		}
		return shown(reading.Response.Body)
	}
	if got := read(agent, ReadRequest{ID: "e1", View: "body"}); !strings.Contains(got, `content="[secret:bob.token.csrf-token]"`) {
		t.Errorf("the page reads %s", got)
	}

	send := func(url, body string) (*Sequence, error) {
		return s.Send(t.Context(), agent, SendRequest{URL: url, Method: "POST", Body: new(NewBytes([]byte(body)))})
	}
	if _, err := send(server.URL+"/pay", "a={{e1.field.csrf-token}}&b={{e1.field.way}}"); err != nil {
		t.Fatal(err)
	}
	if got := read(Owner, ReadRequest{ID: "e2", Side: "request", View: "body"}); got != "a=meta-token-0123456789&b=cash" {
		t.Errorf("sent %q", got)
	}
	// In an edit, it is encoded for its place.
	mustReplay(t, s, ReplayRequest{ID: "e2", Edits: edits(t, `{"op":"set","part":"form","name":"a","value":"{{e1.field.nonce}}"}`)})
	if got := read(Owner, ReadRequest{ID: "e3", Side: "request", View: "body"}); got != "a=%20a%26b%3D1%20&b=cash" {
		t.Errorf("sent %q", got)
	}

	other := strings.Replace(server.URL, "127.0.0.1", "localhost", 1)
	for body, want := range map[string]string{
		"{{e1.field.none}}": "nothing is named", "{{e2.field.a}}": "nothing is named", "{{e9.field.a}}": "does not exist",
	} {
		if _, err := send(server.URL+"/pay", body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", body, err)
		}
	}
	if _, err := send(other+"/pay", "{{e1.field.nonce}}"); err == nil || !strings.Contains(err.Error(), "it belongs to 127.0.0.1") {
		t.Errorf("got %v", err)
	}
}

// A page may be made to cost a lot: its reading stays short.
func TestLinksOfAHostilePage(t *testing.T) {
	s := newTest(t)
	var many, names, forms strings.Builder
	for i := range 200_000 {
		fmt.Fprintf(&many, `<a href="/p%d?a%d">`, i, i)
		fmt.Fprintf(&names, "&n%d", i)
		if i < 100_000 {
			fmt.Fprintf(&forms, "<form><input name=a%d>", i)
		}
	}
	for name, page := range map[string]string{
		"links":    many.String(),
		"names":    `<a href="/x?` + names.String() + `">`,
		"option":   "<select name=a><option>" + strings.Repeat("a<b>", 1_000_000),
		"comments": strings.Repeat("<!-- <a href=/x> -->", 200_000),
		"forms":    forms.String(),
		"alike":    strings.Repeat("<form><input name=a form=b>", 100_000),
		"bases":    strings.Repeat("<base href=http://a/>", 100_000) + "<a href=%zz><a href=//><a href=http://a:b/>",
		"cut":      `<a href="/x`,
	} {
		server := newPages(t, page)
		id := mustSend(t, s, SendRequest{URL: server.URL + "/docs/index"}).Exchanges[0].ID
		start := time.Now()
		l := mustLinks(t, s, agent, ReadRequest{ID: id})
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("%s: %s", name, took)
		}
		if name == "links" && (l.Count != maxAddresses || l.Left != 200_000-maxAddresses || l.Next == 0) {
			t.Errorf("got %d links, %d left, next %d", l.Count, l.Left, l.Next)
		}
		if name == "forms" && l.MoreForms == 0 {
			t.Error("no form is left")
		}
		if name == "alike" && (len(l.Forms) != 1 || l.Forms[0].Alike != 99_999 || l.MoreForms != 0) {
			t.Errorf("got %d forms, and %d more", len(l.Forms), l.MoreForms)
		}
	}
}

// A menu that goes somewhere has its addresses in the values of its options. Forms with the
// same fields are one.
func TestLinksOfMenus(t *testing.T) {
	s := newTest(t)
	configure(t, s, ConfigureRequest{Allowed: &[]string{"127.0.0.1"}})
	menu := `<form><select name=menu2><option value="/loop?set=a&day=1">1</option><option value="/loop?set=b&day=2" selected>2</option>
<option value="/">home</option><option value="12/31">31</option><option value="red">red</option><option>/text</option><option value="http://outside.test/x">x</option></select></form>`
	server := newPages(t, menu+menu+`<form><select name=menu2><option value=" /other "></select><input name=more></form>`)
	mustSend(t, s, SendRequest{URL: server.URL + "/docs/index"})
	l := mustLinks(t, s, agent, ReadRequest{ID: "e1"})
	compareText(t, "the links", linksOf(l), `GET /docs/index  "e1" []: menu2/select="/loop?set=b&day=2"
GET /docs/index  "e1" []: menu2/select=" /other " more/text=""
/loop?set=a&day=1 "" [] new[] +1 /loop false
/other "" [] new[] +0  false
`)
	if len(l.Forms) != 2 || l.Forms[0].Alike != 1 || l.Forms[1].Alike != 0 || len(l.Outside) != 1 {
		t.Errorf("got %+v", l)
	}
}
