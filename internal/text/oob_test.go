package text

import (
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/internal/hookd"
	"github.com/JoshuaMart/voight/internal/hookd/hookdtest"
	"github.com/JoshuaMart/voight/internal/service"
)

// "Nothing came" is said of the hooks that Hookd was asked about, and of no other.
func TestNoCallbackSaysWhoWasAsked(t *testing.T) {
	first, second := hookdtest.NewFake(t, false), hookdtest.NewFake(t, false)
	var set atomic.Pointer[hookd.Config]
	set.Store(&first.Config)
	dir := t.TempDir()
	s, err := service.New(service.Options{Dir: dir, Hookd: func() (hookd.Config, error) { return *set.Load(), nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Stop() })
	if _, err := s.Open("one", service.MustCreate); err != nil {
		t.Fatal(err)
	}
	ask := func(r service.OOBRequest) string {
		t.Helper()
		answer, err := s.OOB(t.Context(), service.Owner, r)
		if err != nil {
			t.Fatal(err)
		}
		return OOB(answer)
	}
	const asked = "Hookd answers, and has none"
	ask(service.OOBRequest{Create: 1})
	if got := ask(service.OOBRequest{ID: "h1"}); !strings.Contains(got, asked) {
		t.Errorf("got %s", got)
	}

	// On another server, a wait has nothing to wait for.
	set.Store(&second.Config)
	start := time.Now()
	got := ask(service.OOBRequest{ID: "h1", Wait: true, TimeoutMS: 20000})
	if strings.Contains(got, asked) || !strings.Contains(got, "on another Hookd server") || time.Since(start) > 10*time.Second {
		t.Errorf("after %s, got %s", time.Since(start), got)
	}
	ask(service.OOBRequest{Create: 1})

	// So has a copy.
	if _, err := s.Export(t.Context(), service.Owner, filepath.Join(dir, "projects", "two.db")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open("two", service.MustExist); err != nil {
		t.Fatal(err)
	}
	if got := ask(service.OOBRequest{ID: "h2"}); strings.Contains(got, asked) || !strings.Contains(got, "a copy of") {
		t.Errorf("got %s", got)
	}
}

// What a hook may have missed is said: no callback is then no proof.
func TestWhatHooksMissed(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	hooks := []service.Hook{
		{ID: "h4", Address: "http://a", Exchange: "e2", Place: "query u\n", State: "alive", Expires: at, Interactions: 2, Lost: 3, NotKept: 4},
		{ID: "h3", Address: "http://b", Sequence: "s2", State: "unknown", Unread: true},
		{ID: "h2", Address: "http://c", State: "expired", Expires: at, Unread: true, ReadAt: at},
	}
	content := &service.Excerpt{Content: service.NewBytes([]byte("GET / HTTP/1.1")), Size: 14}
	same(t, OOB(&service.OOB{
		Asked: "e2", Failing: "no answer", Since: at, Elsewhere: 1, Hooks: hooks, HooksLeft: 5, InteractionsLeft: 6,
		Interactions: []service.Interaction{{ID: "i2", Hook: "h4", Exchange: "e2", Place: "query u", Type: "http", At: at, Source: "192.0.2.1", Content: content}, {ID: "i1", Hook: "h4", Type: "dns", At: at, Source: "192.0.2.1"}},
	}), `HOOKD IS NOT READ since 2026-01-02T03:04:05Z: no answer. What the hooks received meanwhile is not known
1 hooks are on a Hookd server that is not the one set now: nobody reads them
i2  HTTP from 192.0.2.1  2026-01-02T03:04:05Z  to e2, hook h4  in query u, 14 bytes:
--- target data ---
GET / HTTP/1.1
--- end ---
i1  DNS from 192.0.2.1  2026-01-02T03:04:05Z  to h4  read it with: oob i1
cut: 6 older callbacks, read on with: oob e2 --before i1
hook h4  http://a  e2  in query u\n  until 2026-01-02T03:04:05Z  2 callbacks  3 CALLBACKS LOST: Hookd erased them before they were read  4 callbacks not kept, for lack of room
hook h3  http://b  s2  NO LONGER ON HOOKD before its end: it receives nothing  it was never read: what came later is not known
hook h2  http://c  expired since 2026-01-02T03:04:05Z  it was last read at 2026-01-02T03:04:05Z: what came later is not known
cut: 5 older hooks, read on with: oob e2 --before h2
`)
	// Nor is anything said of what Hookd has when it does not answer.
	if got := OOB(&service.OOB{Failing: "no answer", Waited: true, WaitedMS: 30_000, Hooks: hooks[:1]}); !strings.Contains(got, "no callback in 30000 ms\n") {
		t.Errorf("got %s", got)
	}
	// Beside a send, a hook says how to read or to wait.
	for want, all := range map[string][]service.Hook{"read their callbacks with: oob e2\n": hooks, "wait for their callbacks with: oob e2 --wait\n": hooks[1:]} {
		s := answered("e2", 200)
		s.Exchanges[0].Hooks, s.Exchanges[0].MoreHooks = all, 7
		if got := Send(s); !strings.HasSuffix(got, "cut: 7 more hooks, find those with a callback with: oob e2\n"+want) {
			t.Errorf("got %s", got)
		}
	}
}

// A hook that Hookd lost is asked for until its end: it is not one that nobody reads.
func TestNoCallbackOfALostHook(t *testing.T) {
	got := OOB(&service.OOB{Asked: "h1", Hooks: []service.Hook{{ID: "h1", State: "unknown", At: time.Now(), Expires: time.Now().Add(time.Hour)}}})
	if strings.Contains(got, "is read any more") || !strings.Contains(got, "does not have these hooks") {
		t.Errorf("got %s", got)
	}
}
