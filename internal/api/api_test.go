package api

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/JoshuaMart/voight/internal/service"
)

func newServer(t *testing.T) http.Handler {
	h, _ := newServerOf(t)
	return h
}

func newServerOf(t *testing.T) (http.Handler, *service.Service) {
	t.Helper()
	s, err := service.New(service.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open("test", service.MayCreate); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Stop() })
	site := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "the page") })
	return New(s, 8484, func(token string) (string, bool) {
		if token == "agent-token" {
			return service.AgentPrefix + "bob", true
		}
		return service.Owner, token == "secret"
	}, site), s
}

func post(h http.Handler, change func(*http.Request), path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/"+path, strings.NewReader(body))
	r.Host = "127.0.0.1:8484"
	r.Header.Set("Authorization", "Bearer secret")
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestProtection(t *testing.T) {
	h := newServer(t)
	for name, test := range map[string]struct {
		change func(*http.Request)
		want   int
	}{
		"valid":            {nil, 200},
		"localhost":        {func(r *http.Request) { r.Host = "LOCALHOST:8484" }, 200},
		"IPv6":             {func(r *http.Request) { r.Host = "[::1]:8484" }, 200},
		"rebinding":        {func(r *http.Request) { r.Host = "evil.test:8484" }, 403},
		"other port":       {func(r *http.Request) { r.Host = "127.0.0.1:80" }, 403},
		"no host":          {func(r *http.Request) { r.Host = "" }, 403},
		"no token":         {func(r *http.Request) { r.Header.Del("Authorization") }, 401},
		"wrong token":      {func(r *http.Request) { r.Header.Set("Authorization", "Bearer x") }, 401},
		"token in the URL": {func(r *http.Request) { r.Header.Del("Authorization"); r.URL.RawQuery = "token=secret" }, 401},
		"preflight":        {func(r *http.Request) { r.Method = "OPTIONS"; r.Header.Del("Authorization") }, 401},
	} {
		w := post(h, func(r *http.Request) {
			r.Header.Set("Origin", "https://evil.test")
			if test.change != nil {
				test.change(r)
			}
		}, "projects", "{}")
		if w.Code != test.want {
			t.Errorf("%s: got %d, want %d", name, w.Code, test.want)
		}
		// No program may keep an answer, nor read it as something else.
		if h := w.Header(); h.Get("X-Content-Type-Options") != "nosniff" || test.want != 403 && h.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: got %v", name, h)
		}
		for header := range w.Header() {
			if strings.HasPrefix(header, "Access-Control-") {
				t.Errorf("%s: got header %s", name, header)
			}
		}
	}
}

// The page needs no token, and only this machine gets it.
func TestInterface(t *testing.T) {
	h := newServer(t)
	for host, want := range map[string]int{"127.0.0.1:8484": 200, "evil.test:8484": 403} {
		r := httptest.NewRequest("GET", "/anything", nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || (w.Body.String() == "the page") != (want == 200) {
			t.Errorf("%s: got %d %s", host, w.Code, w.Body)
		}
	}
}

// Whoever reads the events learns that something changed, and nothing else.
func TestEvents(t *testing.T) {
	h, s := newServerOf(t)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "127.0.0.1:8484"
		h.ServeHTTP(w, r)
	}))
	server.Start()
	defer server.Close()
	r, _ := http.NewRequestWithContext(t.Context(), "POST", server.URL+"/api/events", strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer secret")
	answer, err := direct.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	if kind := answer.Header.Get("Content-Type"); kind != "text/event-stream" {
		t.Errorf("got %s", kind)
	}
	const event = "data: {\"project\":\"test\"}\n\n"
	read := func() string {
		data := make([]byte, len(event))
		n, _ := io.ReadFull(answer.Body, data)
		return string(data[:n])
	}
	if got := read(); got != event {
		t.Fatalf("got %q", got)
	}
	if _, err := s.Configure(t.Context(), service.Owner, service.ConfigureRequest{Rate: new(3.0)}); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != event {
		t.Fatalf("got %q", got)
	}
	s.Stop()
	if rest, err := io.ReadAll(answer.Body); err != nil || strings.ReplaceAll(string(rest), event, "") != "" {
		t.Errorf("got %q, %v", rest, err)
	}
	if w := post(h, nil, "events", "{}"); w.Code != 503 {
		t.Errorf("got %d", w.Code)
	}
}

// The journal has the calls of the agents, those that could not be read included.
func TestCallsAreFollowed(t *testing.T) {
	h := newServer(t)
	as := func(r *http.Request) { r.Header.Set("Authorization", "Bearer agent-token") }
	post(h, as, "search", `{"txt":"a"}`)
	post(h, as, "raw", `{"id":"e1"}`)
	post(h, as, "raw", `{"idd":"e1"}`)
	post(h, as, "read", `{"id":"e1"}`)
	post(h, nil, "search", `{}`)
	w := post(h, nil, "activity", `{}`)
	var got service.Activity
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range got.Calls {
		names = append(names, c.Name+" "+c.About)
		if c.Error == "" || c.Ended.IsZero() {
			t.Errorf("got %+v", c)
		}
	}
	if want := []string{"read e1", "raw ", "raw e1", "search "}; !slices.Equal(names, want) || !strings.Contains(got.Calls[3].Error, "txt") {
		t.Errorf("got %+v", got.Calls)
	}
}

// An agent that opens a project, or asks what no tool has, is seen too. The opening is in
// the project that it opened, which is the one that the owner looks at from then on.
func TestCallsAroundProjectsAreFollowed(t *testing.T) {
	h := newServer(t)
	as := func(r *http.Request) { r.Header.Set("Authorization", "Bearer agent-token") }
	calls := func() (all []string) {
		var got service.Activity
		if err := json.Unmarshal(post(h, nil, "activity", `{}`).Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		for _, c := range got.Calls {
			if c.Ended.IsZero() || c.Actor != service.AgentPrefix+"bob" {
				t.Errorf("got %+v", c)
			}
			all = append(all, strings.TrimSpace(c.Name+" "+c.Asked+" "+c.Error))
		}
		return all
	}
	for _, name := range []string{"projects", "proxy", "rebuild"} {
		post(h, as, name, `{}`)
	}
	post(h, as, "projects/open", `{"name":"nope"}`)
	if got, want := calls(), []string{`projects/open nope no project is named "nope"`, "rebuild", "proxy", "projects"}; !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
	post(h, as, "projects/open", `{"name":"other","create":true}`)
	if got := calls(); !slices.Equal(got, []string{"projects/open other; create"}) {
		t.Errorf("got %q", got)
	}
	post(h, as, "projects/delete", `{"name":"test"}`)
	if got := calls(); len(got) != 2 || got[0] != "projects/delete test only the owner deletes a project" {
		t.Errorf("got %q", got)
	}
	post(h, nil, "projects/open", `{"name":"test"}`)
	if got := calls(); len(got) != 4 {
		t.Errorf("the owner's opening is there: %q", got)
	}
}

func TestStrictCalls(t *testing.T) {
	h := newServer(t)
	for body, want := range map[string]int{
		`{"text":"a"}`:              200,
		`{"txt":"a"}`:               400,
		`{"text":"a"} {}`:           400,
		`{"text":"a","text":"b"}`:   400,
		`{"text":3}`:                400,
		``:                          400,
		"{\"text\":\"caf\xe9\"}":    400, // it would be replaced in silence
		`{"text":"\udc00"}`:         400,
		`{"limit":-1}`:              400,
		`{"text":"a","limit":1000}`: 200,
	} {
		if w := post(h, nil, "search", body); w.Code != want {
			t.Errorf("%q: got %d, want %d: %s", body, w.Code, want, w.Body)
		}
	}
	if w := post(h, nil, "nothing", "{}"); w.Code != 404 || !strings.Contains(w.Body.String(), `"not-found"`) {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
	for _, name := range []string{"raw", "events", "projects", "projects/open"} {
		if w := post(h, nil, name, `{"idd":"e1"}`); w.Code != 400 || !strings.Contains(w.Body.String(), "idd") {
			t.Errorf("%s: got %d %s", name, w.Code, w.Body)
		}
	}
	if w := post(h, nil, "raw", `{"id":"e1"}`); w.Code != 404 || !strings.Contains(w.Body.String(), `"not-found"`) {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
	text := func(r *http.Request) { r.Header.Set("Accept", "text/plain") }
	if w := post(h, text, "read", `{"id":"e1"}`); w.Code != 404 || w.Body.String() != "e1 does not exist in this project\n" {
		t.Errorf("got %d %q", w.Code, w.Body)
	}
	huge := io.MultiReader(strings.NewReader(`{"text":"`), bytes.NewReader(bytes.Repeat([]byte("a"), maxRequest)))
	if w := post(h, func(r *http.Request) { r.Body = io.NopCloser(huge) }, "search", ""); w.Code != 400 || !strings.Contains(w.Body.String(), "larger than") {
		t.Errorf("got %d", w.Code)
	}
}

// The status tells what kind of failure it is, and the text what to do.
func TestRefusals(t *testing.T) {
	h := newServer(t)
	text := func(r *http.Request) { r.Header.Set("Accept", "text/plain") }
	agent := func(r *http.Request) { text(r); r.Header.Set("Authorization", "Bearer agent-token") }
	if w := post(h, text, "configure", `{"allowed":["lab.test"]}`); w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	for _, test := range []struct {
		as         func(*http.Request)
		name, body string
		code       int
		want       string
	}{
		{text, "send", `{"url":"http://cdn.test/"}`, 409, "not sent: host \"cdn.test\" is outside the scope of Voight (allowed: lab.test)\nrecorded as e1\n"},
		{agent, "hold", `{}`, 400, "an agent has no breakpoint"},
		{agent, "release", `{"id":"b1"}`, 400, "an agent has no breakpoint"},
		{text, "oob", `{"create":1}`, 502, "OOB is off"},
	} {
		if w := post(h, test.as, test.name, test.body); w.Code != test.code || !strings.Contains(w.Body.String(), test.want) {
			t.Errorf("%s: got %d %s", test.name, w.Code, w.Body)
		}
	}
}

func TestClient(t *testing.T) {
	var seen *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r
		switch r.URL.Path {
		case "/api/cut":
			w.Header().Set(cutHeader, "true")
			w.Header().Set(noteHeader, "why")
		case "/api/wrong":
			w.WriteHeader(400)
		}
		w.Write([]byte("answer"))
	}))
	defer server.Close()
	c := &Client{Address: strings.TrimPrefix(server.URL, "http://"), Token: "secret", JSON: true}
	answer, err := c.Call(context.Background(), "search", struct{}{})
	if string(answer) != "answer" || err != nil || seen.Header.Get("Authorization") != "Bearer secret" || seen.Header.Get("Accept") != "application/json" {
		t.Errorf("got %q, %v", answer, err)
	}
	var notes []string
	c.JSON, c.Note = false, func(note string) { notes = append(notes, note) }
	if answer, err = c.Call(context.Background(), "cut", struct{}{}); string(answer) != "answer" || !errors.Is(err, ErrCut) || seen.Header.Get("Accept") != "text/plain" {
		t.Errorf("got %q, %v", answer, err)
	}
	var failed *AnswerError
	if _, err = c.Call(context.Background(), "wrong", struct{}{}); !errors.As(err, &failed) || string(failed.Answer) != "answer" {
		t.Errorf("got %v", err)
	}
	if !slices.Equal(notes, []string{"why"}) {
		t.Errorf("got the notes %q", notes)
	}
}

// Each call of an agent is found by its kind, in the activity that the owner reads.
func TestEachCallHasAKind(t *testing.T) {
	source, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	// Two are for the owner alone, and the others go on until the caller leaves.
	others := []string{"release", "hold", "events"}
	h := newServer(t)
	as := func(r *http.Request) { r.Header.Set("Authorization", "Bearer agent-token") }
	var made, sorted []string
	for _, route := range regexp.MustCompile(`"POST /api/([a-z/-]+)"`).FindAllSubmatch(source, -1) {
		if name := string(route[1]); !slices.Contains(others, name) {
			made = append(made, name)
			post(h, as, name, `{}`)
		}
	}
	for _, kind := range []string{"read", "send", "note", "configure"} {
		var got service.Activity
		if err := json.Unmarshal(post(h, nil, "activity", `{"kind":"`+kind+`"}`).Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		for _, c := range got.Calls {
			sorted = append(sorted, c.Name)
		}
	}
	slices.Sort(made)
	slices.Sort(sorted)
	if len(made) < 20 || !slices.Equal(made, sorted) {
		t.Errorf("made   %q\nsorted %q: a call is missing in the journal, or in \"kinds\" of internal/service/activity.go", made, sorted)
	}
}
