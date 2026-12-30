package service

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// A request made from a URL looks like one of a browser, those of its own headers first.
// Exact bytes, a replay and a sequence are left alone.
func TestDefaultHeaders(t *testing.T) {
	s, l := newTest(t), newLab(t, response("", "ok"))
	sent := func(r SendRequest) string {
		t.Helper()
		before := len(l.bytes())
		mustSend(t, s, r)
		return l.bytes()[before:]
	}
	host := fmt.Sprintf("Host: 127.0.0.1:%d\r\n", l.Port)
	first := sent(SendRequest{URL: l.url("/a")})
	if !strings.HasPrefix(first, "GET /a HTTP/1.1\r\n"+host+"User-Agent: Mozilla/5.0 (") || !strings.Contains(first, " Chrome/") ||
		!strings.Contains(first, "\r\nAccept: text/html,") || !strings.Contains(first, "\r\nAccept-Encoding: gzip, deflate, br, zstd\r\n") || !strings.HasSuffix(first, "\r\nAccept-Language: en-US,en;q=0.9\r\n\r\n") {
		t.Errorf("got %q", first)
	}
	own := sent(SendRequest{URL: l.url("/b"), Headers: []Field{{"user-agent", "mine"}, {"ACCEPT", ""}, {"X", "1"}}})
	if want := "GET /b HTTP/1.1\r\n" + host + "Accept-Encoding: gzip, deflate, br, zstd\r\nAccept-Language: en-US,en;q=0.9\r\nuser-agent: mine\r\nACCEPT: \r\nX: 1\r\n\r\n"; own != want {
		t.Errorf("got  %q\nwant %q", own, want)
	}
	const exact = "GET /c HTTP/1.1\r\nHost: a\r\n\r\n"
	if got := sent(rawRequest(l.Target, exact)); got != exact {
		t.Errorf("exact bytes became %q", got)
	}
	before := len(l.bytes())
	if _, err := s.Replay(t.Context(), Owner, ReplayRequest{ID: "e3"}); err != nil || l.bytes()[before:] != exact {
		t.Errorf("a replay sent %q, %v", l.bytes()[before:], err)
	}

	// The owner's list replaces the other, and may start from it.
	c := configure(t, s, ConfigureRequest{Headers: &[]string{"default", "User-Agent: tester", "X-Program: someone"}})
	if !slices.Equal(c.Headers, []string{"default", "User-Agent: tester", "X-Program: someone"}) {
		t.Errorf("got %q", c.Headers)
	}
	if got := sent(SendRequest{URL: l.url("/d")}); !strings.HasPrefix(got, "GET /d HTTP/1.1\r\n"+host+"User-Agent: tester\r\nAccept: ") || !strings.HasSuffix(got, "\r\nX-Program: someone\r\n\r\n") {
		t.Errorf("got %q", got)
	}
	configure(t, s, ConfigureRequest{Headers: &[]string{}})
	if got := sent(SendRequest{URL: l.url("/e")}); got != "GET /e HTTP/1.1\r\n"+host+"\r\n" {
		t.Errorf("got %q", got)
	}
}

// The list is kept with its project, and one that was emptied stays empty.
func TestDefaultHeadersAreKept(t *testing.T) {
	s := newTest(t)
	open := func(name string, want ...string) {
		t.Helper()
		if _, err := s.Open(name, MayCreate); err != nil {
			t.Fatal(err)
		}
		if c := configure(t, s, ConfigureRequest{}); !slices.Equal(c.Headers, want) {
			t.Errorf("%s: got %q, want %q", name, c.Headers, want)
		}
	}
	for _, list := range [][]string{{}, {"X-A: 1"}} {
		configure(t, s, ConfigureRequest{Headers: &list})
		open("other", "default")
		open("test", list...)
	}
}

func TestInvalidDefaultHeaders(t *testing.T) {
	s := newTest(t)
	for _, wrong := range []string{"", "no colon", ":path: /", "A B: 1", ": 1", "X: a\r\nY: b", "Host: a", "content-length: 1", "Transfer-Encoding: chunked", "Cookie: a=b", "AUTHORIZATION: Bearer a", "Proxy-Authorization: a", "X: {{oob}}"} {
		if _, err := s.Configure(t.Context(), Owner, ConfigureRequest{Headers: &[]string{"default", wrong}}); kindOf(err) != KindInvalid {
			t.Errorf("%q: got %v", wrong, err)
		}
	}
	if c := configure(t, s, ConfigureRequest{}); !slices.Equal(c.Headers, []string{"default"}) {
		t.Errorf("a refusal changed the headers to %q", c.Headers)
	}
}
