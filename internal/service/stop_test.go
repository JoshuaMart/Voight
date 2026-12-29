package service

import (
	"encoding/json/jsontext"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// A host that fails several times in a row gets nothing more until somebody says so, and
// one answer in between starts the count again.
func TestStopAfterFailures(t *testing.T) {
	s := newTest(t)
	var got atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Add(1)
		switch r.URL.Path {
		case "/500":
			w.WriteHeader(http.StatusInternalServerError)
		case "/503":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/429":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/cut":
			panic(http.ErrAbortHandler)
		case "/404":
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	server.Config.ErrorLog = nil
	t.Cleanup(server.Close)
	last := ""
	send := func(path string) error {
		answer, err := s.Send(t.Context(), agent, SendRequest{URL: server.URL + path})
		if err == nil {
			last = answer.Stopped
		}
		return err
	}
	refused := func(err error) bool {
		return kindOf(err) == KindNotSent && strings.Contains(err.Error(), "failed 2 times in a row") && strings.Contains(err.Error(), "configure --stop-after 2")
	}
	for _, path := range []string{"/503", "/503", "/503"} { // off by default
		if err := send(path); err != nil {
			t.Fatal(err)
		}
	}
	c := configure(t, s, ConfigureRequest{StopAfter: new(2)})
	if c.StopAfter != 2 || c.Stopped != nil {
		t.Errorf("got %+v", c)
	}
	// A 500 is what a test gets from a program that works: it neither counts, nor starts
	// again from zero.
	for _, path := range []string{"/503", "/404", "/500", "/500", "/500", "/429", "/500", "/cut"} {
		if last != "" {
			t.Errorf("stopped before %s: %s", path, last)
		}
		if err := send(path); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	if !strings.Contains(last, "failed 2 times in a row (e9: 429, e11: no answer)") {
		t.Errorf("the answer that stops the host says %q", last)
	}
	before := got.Load()
	err := send("/")
	if !refused(err) || !strings.Contains(err.Error(), "e9: 429, e11: no answer") {
		t.Errorf("got %v", err)
	}
	// A replay, and the second send of its original, stop there too.
	if _, err := s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", Noise: true}); !refused(err) {
		t.Errorf("got %v", err)
	}
	if got.Load() != before {
		t.Error("something left for a host that is stopped")
	}
	found, err := s.Search(t.Context(), agent, SearchRequest{NotSent: new(true)})
	if err != nil || len(found.Exchanges) != 2 || !strings.Contains(found.Exchanges[0].NotSent, "in a row") {
		t.Errorf("got %+v, %v", found, err)
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") }))
	t.Cleanup(other.Close)
	_, port, _ := net.SplitHostPort(other.Listener.Addr().String())
	if _, err := s.Send(t.Context(), agent, SendRequest{URL: "http://localhost:" + port}); err != nil {
		t.Errorf("another host: %v", err)
	}
	if c := configure(t, s, ConfigureRequest{}); !slices.Equal(c.Stopped, []string{"127.0.0.1"}) {
		t.Errorf("got %q", c.Stopped)
	}
	if c := configure(t, s, ConfigureRequest{StopAfter: new(2)}); c.Stopped != nil {
		t.Errorf("got %q", c.Stopped)
	}
	if err := send("/"); err != nil {
		t.Errorf("once lifted: %v", err)
	}
	for _, wrong := range []int{-1, maxStopAfter + 1} {
		if _, err := s.Configure(t.Context(), agent, ConfigureRequest{StopAfter: &wrong}); kindOf(err) != KindInvalid {
			t.Errorf("%d: got %v", wrong, err)
		}
	}
}

// A host that is stopped is still in scope: its links are listed, as before the stop. The
// failure before the last one is told, while there is still a choice.
func TestNearAStop(t *testing.T) {
	s := newTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<a href="/one">1</a> <a href="http://outside.test/">2</a><form action="/two"><input name=q></form><script>fetch("//127.0.0.1/api/three")</script>`)
	}))
	t.Cleanup(server.Close)
	configure(t, s, ConfigureRequest{Allowed: &[]string{"127.0.0.1"}, StopAfter: new(2)})
	if first := mustSend(t, s, SendRequest{URL: server.URL + "/"}); first.Warning != "" {
		t.Errorf("got %q for a host that works", first.Warning)
	}
	before := mustLinks(t, s, agent, ReadRequest{ID: "e1"})
	const want = "one more failure in a row stops 127.0.0.1 (so far e2: 503): send a request that worked before anything new"
	if near := mustSend(t, s, SendRequest{URL: server.URL + "/x"}); near.Warning != want || near.Stopped != "" {
		t.Errorf("got %q, %q", near.Warning, near.Stopped)
	}
	if again := mustSend(t, s, SendRequest{URL: server.URL + "/"}); again.Warning != "" {
		t.Errorf("got %q after an answer", again.Warning)
	}
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Tries: []Try{{Part: "path", Values: []jsontext.Value{jsontext.Value(`"/y"`)}}}})
	if got := r.Tries.Stopped; !strings.HasPrefix(got, "try 0 (path=/y) got 503, as e5; one more failure in a row stops 127.0.0.1") {
		t.Errorf("got %q", got)
	}
	if last := mustSend(t, s, SendRequest{URL: server.URL + "/z"}); last.Warning != "" || !strings.Contains(last.Stopped, "Only the owner says when to go on") {
		t.Errorf("got %q, %q", last.Warning, last.Stopped)
	}
	after := mustLinks(t, s, agent, ReadRequest{ID: "e1"})
	if before.Stopped != "" || !strings.Contains(after.Stopped, "failed 2 times in a row") {
		t.Errorf("got %q, then %q", before.Stopped, after.Stopped)
	}
	if len(after.Outside) != 1 || after.Outside[0].Host != "outside.test" || after.Count != before.Count || after.CodeCount != 1 || len(after.Forms) != 1 || after.Forms[0].OutOfScope {
		t.Errorf("got %+v, and before the stop %+v", after, before)
	}
}

// A connection refused is a failure. One that Voight refuses by itself is none.
func TestStopAfterNoConnection(t *testing.T) {
	s := newTest(t)
	configure(t, s, ConfigureRequest{StopAfter: new(1)})
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	url := "http://" + closed.Addr().String()
	closed.Close()
	if _, err := s.Send(t.Context(), agent, SendRequest{URL: url}); kindOf(err) != KindNotSent || !strings.Contains(err.Error(), "Now stopped: 127.0.0.1 failed once") {
		t.Fatalf("got %v", err)
	}
	if _, err := s.Send(t.Context(), agent, SendRequest{URL: url}); kindOf(err) != KindNotSent || !strings.Contains(err.Error(), "failed once (e1: no connection)") {
		t.Errorf("got %v", err)
	}
	configure(t, s, ConfigureRequest{StopAfter: new(2)})
	if _, err := s.Send(t.Context(), agent, SendRequest{URL: url}); err == nil || !strings.Contains(err.Error(), "; one more failure in a row stops 127.0.0.1") {
		t.Errorf("got %v", err)
	}
	for _, none := range []error{fmt.Errorf("a: %w", errOwnAddress), io.EOF} {
		if unreachable(none) {
			t.Errorf("%v is no failure of the target", none)
		}
	}
}

// A value sent by a request that is no replay is a try when it is not the first one, for a
// named parameter: another identifier in the path may only be another page.
func TestTriedWithSend(t *testing.T) {
	s := newTest(t)
	url := newSmall(t)
	for _, path := range []string{"/orders/1?sat=j01&page=1&lang=en", "/orders/2?sat=npp&page=1", "/orders/1?sat=x&page=1"} {
		mustSend(t, s, SendRequest{URL: url + path})
	}
	mustReplay(t, s, ReplayRequest{ID: "e1", Edits: edits(t, `{"op":"set","part":"query","name":"sat","value":"y"}`)})
	r := mustMap(t, s, agent, SitemapRequest{ID: "e1"}).Route
	var all []string
	for _, p := range r.Parameters {
		all = append(all, fmt.Sprintf("%s %d %d", p.Name, p.Tried, p.Sent))
	}
	if got := strings.Join(all, ", "); got != "{id} 0 0, sat 3 2, page 0 0, lang 0 0" {
		t.Errorf("got %s", got)
	}
}
