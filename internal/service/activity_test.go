package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/internal/hookd/hookdtest"
	"github.com/JoshuaMart/voight/internal/store"
)

// followed makes a call as a transport does.
func followed[Request Asker, Answer any](t *testing.T, s *Service, actor, name string, r Request, do func(context.Context, string, Request) (Answer, error)) (Answer, error) {
	t.Helper()
	return Follow(t.Context(), s, actor, name, r, func(ctx context.Context) (Answer, error) { return do(ctx, actor, r) })
}

func activity(t *testing.T, s *Service, r ActivityRequest) *Activity {
	t.Helper()
	a, err := s.Activity(t.Context(), Owner, r)
	if err != nil {
		t.Fatalf("%+v: %v", r, err)
	}
	return a
}

func lines(a *Activity) (all []string) {
	for _, c := range a.Calls {
		line := strings.TrimSpace(c.Name + " " + c.About)
		for _, part := range []string{c.Asked, c.Found, c.Error} {
			if part != "" {
				line += " | " + part
			}
		}
		for _, e := range c.Exchanges {
			line += " > " + e.ID
		}
		all = append(all, line)
	}
	return all
}

func TestActivity(t *testing.T) {
	f := hookdtest.NewFake(t, true)
	s, l := withHookd(t, t.TempDir(), f.Config), newLab(t, response("", "hello"))
	const secret = "0123456789abcdef"
	mustSend(t, s, rawRequest(l.Target, "GET /doc?id=1 HTTP/1.1\r\nHost: a\r\nCookie: session="+secret+"\r\n\r\n"))
	if a := activity(t, s, ActivityRequest{}); len(a.Agents)+len(a.Calls) != 0 {
		t.Errorf("the owner's calls are there: %+v", a)
	}

	followed(t, s, agent, "search", SearchRequest{Path: "doc", Status: []string{"4xx", "200"}}, s.Search)
	followed(t, s, agent, "read", ReadRequest{ID: "e1", Side: "response", Grep: "ell"}, s.Read)
	followed(t, s, agent, "configure", ConfigureRequest{Identities: []IdentityRequest{{Name: "bob", From: "e1", Take: []string{"cookie.session"}, Headers: []string{"X-Key: " + secret + "2"}, Tokens: []string{"csrf=" + secret + "3"}}}}, s.Configure)
	followed(t, s, agent, "replay", ReplayRequest{ID: "e1", As: []string{"bob", Anonymous}, Edits: edits(t, `{"op":"set","part":"query","name":"id","value":"2"},{"op":"convert","to":"POST"}`)}, s.Replay)
	followed(t, s, agent, "note", NoteRequest{ID: "e2", Tag: []string{"idor"}, Text: "Same body.\nFor both."}, s.Note)
	raw := NewBytes([]byte("GET /{{oob}} HTTP/1.1\r\nHost: a\r\n\r\n"))
	followed(t, s, agent, "send", SendRequest{Raw: &raw, Target: &l.Target}, s.Send)
	followed(t, s, agent, "read", ReadRequest{ID: "e99"}, s.Read)
	followed(t, s, "agent:other", "search", SearchRequest{Text: strings.Repeat("a", 5000)}, s.Search)
	followed(t, s, Owner, "search", SearchRequest{}, s.Search)
	s.Misread(t.Context(), agent, "search", invalid("no field txet"))

	target := addressOf(&l.Target)
	want := []string{
		"search | no field txet",
		"search | text (5000 bytes) | 0 exchanges",
		"read e99 | e99 does not exist in this project",
		"send | raw GET /{{oob}} HTTP/1.1 (34 bytes); to " + target + " > e4",
		"note e2 | tag idor; Same body.\nFor both.",
		"replay e1 | as bob, anonymous; set query id = 2; convert to POST > e2 > e3",
		"configure | identity bob, from e1, take cookie.session, headers X-Key, tokens csrf",
		"read e1 | response; grep ell | 1 match",
		"search | path doc; status 4xx, 200 | 1 exchange",
	}
	a := activity(t, s, ActivityRequest{})
	if got := lines(a); !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(a.Agents) != 2 || a.Agents[1].Name != "test" || a.Agents[1].Calls != 8 || len(a.Agents[1].Running) != 0 {
		t.Errorf("got %+v", a.Agents)
	}
	if replay := a.Calls[5]; replay.Made != 2 || replay.Statuses[200] != 2 || replay.Ended.Before(replay.At) {
		t.Errorf("got %+v", replay)
	}
	for kind, want := range map[string]int{"read": 5, "send": 2, "note": 1, "configure": 1, "failed": 2, "callback": 0} {
		a := activity(t, s, ActivityRequest{Kind: kind})
		if len(a.Calls) != want {
			t.Errorf("%s: got %q", kind, lines(a))
		}
		for _, c := range a.Calls {
			if c.Kind != kind && kind != "failed" {
				t.Errorf("%s is %q, and comes with %q", c.Name, c.Kind, kind)
			}
		}
	}
	if got := lines(activity(t, s, ActivityRequest{Agent: "other"})); len(got) != 1 {
		t.Errorf("got %q", got)
	}

	// The callbacks come among the calls, and each is on one page only.
	hooks, err := s.OOB(t.Context(), agent, OOBRequest{})
	if err != nil || len(hooks.Hooks) != 1 {
		t.Fatalf("got %+v, %v", hooks, err)
	}
	f.Fire(strings.Split(hooks.Hooks[0].Address, ".")[0], "http", "192.0.2.1", map[string]any{"method": "GET", "path": "/a?" + secret})
	followed(t, s, agent, "oob", OOBRequest{ID: "e4", Wait: true, TimeoutMS: 5000}, s.OOB)
	for range 3 { // they make a page without it
		followed(t, s, agent, "search", SearchRequest{Limit: 1}, s.Search)
	}
	var got []string
	callbacks := 0
	for before, first := "", true; first || before != ""; first = false {
		a := activity(t, s, ActivityRequest{Before: before, Limit: 3})
		got, before, callbacks = append(got, lines(a)...), a.Before, callbacks+len(a.Callbacks)
	}
	recent := "search | limit 1 | 1 exchange and more"
	if want := append([]string{recent, recent, recent, "oob e4 | wait 5s | 1 callback"}, want...); !slices.Equal(got, want) || callbacks != 1 {
		t.Errorf("got %d callbacks and\n%s", callbacks, strings.Join(got, "\n"))
	}
	alone := activity(t, s, ActivityRequest{Kind: "callback", Agent: "test"})
	if len(alone.Callbacks) != 1 || alone.Callbacks[0].Exchange != "e4" || !strings.HasPrefix(shown(alone.Callbacks[0].Content), "GET /a?"+secret) {
		t.Errorf("got %+v", alone.Callbacks)
	}
	hidden, err := s.Activity(t.Context(), agent, ActivityRequest{Kind: "callback"})
	if err != nil || strings.Contains(shown(hidden.Callbacks[0].Content), secret) {
		t.Errorf("an agent sees %+v, %v", hidden, err)
	}

	f.Fire(strings.Split(hooks.Hooks[0].Address, ".")[0], "dns", "192.0.2.1", map[string]any{"qname": "a", "qtype": "A"})
	s.OOB(t.Context(), Owner, OOBRequest{})
	last := activity(t, s, ActivityRequest{Kind: "callback", Limit: 1})
	rest := activity(t, s, ActivityRequest{Kind: "callback", Limit: 1, Before: last.Before})
	if len(last.Callbacks) != 1 || last.Callbacks[0].ID != "i2" || len(rest.Callbacks) != 1 || rest.Callbacks[0].ID != "i1" || rest.Before != "" {
		t.Errorf("got %+v, then %+v", last, rest)
	}

	// What the scope refuses is a failure, and says which exchange.
	s.Configure(t.Context(), Owner, ConfigureRequest{Allowed: &[]string{"elsewhere.test"}})
	followed(t, s, agent, "replay", ReplayRequest{ID: "e1"}, s.Replay)
	followed(t, s, agent, "replay", ReplayRequest{ID: "e1", As: []string{"bob", Anonymous}}, s.Replay)
	failed := activity(t, s, ActivityRequest{Kind: "failed"})
	if len(failed.Calls) != 4 || !strings.Contains(failed.Calls[1].Error, "outside the scope") || len(failed.Calls[1].Exchanges) != 1 || failed.Calls[0].Exchanges[1].NotSent == "" {
		t.Errorf("got %q", lines(failed))
	}

	for _, r := range []ActivityRequest{{Kind: "nope"}, {Before: "e1"}, {Before: "c"}, {Before: "c1", Kind: "callback"}, {Limit: -1}, {Limit: 501}} {
		if a, err := s.Activity(t.Context(), Owner, r); err == nil {
			t.Errorf("%+v gave %+v", r, a)
		}
	}
}

// A call shows while it runs, and a project that closes ends it.
func TestRunningCall(t *testing.T) {
	s := newTest(t)
	started, done := make(chan bool), make(chan error, 1)
	go func() {
		_, err := Follow(t.Context(), s, agent, "oob", OOBRequest{Wait: true, ID: "e1"}, func(ctx context.Context) (*OOB, error) {
			var answer *OOB
			var failure error
			ctx, _, over, err := enter(ctx, s, agent, &answer, &failure)
			if err != nil {
				return nil, err
			}
			defer over()
			close(started)
			<-ctx.Done()
			return nil, stopped(context.Cause(ctx))
		})
		done <- err
	}()
	<-started
	a := activity(t, s, ActivityRequest{Limit: 1})
	if len(a.Agents) != 1 || len(a.Agents[0].Running) != 1 || a.Agents[0].Running[0].Asked != "wait 30s" || !a.Calls[0].Ended.IsZero() {
		t.Errorf("got %+v", a)
	}
	if _, err := s.Open("other", MustCreate); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, errProjectClosed) {
		t.Errorf("got %v", err)
	}

	// One that a crash cut is no longer running.
	if _, err := s.Open("test", MustExist); err != nil {
		t.Fatal(err)
	}
	if _, err := s.project.store.BeginCall(store.Call{Actor: agent, At: time.Now(), Name: "read"}); err != nil {
		t.Fatal(err)
	}
	s.Open("other", MustExist)
	s.Open("test", MustExist)
	a = activity(t, s, ActivityRequest{})
	if len(a.Agents[0].Running) != 0 || len(a.Calls) != 2 || !strings.Contains(a.Calls[0].Error, "stopped before the end") || a.Calls[1].Error != errProjectClosed.Message {
		t.Errorf("got %q, %+v", lines(a), a.Agents)
	}
}

// saysClosed compares what the error says: that of an agent is a copy.
func saysClosed(err error) bool {
	return kindOf(err) == KindStopped && err.Error() == errProjectClosed.Message
}

// A call that another project overtakes sends nothing there, and nothing under the number
// of another call.
func TestCallOvertaken(t *testing.T) {
	s, l := newTest(t), newLab(t, response("", "hello"))
	raw, opened := NewBytes([]byte("GET / HTTP/1.1\r\nHost: a\r\n\r\n")), make(chan error, 1)
	_, err := Follow(t.Context(), s, agent, "send", SendRequest{Raw: &raw}, func(ctx context.Context) (*Sequence, error) {
		go func() {
			_, err := s.Open("other", MustCreate)
			opened <- err
		}()
		for {
			s.mu.RLock()
			name := s.project.name
			s.mu.RUnlock()
			if name == "other" {
				break
			}
			time.Sleep(time.Millisecond)
		}
		return s.Send(ctx, agent, SendRequest{Raw: &raw, Target: &l.Target})
	})
	if !saysClosed(err) {
		t.Errorf("got %v", err)
	}
	if err := <-opened; err != nil {
		t.Fatal(err)
	}
	if got := search(t, s, SearchRequest{}); got != "" {
		t.Errorf("the other project has %s", got)
	}
}

// A project that closes while a connection opens says so, in the answer and in the
// history.
func TestClosedWhileConnecting(t *testing.T) {
	s := newTest(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	raw, done := NewBytes([]byte("GET / HTTP/1.1\r\nHost: a\r\n\r\n")), make(chan error, 1)
	go func() {
		_, err := s.Send(t.Context(), agent, SendRequest{Raw: &raw, Target: &Target{Scheme: "https", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port}})
		done <- err
	}()
	conn, err := listener.Accept() // and no handshake
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := s.Open("other", MustCreate); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !saysClosed(err) {
		t.Errorf("got %v", err)
	}
	if _, err := s.Open("test", MustExist); err != nil {
		t.Fatal(err)
	}
	e, err := s.project.store.Exchange(t.Context(), 1)
	if err != nil || !strings.HasSuffix(e.Unsent, ": "+errProjectClosed.Message) {
		t.Errorf("got %+v, %v", e, err)
	}
}

// A disk without room keeps no agent from reading.
func TestCallOnAFullDisk(t *testing.T) {
	s, l := newTest(t), newLab(t, response("", "hello"))
	mustSend(t, s, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	if err := s.project.store.LimitSize(1); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		if _, err := followed(t, s, agent, "read", ReadRequest{ID: "e1", Grep: strings.Repeat("a", maxValue)}, s.Read); err != nil {
			t.Fatal(err)
		}
	}
	if a := activity(t, s, ActivityRequest{Limit: 500}); len(a.Calls) == 200 {
		t.Error("the disk had room")
	}
	if err := s.project.store.LimitSize(0); err != nil {
		t.Fatal(err)
	}
}

// A bug in a call is told to its caller, who may have sent something, and the call ends.
func TestCallThatPanics(t *testing.T) {
	s := newTest(t)
	defer log.SetOutput(log.Writer())
	var told strings.Builder
	log.SetOutput(&told)
	for _, actor := range []string{agent, Owner} {
		answer, err := Follow(t.Context(), s, actor, "send", SendRequest{URL: "http://a/"}, func(context.Context) (*Sequence, error) {
			var none []int
			return &Sequence{ID: "s1"}, fmt.Errorf("%d", none[len(actor)])
		})
		if answer != nil || kindOf(err) != KindInternal || !strings.Contains(err.Error(), "in the history") {
			t.Errorf("%s: got %v and %v", actor, answer, err)
		}
	}
	if !strings.Contains(told.String(), "index out of range") || !strings.Contains(told.String(), "activity_test.go") {
		t.Errorf("the log has %s", told.String())
	}
	a, err := s.Activity(t.Context(), Owner, ActivityRequest{Limit: 5})
	if err != nil || len(a.Calls) != 1 || a.Calls[0].Error == "" || a.Calls[0].Ended.IsZero() {
		t.Errorf("got %+v, %v", a, err)
	}
}
