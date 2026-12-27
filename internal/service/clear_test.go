package service

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// The number of an account is in a cookie and in the addresses: an agent that tests who
// may read what needs it.
func TestCommonWordsAreRead(t *testing.T) {
	s := newTest(t)
	l := newLab(t, response("Set-Cookie: theme=default; Path=/\r\n", "user 100002 has the default theme"))
	one := mustSend(t, s, rawRequest(l.Target, "GET /users/100002 HTTP/1.1\r\nHost: a\r\nCookie: uid=100002; session=sunflower\r\n\r\n"))
	other := newLab(t, response("Set-Cookie: theme=contrast; Path=/\r\n", "sunflower"))
	mustSend(t, s, rawRequest(other.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))

	if path := one.Exchanges[0].Path; path != "/users/100002" {
		t.Fatalf("got %q", path)
	}
	found, err := s.Search(t.Context(), agent, SearchRequest{Path: "100002", Text: "the default theme"})
	if err != nil || len(found.Exchanges) != 1 || found.Exchanges[0].Path != "/users/100002" {
		t.Errorf("got %+v, %v", found, err)
	}
	read, err := s.Read(t.Context(), agent, ReadRequest{ID: "e1"})
	if err != nil {
		t.Fatal(err)
	}
	if head := shown(read.Request.Head); !strings.Contains(head, "GET /users/100002 ") || !strings.Contains(head, "Cookie: uid=[secret:cookie.uid]; session=[secret:cookie.session]") {
		t.Errorf("got %s", head)
	}
	if head, body := shown(read.Response.Head), shown(read.Response.Body); !strings.Contains(head, "theme=[secret:cookie.theme];") || body != "user 100002 has the default theme" {
		t.Errorf("got %s\n%s", head, body)
	}
	if read, err = s.Read(t.Context(), agent, ReadRequest{ID: "e2", View: "body"}); err != nil || shown(read.Response.Body) != "[secret:cookie.session]" {
		t.Errorf("got %+v, %v", read, err)
	}
	c, err := s.Compare(t.Context(), agent, CompareRequest{ID: "e1", With: "e2"})
	if err != nil {
		t.Fatal(err)
	}
	if got := differences(c.Headers); !strings.Contains(got, "set-cookie -theme=[secret:cookie.theme]; Path=/ +theme=[secret:cookie.theme#2]; Path=/") {
		t.Errorf("got %s", got)
	}
	har := filepath.Join(t.TempDir(), "agent.har")
	if _, err := s.ExportHAR(t.Context(), agent, HARRequest{File: har}); err != nil {
		t.Fatal(err)
	}
	cookies := 0
	for _, e := range readHAR(t, har).Log.Entries {
		for _, c := range append(e.Request.Cookies, e.Response.Cookies...) {
			cookies++
			if !strings.HasPrefix(c.Value, "[secret:cookie."+c.Name) {
				t.Errorf("got %+v", c)
			}
		}
		for _, h := range append(e.Request.Headers, e.Response.Headers...) {
			if strings.Contains(h.Value, "uid=1") || strings.Contains(h.Value, "theme=d") || strings.Contains(h.Value, "theme=c") {
				t.Errorf("got %+v", h)
			}
		}
	}
	if cookies != 4 {
		t.Errorf("the file has %d cookies", cookies)
	}
	file := exported(t, s, agent)
	if strings.Contains(file, "uid=100002") || strings.Contains(file, "theme=default") || strings.Contains(file, "sunflower") || !strings.Contains(file, "has the default theme") {
		t.Error("the copy has the cookies, or lost the page")
	}
}

// The owner lets an agent read the secrets, and takes that back, while it works.
func TestAgentInClear(t *testing.T) {
	s, err := New(Options{Dir: t.TempDir(), InClear: func(actor string) bool { return actor == agent }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Stop() })
	if _, err := s.Open("test", MayCreate); err != nil {
		t.Fatal(err)
	}
	const session = "0123456789abcdef"
	l := newLab(t, response("Set-Cookie: session="+session+"\r\n", "you are "+session))
	mustSend(t, s, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\nCookie: session="+session+"\r\n\r\n"))
	const other = "agent:other"
	for actor, clear := range map[string]bool{agent: true, other: false, "": false, "proxy": false} {
		read, err := s.Read(t.Context(), actor, ReadRequest{ID: "e1"})
		if err != nil {
			t.Fatal(err)
		}
		data, err := s.Raw(t.Context(), actor, "e1", "request", 0)
		if err != nil {
			t.Fatal(err)
		}
		found, err := s.Search(t.Context(), actor, SearchRequest{Text: session})
		if err != nil {
			t.Fatal(err)
		}
		for what, got := range map[string]bool{
			"head": strings.Contains(shown(read.Request.Head), session), "body": strings.Contains(shown(read.Response.Body), session),
			"raw": strings.Contains(string(data.Data), session), "search": len(found.Exchanges) == 1, "export": strings.Contains(exported(t, s, actor), session),
		} {
			if got != clear {
				t.Errorf("%q, %s: in clear %v, want %v", actor, what, got, clear)
			}
		}
	}
	// It stays an agent in all the rest.
	followed(t, s, agent, "search", SearchRequest{}, s.Search)
	followed(t, s, other, "search", SearchRequest{}, s.Search)
	a := activity(t, s, ActivityRequest{})
	if len(a.Agents) != 2 || len(a.Calls) != 2 {
		t.Fatalf("got %+v", a)
	}
	for _, one := range a.Agents {
		if one.InClear != (one.Actor == agent) {
			t.Errorf("got %+v", one)
		}
	}
	if _, err := s.Release(t.Context(), agent, ReleaseRequest{}); err == nil {
		t.Error("a breakpoint is the owner's")
	}
}

// The owner takes the clear reading back while a call runs: its answer hides the secrets.
func TestAgentMaskedDuringCall(t *testing.T) {
	const session = "0123456789abcdef"
	var clear atomic.Bool
	reads := func(actor string) bool { return actor == agent && clear.Load() }
	s, err := New(Options{Dir: t.TempDir(), InClear: func(actor string) bool { return reads(actor) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Stop() })
	if _, err := s.Open("test", MayCreate); err != nil {
		t.Fatal(err)
	}
	target := server(t, func(conn net.Conn) {
		if _, err := http.ReadRequest(bufio.NewReader(conn)); err != nil {
			return
		}
		clear.Store(false) // while the target thinks
		conn.Write([]byte(response("Set-Cookie: session="+session+"\r\n", "you are "+session)))
	})
	hidden := func(what string, answer any, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if text, err := json.Marshal(answer); err != nil || strings.Contains(string(text), session) || !strings.Contains(string(text), "[secret:cookie.session]") {
			t.Errorf("%s: got %s, %v", what, text, err)
		}
	}
	clear.Store(true)
	sent, err := s.Send(t.Context(), agent, rawRequest(target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	hidden("send", sent, err)
	clear.Store(true)
	replay, err := s.Replay(t.Context(), agent, ReplayRequest{ID: "e1"})
	hidden("replay", replay, err)

	// In clear when the call starts, and no more when it answers.
	asked := 0
	reads = func(actor string) bool { asked++; return asked == 1 }
	read, err := s.Read(t.Context(), agent, ReadRequest{ID: "e1"})
	hidden("read", read, err)
}

// What a call began with holds the other way: one that hides the secrets does so until its
// end, with those that come meanwhile, and an export that began in clear stays so.
func TestAgentUnmaskedDuringCall(t *testing.T) {
	const session = "0123456789abcdef"
	asked, first := 0, false // what the first answer is, and the others are not
	s, err := New(Options{Dir: t.TempDir(), InClear: func(string) bool { asked++; return (asked == 1) == first }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Stop() })
	if _, err := s.Open("test", MayCreate); err != nil {
		t.Fatal(err)
	}
	l := newLab(t, response("Set-Cookie: session="+session+"\r\n", "you are "+session))
	sent, err := s.Send(t.Context(), agent, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := shown(sent.Exchanges[0].Body); got != "you are [secret:cookie.session]" {
		t.Errorf("in clear in the middle: got %q", got)
	}
	asked, first = 0, true
	if file := exported(t, s, agent); !strings.Contains(file, session) {
		t.Error("the copy has not the session")
	}
}
