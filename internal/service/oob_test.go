package service

import (
	"context"
	"encoding/binary"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/internal/hookd"
	"github.com/JoshuaMart/voight/internal/hookd/hookdtest"
	"github.com/JoshuaMart/voight/internal/store"
)

// withHookd opens a project whose callbacks go to a server.
func withHookd(t *testing.T, dir string, config hookd.Config) *Service {
	t.Helper()
	s, err := New(Options{Dir: dir, Hookd: func() (hookd.Config, error) { return config, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open("test", MayCreate); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Stop() })
	return s
}

func mustOOB(t *testing.T, s *Service, r OOBRequest) *OOB {
	t.Helper()
	answer, err := s.OOB(t.Context(), agent, r)
	if err != nil {
		t.Fatalf("%+v: %v", r, err)
	}
	return answer
}

var hookName = regexp.MustCompile(`[0-9a-f]{16}[.@]oob\.test`)

// Each name gets its own hook, in every kind of send, and the lengths follow.
func TestHooksInSends(t *testing.T) {
	f := hookdtest.NewFake(t, true)
	s, l := withHookd(t, t.TempDir(), f.Config), newLab(t, response("", "ok"))
	body := NewBytes([]byte(`{"a":"{{oob}}","b":"{{oob.smtp}}"}`))
	answer, err := s.Send(t.Context(), agent, SendRequest{URL: l.url("/?u={{oob.http}}&v={{oob.https}}&w={{oops}}"), Headers: []Field{{"Content-Type", "application/json"}}, Body: &body})
	if err != nil {
		t.Fatal(err)
	}
	sent := l.bytes()
	names := hookName.FindAllString(sent, -1)
	slices.Sort(names)
	if len(slices.Compact(names)) != 4 || !strings.Contains(sent, "?u=http://") || !strings.Contains(sent, "&v=https://") || !strings.Contains(sent, "w={{oops}}") {
		t.Fatalf("sent %q", sent)
	}
	_, content, _ := strings.Cut(sent, "\r\n\r\n")
	if want := "Content-Length: " + strconv.Itoa(len(content)) + "\r\n"; !strings.Contains(sent, want) {
		t.Errorf("no %q in %q", want, sent)
	}
	var places []string
	for _, h := range answer.Exchanges[0].Hooks {
		places = append(places, h.Place)
	}
	if want := []string{"query u", "query v", "json a", "json b"}; !slices.Equal(places, want) {
		t.Errorf("places are %q", places)
	}
	if e := answer.Exchanges[0]; e.Hooks[0].Exchange != "e1" || e.RequestBodySize != int64(len(content)) || len(e.Secrets) != 0 {
		t.Errorf("got %+v", e)
	}

	// Literal, and a send out of the scope, make none.
	literal := rawRequest(l.Target, "GET /{{oob}} HTTP/1.1\r\nHost: a\r\n\r\n")
	literal.Literal = true
	mustSend(t, s, literal)
	if !strings.Contains(l.bytes(), "GET /{{oob}} ") {
		t.Error("the braces did not leave")
	}
	if _, err := s.Configure(t.Context(), Owner, ConfigureRequest{Allowed: &[]string{"elsewhere.test"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(t.Context(), agent, SendRequest{URL: l.url("/{{oob}}")}); kindOf(err) != KindNotSent {
		t.Errorf("got %v", err)
	}
	if data, _, _ := raw(t, s, "e3", "request", 0); !strings.Contains(string(data), "/{{oob}} ") {
		t.Errorf("recorded %q", data)
	}
	if made, _ := f.Counts(); made != 4 {
		t.Errorf("%d hooks were made", made)
	}
	if _, err := s.Configure(t.Context(), Owner, ConfigureRequest{Allowed: &[]string{}}); err != nil {
		t.Fatal(err)
	}

	// A sequence has one for each step, a split follows, and so does each copy.
	text := "GET /{{oob.http.7d}}/x HTTP/1.1\r\nHost: a\r\n\r\n"
	played, err := s.Sequence(t.Context(), agent, SequenceRequest{Target: l.Target, Connections: []ConnectionRequest{
		{ID: "a", Steps: []StepRequest{{Send: &SendStep{Text: &text, Split: []int{24}}}, {Read: &ReadStep{Responses: 1}}, {Send: &SendStep{Text: &text}}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	// The second one was sent without a read: the hook belongs to its exchange too.
	if n := len(played.Exchanges); n != 2 || len(played.Exchanges[0].Hooks) != 1 || len(played.Exchanges[1].Hooks) != 1 || len(played.Hooks) != 0 {
		t.Errorf("got %+v", played)
	}
	if h := played.Exchanges[0].Hooks[0]; time.Until(h.Expires) < 6*24*time.Hour || h.Place != "path" {
		t.Errorf("got %+v", h)
	}
}

// A replay does not credit its callbacks to the original.
func TestReplayRenewsHooks(t *testing.T) {
	f := hookdtest.NewFake(t, false)
	s, l := withHookd(t, t.TempDir(), f.Config), newLab(t, response("", "ok"))
	mustSend(t, s, rawRequest(l.Target, "POST /?a=http%3A%2F%2F{{oob.7d}}%2F HTTP/1.1\r\nHost: a\r\nContent-Length: 41\r\n\r\nm={{oob.smtp}}&n={{nothing}}"))
	first := hookName.FindAllString(l.bytes(), -1)
	if len(first) != 2 {
		t.Fatalf("sent %q", l.bytes())
	}
	for _, r := range []ReplayRequest{{ID: "e1"}, {ID: "e1", Literal: true}, {ID: "e1", Noise: true, Edits: edits(t, `{"op":"add","part":"query","name":"b","value":"{{oob}}"}`)}} {
		if _, err := s.Replay(t.Context(), agent, r); err != nil {
			t.Fatal(err)
		}
	}
	all := hookName.FindAllString(l.bytes(), -1)
	slices.Sort(all)
	if n := len(all); n != 2+2+2+2+3 || len(slices.Compact(all)) != n {
		t.Errorf("sent %d hooks: %q", n, l.bytes())
	}
	reading, err := s.Read(t.Context(), agent, ReadRequest{ID: "e2"})
	if err != nil || len(reading.Hooks) != 2 || reading.Hooks[0].Place != "query a" || reading.Hooks[1].Place != "body at offset 2" && reading.Hooks[1].Place != "form m" {
		t.Errorf("got %+v, %v", reading.Hooks, err)
	}
	if h := reading.Hooks; time.Until(h[0].Expires) < 6*24*time.Hour || time.Until(h[1].Expires) > 2*24*time.Hour || !strings.Contains(h[1].Address, "@") {
		t.Errorf("the new hooks have not the life or the form of the old ones: %+v", h)
	}
	// Only the addresses changed.
	before, _, _ := raw(t, s, "e1", "request", 0)
	after, _, _ := raw(t, s, "e2", "request", 0)
	if a, b := hookName.ReplaceAllString(string(before), "X"), hookName.ReplaceAllString(string(after), "X"); a != b || string(before) == string(after) {
		t.Errorf("got %q then %q", a, b)
	}
}

func TestCallbacks(t *testing.T) {
	f := hookdtest.NewFake(t, true)
	s, l := withHookd(t, t.TempDir(), f.Config), newLab(t, response("", "ok"))
	answer, err := s.Send(t.Context(), agent, SendRequest{URL: l.url("/?u={{oob.http}}")})
	if err != nil {
		t.Fatal(err)
	}
	hook := answer.Exchanges[0].Hooks[0]
	name, _, _ := strings.Cut(hook.Host, ".")

	// Nothing came, and it is said so.
	none := mustOOB(t, s, OOBRequest{ID: "e1", Wait: true, TimeoutMS: 50})
	if len(none.Interactions) != 0 || !none.Waited || none.Off != "" || none.Failing != "" || none.Hooks[0].Lost != 0 || none.Hooks[0].State != "alive" {
		t.Errorf("got %+v", none)
	}
	// Hookd does not answer: that is not the same.
	f.Fail(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	if failing := mustOOB(t, s, OOBRequest{ID: "e1", Wait: true, TimeoutMS: 50}); failing.Failing == "" {
		t.Errorf("got %+v", failing)
	}
	if _, err := s.Send(t.Context(), agent, SendRequest{URL: l.url("/?u={{oob.http}}")}); kindOf(err) != KindOOB {
		t.Errorf("got %v", err)
	}
	f.Fail(nil)
	if again := mustOOB(t, s, OOBRequest{ID: "e1"}); again.Failing != "" {
		t.Errorf("got %+v", again)
	}
	// One that never answers is not the same either, and the wait still ends.
	f.Fail(func(_ http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body) // the server only sees a caller leave after it
		<-r.Context().Done()
	})
	if late := mustOOB(t, s, OOBRequest{ID: "e1", Wait: true, TimeoutMS: 50}); !strings.Contains(late.Failing, "in time") {
		t.Errorf("got %+v", late)
	}
	if n := strings.Count(l.bytes(), "GET "); n != 1 {
		t.Errorf("%d requests were sent", n)
	}
	f.Fail(nil)

	f.Fire(name, "http", "192.0.2.7", map[string]any{"method": "GET", "path": "/?flag=1", "headers": map[string]string{"User-Agent": "lab", "Authorization": "Bearer the-inner-token"}, "body": "hello"})
	got := mustOOB(t, s, OOBRequest{ID: "e1", Wait: true, TimeoutMS: 20000})
	if len(got.Interactions) != 1 || got.Failing != "" {
		t.Fatalf("got %+v", got)
	}
	i := got.Interactions[0]
	if want := "GET /?flag=1\nAuthorization: Bearer [secret:authorization]\nUser-Agent: lab\n\nhello"; *i.Content.Content.Text != want || i.Source != "192.0.2.7" || i.Place != "query u" || i.Exchange != "e1" || i.Type != "http" {
		t.Errorf("got %+v %q", i, *i.Content.Content.Text)
	}
	if n := f.Kept(name); n != 0 {
		t.Errorf("Hookd still has %d", n)
	}
	// It is found from the exchange, by the search and by its text.
	yes := true
	for _, r := range []SearchRequest{{Callback: &yes}, {Text: "flag=1"}, {Text: "192.0.2.7", In: "response"}} {
		if found := search(t, s, r); found != "e1" {
			t.Errorf("%+v: found %q", r, found)
		}
	}
	if reading, err := s.Read(t.Context(), agent, ReadRequest{ID: "e1"}); err != nil || reading.Exchange.Callbacks["http"] != 1 {
		t.Errorf("got %+v, %v", reading, err)
	}
	if one := mustOOB(t, s, OOBRequest{ID: "i1", From: 4, Length: 8}); *one.Interactions[0].Content.Content.Text != "/?flag=1" {
		t.Errorf("got %+v", one)
	}
	// What was read already is not waited for again.
	if after := mustOOB(t, s, OOBRequest{ID: "e1", Wait: true, After: "i1", TimeoutMS: 50}); len(after.Interactions) != 0 {
		t.Errorf("got %+v", after)
	}

	// Lost interactions are counted, and so is a hook that is gone.
	for range 3 {
		f.Fire(name, "dns", "192.0.2.7", map[string]string{"qname": "x", "qtype": "A"})
	}
	f.Drop(name)
	if lost := mustOOB(t, s, OOBRequest{ID: hook.ID}); lost.Hooks[0].Lost != 3 {
		t.Errorf("got %+v", lost.Hooks)
	}
	f.Forget(name)
	if gone := mustOOB(t, s, OOBRequest{ID: "e1"}); gone.Hooks[0].State != "unknown" {
		t.Errorf("got %+v", gone.Hooks)
	}
}

// A lookup is often followed by a request: the wait goes on for it.
func TestWaitAfterDNS(t *testing.T) {
	f := hookdtest.NewFake(t, false)
	s := withHookd(t, t.TempDir(), f.Config)
	made := mustOOB(t, s, OOBRequest{Create: 2})
	if len(made.Hooks) != 2 || made.Hooks[0].ID != "h1" || made.Hooks[0].Sequence != "" {
		t.Fatalf("got %+v", made)
	}
	name, _, _ := strings.Cut(made.Hooks[1].Host, ".")
	if _, err := f.Resolver().LookupHost(t.Context(), made.Hooks[1].Host); err != nil {
		t.Fatal(err)
	}
	const timeout = 50 * time.Millisecond
	done := make(chan *OOB)
	go func() {
		got, err := s.OOB(context.Background(), agent, OOBRequest{ID: "h2", Wait: true, TimeoutMS: timeout.Milliseconds()})
		if err != nil {
			t.Error(err)
		}
		done <- got
	}()
	waitErased(t, f, name)
	time.Sleep(2 * timeout) // the request comes after the end that was asked for
	if _, err := f.Client().Get("http://" + made.Hooks[1].Host + "/after"); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got == nil || !slices.ContainsFunc(got.Interactions, func(i Interaction) bool { return i.Type == "http" }) {
		t.Errorf("got %+v", got)
	}
}

// waitErased waits until all that a hook received is stored, and erased from the server.
func waitErased(t *testing.T, f *hookdtest.Fake, name string) {
	t.Helper()
	for start := time.Now(); f.Kept(name) > 0; time.Sleep(time.Millisecond) {
		if time.Since(start) > 20*time.Second {
			t.Fatal("nobody reads the hooks")
		}
	}
}

// What came while Voight was away is read at the next start, and what was stored and
// not acknowledged is not read twice.
func TestCallbacksAfterARestart(t *testing.T) {
	dir, f := t.TempDir(), hookdtest.NewFake(t, true)
	address, err := url.Parse(f.Address)
	if err != nil {
		t.Fatal(err)
	}
	var keeps atomic.Bool // what it is told to erase
	forward := httputil.NewSingleHostReverseProxy(address)
	forward.ErrorHandler = func(http.ResponseWriter, *http.Request, error) {} // a reading that the end of the project cut
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ack" && keeps.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	config := hookd.Config{Address: front.URL, Key: f.Key}
	s := withHookd(t, dir, config)
	host := mustOOB(t, s, OOBRequest{Create: 1}).Hooks[0].Host
	name, _, _ := strings.Cut(host, ".")
	fire := func() { f.Fire(name, "dns", "192.0.2.7", map[string]string{"qname": host, "qtype": "A"}) }
	fire()
	mustOOB(t, s, OOBRequest{})
	keeps.Store(true)
	fire()
	if got := mustOOB(t, s, OOBRequest{}); len(got.Interactions) != 2 || !strings.Contains(got.Failing, "could not be erased") || f.Kept(name) != 1 {
		t.Errorf("got %+v, and Hookd has %d", got, f.Kept(name))
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	file, err := store.Open(filepath.Join(dir, "projects", "test.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	hooks, err := file.Hooks(t.Context(), store.HookFilter{}, -1)
	if err != nil || len(hooks) != 1 || hooks[0].Last != 2 || hooks[0].Acknowledged != 1 {
		t.Fatalf("got %+v, %v", hooks, err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	keeps.Store(false)
	s = withHookd(t, dir, config)
	waitErased(t, f, name) // nothing new came
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	fire()
	fire()
	s = withHookd(t, dir, config)
	waitErased(t, f, name)
	if got := mustOOB(t, s, OOBRequest{}); len(got.Interactions) != 4 || got.Hooks[0].Lost != 0 || got.Failing != "" {
		t.Errorf("got %+v", got)
	}
}

// The owner may set another server for a while: the hooks of the first one are read
// again as soon as it is back, without anybody asking.
func TestAnotherHookdForAWhile(t *testing.T) {
	first, second := hookdtest.NewFake(t, true), hookdtest.NewFake(t, true)
	var set atomic.Pointer[hookd.Config]
	var asked atomic.Int32
	set.Store(&first.Config)
	s, err := New(Options{Dir: t.TempDir(), Hookd: func() (hookd.Config, error) {
		config := *set.Load()
		asked.Add(1)
		return config, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open("test", MayCreate); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Stop() })
	name, _, _ := strings.Cut(mustOOB(t, s, OOBRequest{Create: 1}).Hooks[0].Host, ".")
	set.Store(&second.Config)
	if got := mustOOB(t, s, OOBRequest{}); got.Elsewhere != 1 || got.Hooks[0].State != "elsewhere" {
		t.Errorf("got %+v", got)
	}
	// A reading in the background finds nothing to read.
	before := asked.Load()
	s.project.gatherer.hurry()
	for asked.Load() == before {
		time.Sleep(time.Millisecond)
	}
	first.Fire(name, "dns", "192.0.2.7", map[string]string{"qname": "x", "qtype": "A"})
	set.Store(&first.Config)
	for start := time.Now(); first.Kept(name) > 0; time.Sleep(50 * time.Millisecond) {
		if time.Since(start) > 4*readSoon {
			t.Fatal("nobody reads the hooks of the first server")
		}
	}
}

// The framing of a request does not keep it from being replayed: its new addresses have
// the size of the old ones.
func TestReplayOddFramingRenewsHooks(t *testing.T) {
	f := hookdtest.NewFake(t, false)
	s, l := withHookd(t, t.TempDir(), f.Config), newLab(t, response("", "ok"))
	for name, request := range map[string]string{
		"both lengths": "POST /both HTTP/1.1\r\nHost: a\r\nContent-Length: 4\r\nTransfer-Encoding: chunked\r\n\r\n19\r\n{{oob}}\r\n0\r\n\r\n",
		"cut":          "POST /cut HTTP/1.1\r\nHost: a\r\nContent-Length: 900\r\n\r\nu={{oob.http}}",
	} {
		sent := rawRequest(l.Target, request)
		sent.TimeoutMS = 300
		id := mustSend(t, s, sent).Exchanges[0].ID
		before := len(hookName.FindAllString(l.bytes(), -1))
		if _, err := s.Replay(t.Context(), agent, ReplayRequest{ID: id, Noise: true, TimeoutMS: 300}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		all := hookName.FindAllString(l.bytes(), -1)
		slices.Sort(all)
		if n := len(all); n != before+2 || len(slices.Compact(all)) != n {
			t.Errorf("%s: %d hooks were sent, %d before", name, n, before)
		}
	}
}

// A refused send kept its names, which nothing ever sent: its replay has hooks.
func TestReplayOfARefusedSendMakesHooks(t *testing.T) {
	f := hookdtest.NewFake(t, false)
	s, l := withHookd(t, t.TempDir(), f.Config), newLab(t, response("", "ok"))
	allow := func(hosts ...string) {
		if _, err := s.Configure(t.Context(), Owner, ConfigureRequest{Allowed: &hosts}); err != nil {
			t.Fatal(err)
		}
	}
	allow("elsewhere.test")
	body := NewBytes([]byte("u={{oob.http}}&v={{nothing}}"))
	if _, err := s.Send(t.Context(), agent, SendRequest{URL: l.url("/?a={{oob}}"), Headers: []Field{{"Content-Type", "application/x-www-form-urlencoded"}}, Body: &body}); kindOf(err) != KindNotSent {
		t.Fatalf("got %v", err)
	}
	allow()
	answer, err := s.Replay(t.Context(), agent, ReplayRequest{ID: "e1"})
	if err != nil {
		t.Fatal(err)
	}
	sent := l.bytes()
	_, content, _ := strings.Cut(sent, "\r\n\r\n")
	if len(hookName.FindAllString(sent, -1)) != 2 || strings.Contains(sent, "{{oob") || !strings.Contains(sent, "v={{nothing}}") ||
		!strings.Contains(sent, "Content-Length: "+strconv.Itoa(len(content))+"\r\n") || len(answer.Exchanges[0].Hooks) != 2 {
		t.Errorf("sent %q", sent)
	}
	if _, err := s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", Literal: true}); err != nil || !strings.HasSuffix(l.bytes(), "u={{oob.http}}&v={{nothing}}") {
		t.Errorf("sent %q, %v", l.bytes(), err)
	}
}

// The bytes that the caller gives leave as they are, an old address included.
func TestRawReplayKeepsItsAddresses(t *testing.T) {
	f := hookdtest.NewFake(t, false)
	s, l := withHookd(t, t.TempDir(), f.Config), newLab(t, response("", "ok"))
	mustSend(t, s, rawRequest(l.Target, "GET /{{oob}} HTTP/1.1\r\nHost: a\r\n\r\n"))
	given := NewBytes([]byte("GET /again/" + hookName.FindString(l.bytes()) + " HTTP/1.1\r\nHost: a\r\n\r\n"))
	f.Fail(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	for _, literal := range []bool{false, true} {
		if _, err := s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", Raw: &given, Literal: literal}); err != nil || !strings.HasSuffix(l.bytes(), *given.Text) {
			t.Errorf("sent %q, %v", l.bytes(), err)
		}
	}
}

// commits counts the transactions in the log of a project since its last checkpoint.
func commits(t *testing.T, path string) (n int) {
	t.Helper()
	log, err := os.ReadFile(path + "-wal")
	if err != nil || len(log) < 32 {
		t.Fatalf("got %d bytes, %v", len(log), err)
	}
	page := int(binary.BigEndian.Uint32(log[8:]))
	for at := 32; at+24+page <= len(log); at += 24 + page {
		if string(log[at+8:at+16]) != string(log[16:24]) {
			break // of an earlier log
		}
		if binary.BigEndian.Uint32(log[at+4:]) != 0 {
			n++
		}
	}
	return n
}

// Reading many hooks does not write to the disk for each: a sync takes milliseconds.
func TestReadingManyHooksIsOneChange(t *testing.T) {
	f, dir := hookdtest.NewFake(t, false), t.TempDir()
	s := withHookd(t, dir, f.Config)
	var names []string
	for _, h := range mustOOB(t, s, OOBRequest{Create: 60}).Hooks {
		name, _, _ := strings.Cut(h.Host, ".")
		names = append(names, name)
	}
	path := filepath.Join(dir, "projects", "test.db")
	mustOOB(t, s, OOBRequest{})
	before := commits(t, path)
	for _, name := range names[:30] {
		f.Fire(name, "dns", "192.0.2.7", map[string]string{"qname": "x", "qtype": "A"})
	}
	if got := mustOOB(t, s, OOBRequest{}); len(got.Interactions)+got.InteractionsLeft != 30 {
		t.Errorf("got %d and %d callbacks", len(got.Interactions), got.InteractionsLeft)
	}
	if n := commits(t, path) - before; n < 1 || n > 10 {
		t.Errorf("%d changes were made", n)
	}
	// The list of the hooks is read on from the last one shown.
	page := mustOOB(t, s, OOBRequest{})
	last := page.Hooks[len(page.Hooks)-1].ID
	rest := mustOOB(t, s, OOBRequest{Before: last})
	if len(page.Hooks) != hooksShown || page.HooksLeft != 60-hooksShown || rest.HooksLeft != 60-2*hooksShown || rest.Hooks[0].ID != "h40" {
		t.Errorf("got %d hooks and %d left, then %d after %s", len(page.Hooks), page.HooksLeft, rest.HooksLeft, last)
	}
}

// Nobody has to ask for what the hooks of a send receive.
func TestHooksOfASendAreRead(t *testing.T) {
	f := hookdtest.NewFake(t, true)
	s, l := withHookd(t, t.TempDir(), f.Config), newLab(t, response("", "ok"))
	mustSend(t, s, rawRequest(l.Target, "GET /{{oob}} HTTP/1.1\r\nHost: a\r\n\r\n"))
	for start := time.Now(); ; time.Sleep(time.Millisecond) {
		if _, calls := f.Counts(); calls > 1 { // the first one made the hook
			break
		}
		if time.Since(start) > 20*time.Second {
			t.Fatal("nobody reads the hooks")
		}
	}
}

// Hookd keeps the start of what is too long, and maybe half a secret with it.
func TestCutCallbacksHideTheirSecrets(t *testing.T) {
	f := hookdtest.NewFake(t, false)
	s, l := withHookd(t, t.TempDir(), f.Config), newLab(t, response("", "ok"))
	const secret = "k3y-of-the-session-0123456789"
	mustSend(t, s, rawRequest(l.Target, "GET /{{oob}} HTTP/1.1\r\nHost: a\r\nCookie: session="+secret+"\r\n\r\n"))
	name, _, _ := strings.Cut(hookName.FindString(l.bytes()), ".")
	const half = "k3y-of-the-sess"
	f.Fire(name, "http", "192.0.2.7", map[string]any{
		"method": "POST", "path": "/?from=" + half, "path_truncated": true, "headers": map[string]string{"User-Agent": "lab"},
		"body": `a "quoted" ` + half, "truncated": true,
	})
	got := mustOOB(t, s, OOBRequest{ID: "e1", Wait: true, TimeoutMS: 20000})
	if len(got.Interactions) != 1 {
		t.Fatalf("got %+v", got)
	}
	if want := "POST /?from=[secret:cut]\nUser-Agent: lab\n\na \"quoted\" [secret:cut]"; *got.Interactions[0].Content.Content.Text != want {
		t.Errorf("got %q", *got.Interactions[0].Content.Content.Text)
	}
	if found, err := s.Search(t.Context(), agent, SearchRequest{Text: half, In: "response"}); err != nil || len(found.Exchanges) != 0 {
		t.Errorf("the search confirms it: %+v, %v", found, err)
	}
	if found := search(t, s, SearchRequest{Text: half, In: "response"}); found != "e1" {
		t.Errorf("the owner finds %q", found)
	}
	if file := exported(t, s, agent); strings.Contains(file, half) || !strings.Contains(file, "User-Agent") {
		t.Error("the copy of an agent has the start of a secret, or lost the callback")
	}
	if !strings.Contains(exported(t, s, Owner), half) {
		t.Error("the copy of the owner lost it")
	}
}

// Each place has the form and the life that its name asks for, whatever the others ask.
func TestHooksOfSeveralLives(t *testing.T) {
	f := hookdtest.NewFake(t, true)
	s, l := withHookd(t, t.TempDir(), f.Config), newLab(t, response("", "ok"))
	answer, err := s.Send(t.Context(), agent, SendRequest{URL: l.url("/?a={{oob.http}}&b={{oob.https.7d}}&c={{oob}}&d={{oob.smtp.2d}}&e={{oob.7d}}")})
	if err != nil {
		t.Fatal(err)
	}
	const day = 24 * time.Hour
	sent := l.bytes()
	for i, want := range []struct {
		name, form string
		life       time.Duration
	}{{"a", "http://", day}, {"b", "https://", 7 * day}, {"c", "", day}, {"d", "", 2 * day}, {"e", "", 7 * day}} {
		h := answer.Exchanges[0].Hooks[i]
		if left := time.Until(h.Expires); h.Place != "query "+want.name || !strings.HasPrefix(h.Address, want.form+h.Host[:16]) || !strings.Contains(sent, want.name+"="+h.Address) || left > want.life || left < want.life-day/2 {
			t.Errorf("got %+v in %q, and not %+v", h, sent, want)
		}
	}
	// A server without mail says so, and nothing leaves.
	f.Set(false, day)
	if _, err := s.Send(t.Context(), agent, SendRequest{URL: l.url("/?a={{oob}}&b={{oob.smtp}}")}); kindOf(err) != KindOOB || !strings.Contains(err.Error(), "takes no mail") || l.bytes() != sent {
		t.Errorf("got %v", err)
	}
}

// A callback is that of the request with its address, in a sequence of several, and a list
// is read on from the last one shown.
func TestCallbacksOfASequence(t *testing.T) {
	f := hookdtest.NewFake(t, true)
	s, l := withHookd(t, t.TempDir(), f.Config), newLab(t, response("", "ok"))
	mustSend(t, s, rawRequest(l.Target, "GET /{{oob}} HTTP/1.1\r\nHost: a\r\n\r\n")) // e1 of s1
	text := "GET /{{oob}} HTTP/1.1\r\nHost: a\r\n\r\n"
	step := []StepRequest{{Send: &SendStep{Text: &text}}, {Read: &ReadStep{Responses: 1}}}
	played, err := s.Sequence(t.Context(), agent, SequenceRequest{Target: l.Target, Connections: []ConnectionRequest{{ID: "a", Steps: append(step, step...)}}}) // e2, e3 of s2
	if err != nil {
		t.Fatal(err)
	}
	fire := func(host, name string) {
		id, _, _ := strings.Cut(host, ".")
		f.Fire(id, "dns", "192.0.2.7", map[string]string{"qname": name, "qtype": "A"})
	}
	names := hookName.FindAllString(l.bytes(), -1)
	fire(names[0], "first")
	fire(played.Exchanges[0].Hooks[0].Host, "second")
	for range oobShown + 3 {
		fire(played.Exchanges[1].Hooks[0].Host, "third")
	}
	for id, want := range map[string]int{"e1": 1, "e2": 1, "e3": oobShown + 3, "s1": 1, "s2": oobShown + 4, "h2": 1} {
		got := mustOOB(t, s, OOBRequest{ID: id})
		if n := len(got.Interactions) + got.InteractionsLeft; n != want {
			t.Errorf("%s has %d callbacks, not %d", id, n, want)
		}
	}
	if got := mustOOB(t, s, OOBRequest{ID: "e2"}).Interactions[0]; got.Exchange != "e2" || got.Hook != "h2" || shown(got.Content) != "A second" {
		t.Errorf("got %+v", got)
	}
	page := mustOOB(t, s, OOBRequest{ID: "e3"})
	rest := mustOOB(t, s, OOBRequest{ID: "e3", Before: page.Interactions[len(page.Interactions)-1].ID})
	if len(page.Interactions) != oobShown || len(rest.Interactions) != 3 || rest.InteractionsLeft != 0 {
		t.Errorf("got %d callbacks, then %d", len(page.Interactions), len(rest.Interactions))
	}
}

// Anybody can call a hook: past a number, its callbacks are only counted, and the server
// may forget them.
func TestTooManyCallbacks(t *testing.T) {
	f := hookdtest.NewFake(t, true)
	s := withHookd(t, t.TempDir(), f.Config)
	name, _, _ := strings.Cut(mustOOB(t, s, OOBRequest{Create: 1}).Hooks[0].Host, ".")
	for _, more := range []int{maxInteractions - 1, 5, 2} {
		for range more {
			f.Fire(name, "dns", "192.0.2.7", map[string]string{"qname": "x", "qtype": "A"})
		}
		mustOOB(t, s, OOBRequest{})
	}
	if h := mustOOB(t, s, OOBRequest{}).Hooks[0]; h.Interactions != maxInteractions || h.NotKept != 6 || h.Lost != 0 || f.Kept(name) != 0 {
		t.Errorf("got %+v, and Hookd has %d", h, f.Kept(name))
	}
}

// A hook is read once more after its end, then no more: a wait for it has nothing to wait
// for.
func TestEndOfAHook(t *testing.T) {
	f := hookdtest.NewFake(t, true)
	f.Set(true, 500*time.Millisecond)
	s := withHookd(t, t.TempDir(), f.Config)
	hook := mustOOB(t, s, OOBRequest{Create: 1}).Hooks[0]
	name, _, _ := strings.Cut(hook.Host, ".")
	fire := func() { f.Fire(name, "dns", "192.0.2.7", map[string]string{"qname": "x", "qtype": "A"}) }
	fire()
	time.Sleep(time.Until(hook.Expires))
	if got := mustOOB(t, s, OOBRequest{}); len(got.Interactions) != 1 || got.Hooks[0].State != store.EndedExpired || got.Hooks[0].Unread {
		t.Errorf("got %+v", got)
	}
	fire()
	got := mustOOB(t, s, OOBRequest{ID: "h1", Wait: true, After: "i1", TimeoutMS: 60_000})
	if len(got.Interactions) != 0 || got.WaitedMS > 30_000 || f.Kept(name) != 1 {
		t.Errorf("got %+v, and Hookd has %d", got, f.Kept(name))
	}
}

func TestInvalidOOB(t *testing.T) {
	f := hookdtest.NewFake(t, true)
	s, l := withHookd(t, t.TempDir(), f.Config), newLab(t, response("", "ok"))
	mustSend(t, s, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	mustSend(t, s, rawRequest(l.Target, "GET /{{oob}} HTTP/1.1\r\nHost: a\r\n\r\n"))
	for _, r := range []OOBRequest{
		{Create: -1}, {Create: maxHooks + 1}, {Create: 1, ID: "e1"}, {Create: 1, Wait: true}, {TTL: "7d"}, {Create: 1, TTL: "7 days"},
		{Wait: true}, {TimeoutMS: 5}, {Wait: true, ID: "e2", TimeoutMS: maxWait.Milliseconds() + 1}, {From: -1}, {ID: "e1", From: 3},
		{ID: "x1"}, {ID: "e1"}, {After: "h1"}, {Before: "e1"}, {ID: "i1", Wait: true},
	} {
		if got, err := s.OOB(t.Context(), agent, r); kindOf(err) != KindInvalid {
			t.Errorf("%+v: got %+v, %v", r, got, err)
		}
	}
	for _, id := range []string{"e9", "s9", "h9", "i9"} {
		if _, err := s.OOB(t.Context(), agent, OOBRequest{ID: id}); kindOf(err) != KindNotFound {
			t.Errorf("%s: got %v", id, err)
		}
	}
	if made, _ := f.Counts(); made != 1 {
		t.Errorf("%d hooks were made", made)
	}
}

// A callback may bring a secret, which is one everywhere before an agent reads it there.
func TestSecretsOfACallback(t *testing.T) {
	const token = "Zk3v9QpL7xW2mT8r"
	f := hookdtest.NewFake(t, true)
	s, l := withHookd(t, t.TempDir(), f.Config), newLab(t, response("", "the token is "+token))
	mustSend(t, s, rawRequest(l.Target, "GET /{{oob}} HTTP/1.1\r\nHost: a\r\n\r\n"))
	name, _, _ := strings.Cut(hookName.FindString(l.bytes()), ".")
	f.Fire(name, "http", "192.0.2.7", map[string]any{"method": "GET", "path": "/", "headers": map[string]string{"Authorization": "Bearer " + token}})
	if _, err := s.OOB(t.Context(), Owner, OOBRequest{}); err != nil {
		t.Fatal(err)
	}
	page, err := s.Read(t.Context(), agent, ReadRequest{ID: "e1", View: "body"})
	if err != nil {
		t.Fatal(err)
	}
	if got := shown(page.Response.Body); got != "the token is [secret:authorization]" {
		t.Errorf("got %q", got)
	}
}

func TestOOBOff(t *testing.T) {
	s, l := newTest(t), newLab(t, response("", "ok"))
	for _, call := range []func() error{
		func() error {
			_, err := s.Send(t.Context(), agent, SendRequest{URL: l.url("/{{oob}}")})
			return err
		},
		func() error { _, err := s.OOB(t.Context(), agent, OOBRequest{Create: 1}); return err },
	} {
		if err := call(); kindOf(err) != KindOOB || !strings.Contains(err.Error(), "voight hookd set") {
			t.Errorf("got %v", err)
		}
	}
	if l.bytes() != "" {
		t.Error("something was sent")
	}
	if got := mustOOB(t, s, OOBRequest{}); got.Off == "" {
		t.Errorf("got %+v", got)
	}
}

// A copy of the project does not read the hooks in place of the project, and has no
// secret of theirs.
func TestCopiesLeaveTheHooks(t *testing.T) {
	f := hookdtest.NewFake(t, true)
	s, l := withHookd(t, t.TempDir(), f.Config), newLab(t, response("", "ok"))
	if _, err := s.Send(t.Context(), agent, SendRequest{URL: l.url("/{{oob}}")}); err != nil {
		t.Fatal(err)
	}
	ctx, p, release, err := s.use(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	secrets, err := p.store.HookSecrets(ctx)
	release()
	if err != nil || len(secrets) != 1 {
		t.Fatalf("got %d secrets, %v", len(secrets), err)
	}
	for _, actor := range []string{Owner, agent} {
		if file := exported(t, s, actor); strings.Contains(file, secrets[0]) || strings.Contains(file, hookdtest.Key) {
			t.Errorf("the copy of %s has a secret", actor)
		}
	}
	if all, _ := json.Marshal(mustOOB(t, s, OOBRequest{})); strings.Contains(string(all), secrets[0]) {
		t.Error("an answer has the secret")
	}
	if _, err := s.Export(t.Context(), Owner, filepath.Join(s.projectsDir(), "copy.db")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open("copy", MustExist); err != nil {
		t.Fatal(err)
	}
	name, _, _ := strings.Cut(hookName.FindString(l.bytes()), ".")
	f.Fire(name, "dns", "192.0.2.7", map[string]string{"qname": "x", "qtype": "A"})
	if got := mustOOB(t, s, OOBRequest{}); len(got.Hooks) != 1 || got.Hooks[0].State != store.EndedCopied || len(got.Interactions) != 0 || f.Kept(name) != 1 {
		t.Errorf("got %+v, and Hookd has %d", got, f.Kept(name))
	}
}

// The real Hookd, with both kinds of callbacks.
func TestRealHookd(t *testing.T) {
	for _, owned := range []bool{true, false} {
		t.Run(fmt.Sprint(owned), func(t *testing.T) {
			real := hookdtest.Real(t, owned)
			s, l := withHookd(t, t.TempDir(), real.Config), newLab(t, response("", "ok"))
			answer, err := s.Send(t.Context(), agent, SendRequest{URL: l.url("/?u={{oob.http}}")})
			if err != nil {
				t.Fatal(err)
			}
			resp, err := real.Client().Get(answer.Exchanges[0].Hooks[0].Address + "/found")
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			got := mustOOB(t, s, OOBRequest{ID: "e1", Wait: true, TimeoutMS: 20000})
			if !slices.ContainsFunc(got.Interactions, func(i Interaction) bool {
				return i.Type == "http" && strings.HasPrefix(*i.Content.Content.Text, "GET /found\n")
			}) {
				t.Errorf("got %+v", got)
			}
		})
	}
}
