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

// A hook that Hookd lost is asked for until its end: it is not one that nobody reads.
func TestNoCallbackOfALostHook(t *testing.T) {
	got := OOB(&service.OOB{Asked: "h1", Hooks: []service.Hook{{ID: "h1", State: "unknown", At: time.Now(), Expires: time.Now().Add(time.Hour)}}})
	if strings.Contains(got, "is read any more") || !strings.Contains(got, "does not have these hooks") {
		t.Errorf("got %s", got)
	}
}
