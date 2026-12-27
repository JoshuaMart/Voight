package scope

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestContains(t *testing.T) {
	tests := []struct {
		allowed, excluded string
		in, out           string
	}{
		{"", "", "lab.test 10.0.0.1 ::1", ""},
		{"lab.test", "", "lab.test LAB.test. ", "a.lab.test xlab.test lab.test.evil"},
		{"*.lab.test", "", "a.lab.test a.b.LAB.test", "lab.test xlab.test"},
		{"", "cdn.lab.test", "lab.test other.test", "cdn.lab.test"},
		{"*.lab.test", "admin.lab.test", "a.lab.test", "admin.lab.test other.test"},
		{"bücher.test", "", "xn--bcher-kva.test BÜCHER.test", "bucher.test"},
		{"127.0.0.1,[::1]", "", "127.0.0.1 ::1 [::1] 0:0:0:0:0:0:0:1 ::ffff:127.0.0.1", "127.0.0.2 localhost"},
	}
	list := func(s string) []string {
		return strings.FieldsFunc(s, func(r rune) bool { return r == ',' })
	}
	for _, test := range tests {
		s, err := New(list(test.allowed), list(test.excluded))
		if err != nil {
			t.Fatal(err)
		}
		for host := range strings.FieldsSeq(test.in) {
			if !s.Contains(host) {
				t.Errorf("%+v: %s is out of scope", s, host)
			}
		}
		for host := range strings.FieldsSeq(test.out) {
			if s.Contains(host) {
				t.Errorf("%+v: %s is in scope", s, host)
			}
		}
	}
}

func TestInvalidPatterns(t *testing.T) {
	for _, p := range []string{"", "*", "*.", "a.*.test", "https://lab.test", "lab.test:80", "lab.test/a", "*.10.0.0.1", "a b"} {
		if s, err := New([]string{p}, nil); err == nil {
			t.Errorf("%q was accepted as %v", p, s.Allowed)
		}
		if _, err := New(nil, []string{p}); err == nil {
			t.Errorf("%q was accepted as an exclusion", p)
		}
	}
}

func TestRefusal(t *testing.T) {
	s, _ := New([]string{"*.Lab.test"}, []string{"admin.lab.test"})
	want := `host "cdn.example.com" is outside the scope of Voight (allowed: *.lab.test; excluded: admin.lab.test)`
	if got := s.Refusal("CDN.example.com"); got != want {
		t.Errorf("got %s", got)
	}
}

func TestLimiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		var l Limiter
		wait := func(host string, n int, want time.Duration) {
			t.Helper()
			got, err := l.Reserve(ctx, host, n)
			if err != nil || (got-want).Abs() > time.Millisecond {
				t.Errorf("%d requests to %s waited %v, %v, want %v", n, host, got, err, want)
			}
		}
		wait("a", 1000, 0) // no limit
		l.SetRate(2)
		wait("a", 1, 0)
		wait("A.", 1, 0)
		wait("a", 1, 500*time.Millisecond)
		wait("b", 1, 0) // another host has its own
		time.Sleep(time.Minute)
		wait("a", 10, 0) // a full bucket lets a large sequence go
		wait("a", 1, 4500*time.Millisecond)

		// A reservation given up costs nothing to the next one.
		time.Sleep(time.Minute)
		wait("a", 2, 0)
		short, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
		defer cancel()
		if _, err := l.Reserve(short, "a", 2); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v", err)
		}
		wait("a", 1, 490*time.Millisecond)

		l.SetRate(0.5) // slower than one per second
		wait("a", 1, 0)
		wait("a", 1, 2*time.Second)
		l.SetRate(0)
		wait("a", 1000, 0)
	})
}

// A caller that has to go learns why, whether it had to wait or not.
func TestLimiterSaysWhy(t *testing.T) {
	why := errors.New("the project was closed")
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(why)
	for _, rate := range []float64{0, 1} {
		var l Limiter
		l.SetRate(rate)
		for range 2 {
			if _, err := l.Reserve(ctx, "a", 1); err != why {
				t.Errorf("at %v a second, got %v", rate, err)
			}
		}
	}
}

// The interface tells where an account goes too: its tests read the same cases.
func TestSharedHosts(t *testing.T) {
	var shared struct {
		Hosts []struct {
			Pattern string `json:"pattern"`
			Host    string `json:"host"`
			Match   bool   `json:"match"`
		} `json:"hosts"`
	}
	content, err := os.ReadFile("../../testdata/shared.json")
	if err == nil {
		err = json.Unmarshal(content, &shared)
	}
	if err != nil || len(shared.Hosts) == 0 {
		t.Fatal(err)
	}
	for _, c := range shared.Hosts {
		if got := Match(c.Pattern, c.Host); got != c.Match {
			t.Errorf("%s, %s: got %v", c.Pattern, c.Host, got)
		}
	}
}

// A caller that had already gone takes nothing from the next one.
func TestLimiterGivesBackAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l Limiter
		l.SetRate(1)
		gone, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := l.Reserve(gone, "a", 1); err == nil {
			t.Error("no error")
		}
		if wait, err := l.Reserve(t.Context(), "a", 1); wait != 0 || err != nil {
			t.Errorf("the next one waited %v, %v", wait, err)
		}
	})
}
