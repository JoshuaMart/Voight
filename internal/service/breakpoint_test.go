package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// holding sets a breakpoint, and returns its events once it is set.
func holding(t *testing.T, s *Service, r HoldRequest) (events chan HoldEvent, stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	events = make(chan HoldEvent, 100)
	ended := make(chan error, 1)
	go func() {
		ended <- s.Hold(ctx, Owner, r, func(e HoldEvent) error { events <- e; return nil })
	}()
	if first := nextEvent(t, events); first.Held != nil || first.Left != nil {
		t.Errorf("got %+v", first)
	}
	stop = func() {
		cancel()
		if err := <-ended; !errors.Is(err, context.Canceled) {
			t.Errorf("the breakpoint ended with %v", err)
		}
	}
	return events, stop
}

func nextEvent(t *testing.T, events chan HoldEvent) HoldEvent {
	t.Helper()
	select {
	case e := <-events:
		return e
	case <-time.After(20 * time.Second):
		t.Fatal("no event")
	}
	return HoldEvent{}
}

func TestBreakpoint(t *testing.T) {
	s, address := withProxy(t)
	answer := response("", "hello")
	l := newLab(t, answer)
	events, stop := holding(t, s, HoldRequest{Host: "127.0.0.1", Method: "get", Path: "/held"})
	b := visitThrough(t, address)
	b.ask(get(l, "127.0.0.1", "/free"), answer)

	asked := func(path string) chan struct{} {
		done := make(chan struct{})
		go func() { defer close(done); b.ask(get(l, "127.0.0.1", path), answer) }()
		return done
	}
	done := asked("/held?a=1")
	h := nextEvent(t, events).Held
	if h == nil || h.ID != "b1" || h.Method != "GET" || h.Path != "/held?a=1" || h.Protocol != "http/1.1" || h.Port != l.Port || h.Until.Sub(h.Since) != time.Minute {
		t.Fatalf("got %+v", h)
	}
	if v := status(t, s); v.Held != 1 {
		t.Errorf("%d are held", v.Held)
	}
	bad := NewBytes([]byte("GET / HTTP/1.1\r\n"))
	if _, err := s.Release(t.Context(), Owner, ReleaseRequest{ID: "b1", Raw: &bad}); err == nil || !strings.Contains(err.Error(), "blank line") {
		t.Errorf("got %v", err)
	}
	other := NewBytes([]byte("GET /other HTTP/1.1\r\nHost: x\r\n\r\n"))
	left, err := s.Release(t.Context(), Owner, ReleaseRequest{ID: "b1", Raw: &other})
	if err != nil || left.Exchange != "e2" || left.Expired {
		t.Fatalf("got %+v, %v", left, err)
	}
	<-done
	if e := nextEvent(t, events); e.Left == nil || *e.Left != *left {
		t.Errorf("got %+v", e.Left)
	}
	if _, err := s.Release(t.Context(), Owner, ReleaseRequest{ID: "b1"}); kindOf(err) != KindNotFound {
		t.Errorf("got %v", err)
	}
	r, err := s.Read(t.Context(), Owner, ReadRequest{ID: "e2", Side: "browser-request"})
	if err != nil || r.Exchange.Path != "/other" || len(r.Exchange.Rules) != 1 || !strings.HasSuffix(r.Exchange.Rules[0], "and changed it") {
		t.Errorf("got %+v, %v", r, err)
	}

	// Without its caller, nothing waits.
	done = asked("/held")
	nextEvent(t, events)
	stop()
	<-done
	<-asked("/held")
	if v := status(t, s); v.Held != 0 {
		t.Errorf("%d are held", v.Held)
	}

	// Nor past its time.
	events, stop = holding(t, s, HoldRequest{Seconds: 1})
	done = asked("/held")
	nextEvent(t, events)
	<-done
	if e := nextEvent(t, events); e.Left == nil || !e.Left.Expired || e.Left.Exchange != "e5" {
		t.Errorf("got %+v", e.Left)
	}
	stop()
}

// A project closes while a request waits: it does not wait for it, and the page is told
// why.
func TestBreakpointOfAClosedProject(t *testing.T) {
	s, address := withProxy(t)
	l := newLab(t, response("", "hello"))
	events, ended := make(chan HoldEvent, 100), make(chan error, 1)
	go func() {
		ended <- s.Hold(t.Context(), Owner, HoldRequest{}, func(e HoldEvent) error { events <- e; return nil })
	}()
	nextEvent(t, events)
	b := visitThrough(t, address)
	io.WriteString(b, get(l, "127.0.0.1", "/held"))
	if h := nextEvent(t, events).Held; h == nil {
		t.Fatal("nothing is held")
	}
	if _, err := s.Open("other", MustCreate); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; !errors.Is(err, errProjectClosed) {
		t.Errorf("the breakpoint ended with %v", err)
	}
	if got := l.bytes(); got != "" {
		t.Errorf("the target received %q", got)
	}
}

func TestBreakpointRefusals(t *testing.T) {
	s := newTest(t)
	yield := func(HoldEvent) error { return errors.New("it was set") }
	for _, r := range []HoldRequest{{Host: "a b"}, {Seconds: -1}, {Seconds: 301}} {
		if err := s.Hold(t.Context(), Owner, r, yield); kindOf(err) != KindInvalid {
			t.Errorf("%+v: %v", r, err)
		}
	}
	// A page that waits for an agent that waits for the page would never end.
	if err := s.Hold(t.Context(), "agent:a", HoldRequest{}, yield); !errors.Is(err, errAgentHold) {
		t.Error(err)
	}
	if _, err := s.Release(t.Context(), "agent:a", ReleaseRequest{ID: "b1"}); !errors.Is(err, errAgentHold) {
		t.Error(err)
	}
}
