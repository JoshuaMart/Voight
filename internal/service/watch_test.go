package service

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWatch(t *testing.T) {
	s := newTest(t)
	lab := newLab(t, response("", "hello"))
	events := make(chan Event, 100)
	done := make(chan error, 1)
	go func() {
		done <- s.Watch(t.Context(), func(e Event) error { events <- e; return nil })
	}()
	next := func(why string) {
		t.Helper()
		select {
		case e := <-events:
			if e.Project != "test" {
				t.Errorf("%s: got %+v", why, e)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: no event", why)
		}
	}
	next("the start")
	mustSend(t, s, rawRequest(lab.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	next("a send")
	// What a send records may take more than one event. The last one comes after the
	// last change.
	for quiet := false; !quiet; {
		select {
		case <-events:
		case <-time.After(3 * watchPace):
			quiet = true
		}
	}
	if _, err := s.Note(t.Context(), Owner, NoteRequest{ID: "e1", Tag: []string{"seen"}}); err != nil {
		t.Fatal(err)
	}
	next("a tag")

	if _, err := s.Open("other", MustCreate); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, errProjectClosed) {
		t.Errorf("got %v", err)
	}
}

func TestWatchEnds(t *testing.T) {
	s := newTest(t)
	broken := errors.New("the reader left")
	if err := s.Watch(t.Context(), func(Event) error { return broken }); !errors.Is(err, broken) {
		t.Errorf("got %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if err := s.Watch(ctx, func(Event) error { cancel(); return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	s.Stop()
	if err := s.Watch(t.Context(), func(Event) error { return nil }); !errors.Is(err, errStopping) {
		t.Errorf("got %v", err)
	}
}
