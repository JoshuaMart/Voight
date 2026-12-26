package service

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/JoshuaMart/voight/engine"
)

// The secrets of the two accounts of the shop.
const (
	aliceSession = "alice-session-0123456789"
	bobSession   = "bob-session-9876543210"
	bobKey       = "bob-api-key-abcdef123456"
	bobToken     = "bob-token-in-a-body-42"
)

// newShop is a site with sessions, where /order has no access control, /mine has one,
// and /login gives what an account needs.
func newShop(t *testing.T) (*httptest.Server, func(...string) SendRequest) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := ""
		if c, err := r.Cookie("session"); err == nil {
			user = map[string]string{aliceSession: "alice", bobSession: "bob"}[c.Value]
		}
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/login":
			http.SetCookie(w, &http.Cookie{Name: "session", Value: bobSession})
			http.SetCookie(w, &http.Cookie{Name: "lang", Value: "fr"})
			w.Header().Set("X-Api-Key", bobKey)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"user":"bob","auth":{"csrf":%q}}`, bobToken)
		case r.URL.Path == "/echo":
			fmt.Fprintf(w, "%s %s\n%v\n%s", r.Method, r.RequestURI, r.Header, body)
		case user == "":
			http.Redirect(w, r, "/login", http.StatusFound)
		case r.URL.Path == "/renew":
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "renewed-" + user + "-0123456"})
		case r.URL.Path == "/mine" && user != "alice":
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, "this order is not yours")
		default:
			io.WriteString(w, "order 7 of alice: a red bicycle")
		}
	}))
	t.Cleanup(server.Close)
	return server, func(with ...string) SendRequest {
		r := SendRequest{URL: server.URL + with[0]}
		for _, h := range with[1:] {
			f, err := ParseField(h)
			if err != nil {
				t.Fatal(err)
			}
			r.Headers = append(r.Headers, f)
		}
		return r
	}
}

func mustConfigure(t *testing.T, s *Service, r ConfigureRequest) *Configuration {
	t.Helper()
	c, err := s.Configure(t.Context(), agent, r)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func mustReplay(t *testing.T, s *Service, r ReplayRequest) *Replay {
	t.Helper()
	answer, err := s.Replay(t.Context(), agent, r)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

// The test of access control: one call, three accounts, and no value seen.
func TestReplayAsSeveral(t *testing.T) {
	s := newTest(t)
	_, request := newShop(t)
	mustSend(t, s, request("/order", "Cookie: lang=en; session="+aliceSession))
	mustSend(t, s, request("/mine", "Cookie: lang=en; session="+aliceSession))
	mustSend(t, s, request("/login"))
	c := mustConfigure(t, s, ConfigureRequest{Identities: []IdentityRequest{
		{Name: "alice", From: "e1", Take: []string{"cookie.session"}},
		{Name: "bob", From: "e3", Take: []string{"set-cookie.session", "response-header.X-Api-Key", "json.auth.csrf"}},
	}})
	if text, _ := json.Marshal(c); strings.Contains(string(text), "session-") || len(c.Identities) != 2 {
		t.Errorf("got %s", text)
	}
	if b := c.Identities[1]; !slices.Equal(b.Cookies, []string{"session"}) || !slices.Equal(b.Headers, []string{"X-Api-Key"}) || !slices.Equal(b.Tokens, []string{"csrf"}) || b.From[0] != "e3" || b.Hosts[0] != "127.0.0.1" {
		t.Errorf("got %+v", b)
	}

	statuses := func(id string) (all []int, same []bool) {
		answer := mustReplay(t, s, ReplayRequest{ID: id, As: []string{"alice", "bob", Anonymous}})
		if len(answer.Accounts) != 3 || answer.Sequence != nil {
			t.Fatalf("got %+v", answer)
		}
		for _, a := range answer.Accounts {
			all = append(all, a.Replay.Exchanges[0].Status)
			same = append(same, a.Replay.Comparison.SameBody)
		}
		if a := answer.Accounts[0].Replay.As; !a.Same {
			t.Errorf("got %+v", a)
		}
		if a := answer.Accounts[2].Replay.As; a.Doubt != "" || !slices.Equal(a.Removed, []string{"cookie session"}) || !slices.Equal(a.Cookies, []string{"lang"}) {
			t.Errorf("got %+v", a)
		}
		return all, same
	}
	if all, same := statuses("e1"); !slices.Equal(all, []int{200, 200, 302}) || !slices.Equal(same, []bool{true, true, false}) {
		t.Errorf("got %v %v", all, same)
	}
	if all, _ := statuses("e2"); !slices.Equal(all, []int{200, 403, 302}) {
		t.Errorf("got %v", all)
	}

	// What left is what was meant to.
	sent, _, _ := raw(t, s, "e5", "request", 0)
	if !strings.Contains(string(sent), "Cookie: lang=en; session="+bobSession+"\r\n") || !strings.Contains(string(sent), "X-Api-Key: "+bobKey+"\r\n") {
		t.Errorf("sent %q", sent)
	}
	if sent, _, _ := raw(t, s, "e6", "request", 0); !strings.Contains(string(sent), "Cookie: lang=en\r\n") {
		t.Errorf("sent %q", sent)
	}

	// The labels have the names of the accounts, before and after they existed.
	reading, err := s.Read(t.Context(), agent, ReadRequest{ID: "e3"})
	if err != nil {
		t.Fatal(err)
	}
	text, _ := json.Marshal(reading)
	for _, label := range []string{"[secret:bob.cookie.session]", "[secret:bob.header.x-api-key]", "[secret:bob.token.csrf]"} {
		if !strings.Contains(string(text), label) {
			t.Errorf("no %s in %s", label, text)
		}
	}
	for _, actor := range []string{agent} {
		file := exported(t, s, actor)
		for _, secret := range []string{aliceSession, bobSession, bobKey, bobToken} {
			if strings.Contains(file, secret) {
				t.Errorf("the copy has %s", secret)
			}
		}
	}
}

// Tokens and headers of every form, with the lengths that follow.
func TestReplayAsInBodies(t *testing.T) {
	s := newTest(t)
	server, _ := newShop(t)
	mustConfigure(t, s, ConfigureRequest{Identities: []IdentityRequest{{
		Name: "bob", Hosts: []string{"127.0.0.1"}, Cookies: []string{"session=" + bobSession}, Headers: []string{"Authorization: Bearer " + bobKey},
		Tokens: []string{`csrf=a "b"&c=d/é`},
	}}})
	const value = `a "b"&c=d/é`
	for name, test := range map[string]struct{ kind, body, want string }{
		"form": {"application/x-www-form-urlencoded", "a=1&csrf=old&b=2", "a=1&csrf=" + url.QueryEscape(value) + "&b=2"},
		"json": {"application/json", `{"a":[{"csrf":"old"}], "csrf" : 1}`, `{"a":[{"csrf":"a \"b\"&c=d/é"}], "csrf" : "a \"b\"&c=d/é"}`},
	} {
		body := NewBytes([]byte(test.body))
		first := mustSend(t, s, SendRequest{URL: server.URL + "/echo?csrf=old&x=1", Headers: []Field{{"Authorization", "Basic YWxpY2U6cGFzc3dvcmQ="}, {"X-Last", "1"}, {"Content-Type", test.kind}}, Body: &body})
		answer := mustReplay(t, s, ReplayRequest{ID: first.Exchanges[0].ID, As: []string{"bob"}, Edits: edits(t, `{"op":"set","part":"query","name":"x","value":"{{bob.cookie}}"}`)})
		sent, _, _ := raw(t, s, answer.Exchanges[0].ID, "request", 0)
		head, content, _ := strings.Cut(string(sent), "\r\n\r\n")
		got := strings.ReplaceAll(content, "%20", "+")
		if got != test.want {
			t.Errorf("%s: sent %q, want %q", name, got, test.want)
		}
		// Authorization keeps its place, and the cookies come last.
		if !strings.Contains(head, "Authorization: Bearer "+bobKey+"\r\nX-Last: 1\r\n") || !strings.Contains(head, "Cookie: session="+bobSession) || !strings.Contains(head, "Content-Length: "+strconv.Itoa(len(content))) || !strings.Contains(head, "x=session%3D"+bobSession) {
			t.Errorf("%s: sent %q", name, head)
		}
		if text, _ := json.Marshal(answer); strings.Contains(string(text), bobSession) || strings.Contains(string(text), bobKey) || strings.Contains(string(text), "{{~") {
			t.Errorf("%s: got %s", name, text)
		}
	}
}

func TestIdentityWarnings(t *testing.T) {
	s := newTest(t)
	_, request := newShop(t)
	mustSend(t, s, request("/renew", "Cookie: session="+aliceSession+"; PHPSESSID=abcdefabcdef; XSRF-TOKEN=0123456789"))
	mustConfigure(t, s, ConfigureRequest{Identities: []IdentityRequest{
		{Name: "bob", Hosts: []string{"127.0.0.1"}, Cookies: []string{"session=" + bobSession}},
		{Name: "old", Hosts: []string{"127.0.0.1"}, Cookies: []string{"session=an-expired-session"}},
	}})
	bob := mustReplay(t, s, ReplayRequest{ID: "e1", As: []string{"bob"}})
	if a := bob.As; !slices.Equal(a.Renewed, []string{"session"}) || !slices.Equal(a.Suspects, []string{"cookie PHPSESSID"}) || !slices.Equal(a.CSRF, []string{"cookie XSRF-TOKEN"}) || a.Doubt != "" {
		t.Errorf("got %+v", a)
	}
	if a := mustReplay(t, s, ReplayRequest{ID: "e1", As: []string{"old"}}).As; a.Doubt == "" {
		t.Errorf("got %+v", a)
	}
	// The new value has the label of the account.
	reading, err := s.Read(t.Context(), agent, ReadRequest{ID: "e2", Side: "response", View: "head"})
	if err != nil {
		t.Fatal(err)
	}
	if text := *reading.Response.Head.Content.Text; !strings.Contains(text, "session=[secret:bob.cookie.session#2]") {
		t.Errorf("got %q", text)
	}
}

func TestIdentityErrors(t *testing.T) {
	s := newTest(t)
	server, request := newShop(t)
	mustSend(t, s, request("/order", "Cookie: session="+aliceSession+"; empty="))
	mustConfigure(t, s, ConfigureRequest{Identities: []IdentityRequest{
		{Name: "bob", Hosts: []string{"elsewhere.test"}, Cookies: []string{"session=" + bobSession}},
		{Name: "alice", From: "e1", Take: []string{"cookie"}},
	}})
	for name, test := range map[string]struct {
		request IdentityRequest
		want    string
	}{
		"name":         {IdentityRequest{Name: "Bob"}, "cannot name an identity"},
		"reserved":     {IdentityRequest{Name: "e12"}, "means something else"},
		"an answer":    {IdentityRequest{Name: "undeclared"}, "means something else"},
		"nothing":      {IdentityRequest{Name: "eve", Hosts: []string{"a.test"}}, "has no cookie, no header and no token"},
		"no host":      {IdentityRequest{Name: "eve", Cookies: []string{"a=bcdefgh"}}, "give the hosts"},
		"empty":        {IdentityRequest{Name: "eve", From: "e1", Take: []string{"cookie.empty"}}, "is empty"},
		"absent":       {IdentityRequest{Name: "eve", From: "e1", Take: []string{"cookie.nope"}}, "no such cookie"},
		"another site": {IdentityRequest{Name: "eve", Hosts: []string{"evil.test"}, From: "e1", Take: []string{"cookie.session"}}, "another site"},
		"moved":        {IdentityRequest{Name: "alice", Hosts: []string{"evil.test"}}, "another site"},
		"label":        {IdentityRequest{Name: "eve", Hosts: []string{"a.test"}, Cookies: []string{"a=[secret:cookie.session]"}}, "cannot read"},
		"line break":   {IdentityRequest{Name: "eve", Hosts: []string{"a.test"}, Headers: []string{"X-A: a\r\nX-B: c"}}, "line break"},
		"remove":       {IdentityRequest{Name: "bob", Remove: []string{"cookie.nope"}}, "has no cookie.nope"},
	} {
		_, err := s.Configure(t.Context(), agent, ConfigureRequest{Identities: []IdentityRequest{test.request}})
		if kindOf(err) != KindInvalid || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), aliceSession) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	for name, test := range map[string]struct {
		request ReplayRequest
		want    string
	}{
		"unknown":      {ReplayRequest{ID: "e1", As: []string{"eve"}}, "no identity is named"},
		"another host": {ReplayRequest{ID: "e1", As: []string{"alice", "bob"}}, "belongs to elsewhere.test"},
		"twice":        {ReplayRequest{ID: "e1", As: []string{"alice", "alice"}}, "given twice"},
		"raw":          {ReplayRequest{ID: "e1", As: []string{"alice"}, Raw: new(Bytes)}, "raw bytes"},
	} {
		if _, err := s.Replay(t.Context(), agent, test.request); kindOf(err) != KindInvalid || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if _, err := s.Send(t.Context(), agent, SendRequest{URL: server.URL + "/{{bob.cookie}}"}); err == nil || !strings.Contains(err.Error(), "belongs to elsewhere.test") {
		t.Errorf("got %v", err)
	}
	if found := search(t, s, SearchRequest{}); found != "e1" {
		t.Errorf("sent %s", found)
	}
	// An account that is removed is no longer used, and its values stay hidden.
	c := mustConfigure(t, s, ConfigureRequest{RemoveIdentities: []string{"alice"}, History: true})
	if len(c.Identities) != 1 || !strings.HasPrefix(c.Changes[0].Name, "identity ") {
		t.Errorf("got %+v", c)
	}
	if reading, err := s.Read(t.Context(), agent, ReadRequest{ID: "e1", Side: "request", View: "head"}); err != nil || strings.Contains(*reading.Request.Head.Content.Text, aliceSession) {
		t.Errorf("got %+v, %v", reading, err)
	}
}

// The same in HTTP/2, where the cookies may be in several fields.
func TestReplayAsInHTTP2(t *testing.T) {
	s := newTest(t)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%q %s %s", r.Header["Cookie"], r.Header.Get("Content-Length"), body)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	body := NewBytes([]byte("csrf=x"))
	mustSend(t, s, SendRequest{
		URL: server.URL + "/", Protocol: engine.ProtocolHTTP2, Body: &body,
		Headers: []Field{{"cookie", "lang=en"}, {"cookie", "session=" + aliceSession}, {"content-type", "application/x-www-form-urlencoded"}},
	})
	mustConfigure(t, s, ConfigureRequest{Identities: []IdentityRequest{{Name: "bob", Hosts: []string{"127.0.0.1"}, Cookies: []string{"session=" + bobSession}, Tokens: []string{"csrf=" + bobToken}}}})
	answer := mustReplay(t, s, ReplayRequest{ID: "e1", As: []string{"bob"}})
	reading, err := s.Read(t.Context(), Owner, ReadRequest{ID: answer.Exchanges[0].ID, Side: "response", View: "body"})
	if err != nil {
		t.Fatal(err)
	}
	got := *reading.Response.Body.Content.Text
	if want := fmt.Sprintf("%q %d csrf=%s", []string{"lang=en; session=" + bobSession}, len("csrf="+bobToken), bobToken); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Values that nobody expects: repeated, not UTF-8, very long, or shared by two accounts.
func TestOddIdentities(t *testing.T) {
	s := newTest(t)
	server, _ := newShop(t)
	long := strings.Repeat("0123456789abcdef", 1<<10)
	const binary = "\xff\xfe-binary-\x80"
	first := mustSend(t, s, rawRequest(Target{Scheme: "http", Host: "127.0.0.1", Port: server.Listener.Addr().(*net.TCPAddr).Port}, "GET /echo HTTP/1.1\r\nHost: a\r\nCookie: sid=one-value-of-sid; lang=en; sid=two-value-of-sid\r\nX-Key: "+binary+"\r\n\r\n"))
	id := first.Exchanges[0].ID

	// Which of the two is meant is not guessed.
	if _, err := s.Configure(t.Context(), agent, ConfigureRequest{Identities: []IdentityRequest{{Name: "eve", From: id, Take: []string{"cookie.sid"}}}}); err == nil || strings.Contains(err.Error(), "one-value") {
		t.Errorf("got %v", err)
	}
	c := mustConfigure(t, s, ConfigureRequest{Identities: []IdentityRequest{
		{Name: "bob", From: id, Take: []string{"header.X-Key"}, Cookies: []string{"sid=" + long}},
		{Name: "carol", Hosts: []string{"127.0.0.1"}, Cookies: []string{"sid=" + long}},
	}})
	if w := c.Identities[1].Warnings; len(w) != 1 || !strings.Contains(w[0], "same value as one of bob") {
		t.Errorf("got %q", w)
	}
	for _, name := range []string{"bob", "carol"} {
		answer := mustReplay(t, s, ReplayRequest{ID: id, As: []string{name}})
		sent, _, _ := raw(t, s, answer.Exchanges[0].ID, "request", 0)
		// One cookie stays, and the bytes of the header are those of the original.
		if !strings.Contains(string(sent), "Cookie: sid="+long+"; lang=en\r\n") {
			t.Errorf("%s: sent %.200q", name, sent)
		}
		if has := strings.Contains(string(sent), "X-Key: "+binary+"\r\n"); has != (name == "bob") {
			t.Errorf("%s: sent %.200q", name, sent[len(sent)-60:])
		}
		// The first account that has the value names it, wherever the answer is cut.
		text, _ := json.Marshal(answer)
		if strings.Contains(string(text), long[:32]) || strings.Contains(string(text), "binary") {
			t.Errorf("%s: got %.600s", name, text)
		}
	}
	reading, err := s.Read(t.Context(), agent, ReadRequest{ID: "e3", Side: "response", View: "body"})
	if err != nil {
		t.Fatal(err)
	}
	if text := *reading.Response.Body.Content.Text; !strings.Contains(text, "[secret:bob.cookie.sid]") || strings.Contains(text, long[:32]) {
		t.Errorf("got %.300q", text)
	}
}
