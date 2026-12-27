package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// An event comes once the change is in the file, and a burst of changes makes a few.
func TestWatch(t *testing.T) {
	s := newTest(t)
	lab := newLab(t, response("", "hello"))
	note := func(tag string) {
		if _, err := s.Note(t.Context(), Owner, NoteRequest{ID: "e1", Tag: []string{tag}}); err != nil {
			t.Error(err)
		}
	}
	// What each event finds in the history.
	states, done := make(chan string, 1000), make(chan error, 1)
	go func() {
		done <- s.Watch(t.Context(), func(e Event) error {
			state := e.Project + ":"
			if found, err := s.Search(t.Context(), Owner, SearchRequest{}); err != nil {
				state += err.Error()
			} else if len(found.Exchanges) > 0 {
				state += strings.Join(found.Exchanges[0].Tags, " ")
			}
			states <- state
			if state == "test:one" {
				note("two") // while the event is read
			}
			return nil
		})
	}()
	until := func(want string) (events int) {
		t.Helper()
		for last := ""; ; {
			select {
			case last = <-states:
				if events++; last == want {
					return events
				}
			case <-time.After(20 * time.Second):
				t.Fatalf("the last event found %q, not %q", last, want)
			}
		}
	}
	until("test:")
	mustSend(t, s, rawRequest(lab.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	note("one")
	until("test:one two")

	start, all := time.Now(), "test:one two"
	for i := range 40 {
		note(fmt.Sprintf("z%02d", i))
		all += fmt.Sprintf(" z%02d", i)
	}
	events := until(all)
	if most := int(time.Since(start)/watchPace) + 2; events > most {
		t.Errorf("%d events for 40 changes, not %d at most", events, most)
	}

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
