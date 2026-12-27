package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// fill leaves room for a number of pages of 4 KB, which SQLite treats like the end
// of the disk. A negative number removes the limit.
func fill(t *testing.T, s *Store, room int) {
	t.Helper()
	limit := 1 << 30
	if room >= 0 {
		var pages int
		if err := s.write.QueryRow("PRAGMA page_count").Scan(&pages); err != nil {
			t.Fatal(err)
		}
		limit = pages + room
	}
	if _, err := s.write.Exec(fmt.Sprintf("PRAGMA max_page_count = %d", limit)); err != nil {
		t.Fatal(err)
	}
}

func random(size int) []byte {
	data := make([]byte, size)
	rand.Read(data)
	return data
}

var target = engine.Target{Scheme: "http", Host: "lab.test", Port: 80}

// When a change of a group meets a full disk, the others succeed if they have
// room, and each gets the answer that is true for it.
func TestFullDiskInAGroup(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	fill(t, s, 100)
	hold := make(chan struct{})
	held := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		once := sync.OnceFunc(func() { close(held); <-hold })
		if err := s.update(func(*sql.Tx) error { once(); return nil }); err != nil {
			t.Errorf("a change without effect: %v", err)
		}
	})
	<-held
	large := random(5 << 20)
	errs := make([]error, 4)
	changes := []func() error{
		func() error { return s.Set("owner", map[string]any{"before": 1}) },
		func() error { return s.update(func(tx *sql.Tx) error { _, err := putBlob(tx, large); return err }) },
		func() error { return s.Set("owner", map[string]any{"after": 1}) },
		func() error { _, err := s.Begin(plan(target, send(get)), func(error) {}); return err },
	}
	for i, change := range changes {
		wg.Go(func() { errs[i] = change() })
	}
	time.Sleep(50 * time.Millisecond) // most wait for the writer: the result is the same otherwise
	close(hold)
	wg.Wait()
	for i, err := range errs {
		if (err != nil) != (i == 1) {
			t.Errorf("change %d: got %v", i, err)
		}
	}
	if n := count(t, s, "SELECT count(*) FROM setting"); n != 2 {
		t.Errorf("%d settings on the disk", n)
	}
	if n := count(t, s, "SELECT count(*) FROM blob"); n != 1 {
		t.Errorf("%d blobs on the disk", n)
	}
	if _, err := s.Sequence(ctx, 1); err != nil {
		t.Errorf("the sequence said to be recorded: %v", err)
	}

	// What is refused leaves nothing, and does not prevent the next change.
	if _, err := s.Begin(plan(target, engine.Send{Data: large}), func(error) {}); err == nil {
		t.Fatal("a sequence larger than the disk is recorded")
	}
	if n := count(t, s, "SELECT count(*) FROM sequence"); n != 1 {
		t.Errorf("%d sequences on the disk", n)
	}
	if err := s.Set("owner", map[string]any{"last": 1}); err != nil {
		t.Error(err)
	}
}

// ran is what a sequence with one large answer did.
func ran(body []byte) *engine.Result {
	now := time.Now()
	received := fmt.Appendf(nil, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	w := engine.Write{Len: len(get), Start: now, End: now}
	transcript := engine.Transcript{Sent: []byte(get), Received: received, Expected: 1, Writes: []engine.Write{w}}
	return &engine.Result{Connections: []engine.ConnectionResult{{
		Reading: transcript.Read(), Outcome: engine.OutcomeComplete, EndedAt: now,
		Steps: []engine.StepResult{{Outcome: engine.OutcomeComplete, Start: now, End: now, Writes: []engine.Write{w}}, {Outcome: engine.OutcomeComplete, Start: now, End: now, Responses: 1}},
	}}}
}

// Results that have no room are kept, said to be so, and written later.
func TestResultsWaitForRoom(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	r := must[*Recording](t)(s.Begin(plan(target, send(get), engine.Read{Responses: 1}), func(error) {}))
	fill(t, s, 20)
	if err := r.Finish(ran(random(1<<20)), nil); err == nil {
		t.Fatal("the results had room")
	}
	q := must[*Sequence](t)(s.Sequence(ctx, r.ID()))
	if q.Outcome != OutcomeUnwritten || !strings.Contains(q.Error, "full") || len(q.Exchanges) != 0 {
		t.Errorf("got %q, %q", q.Outcome, q.Error)
	}
	if got := s.Unwritten(); len(got) != 1 || got[0] != r.ID() {
		t.Errorf("got %v", got)
	}
	// Nothing else is sent meanwhile, or the memory would be the next to fill.
	if _, err := s.Begin(plan(target, send(get)), func(error) {}); err == nil || !strings.Contains(err.Error(), "s1") {
		t.Errorf("got %v", err)
	}
	// The project still works for the rest.
	if err := s.Set("owner", map[string]any{"rate": 1}); err != nil {
		t.Error(err)
	}
	fill(t, s, -1)
	for deadline := time.Now().Add(20 * time.Second); len(s.Unwritten()) > 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the results are not written although there is room")
		}
	}
	q = must[*Sequence](t)(s.Sequence(ctx, r.ID()))
	if q.Outcome != "complete" || len(q.Exchanges) != 1 || q.Exchanges[0].ResponseSize != 1<<20 {
		t.Errorf("got %+v", q)
	}
	if n := count(t, s, "SELECT count(*) FROM journal"); n != 0 {
		t.Errorf("%d events left in the journal", n)
	}
}

// While results wait, the journal has what it had no room for before: a crash would lose
// them otherwise.
func TestJournalOfResultsThatWait(t *testing.T) {
	s := openTest(t)
	full := make(chan error, 1)
	r := must[*Recording](t)(s.Begin(plan(target, send(get), engine.Read{Responses: 1}), func(err error) { full <- err }))
	fill(t, s, 0)
	now := time.Now()
	r.Wrote(0, 0, engine.Write{Len: len(get), Start: now, End: now})
	r.Received(0, fmt.Appendf(nil, "HTTP/1.1 200 OK\r\nContent-Length: 1048576\r\n\r\n%x", random(10_000)), now)
	select {
	case <-full:
	case <-time.After(20 * time.Second):
		t.Fatal("nothing says that the journal has no room")
	}
	fill(t, s, 40)
	if err := r.Finish(ran(random(1<<20)), nil); err == nil {
		t.Fatal("the results had room")
	}
	if n := count(t, s, "SELECT count(*) FROM journal"); n != 2 {
		t.Errorf("%d events in the journal, want 2", n)
	}
}

// Closed with a disk still full, a project names each sequence that loses its results, and
// keeps what its journal has.
func TestCloseWithoutRoom(t *testing.T) {
	s := openTest(t)
	var all []*Recording
	for range 2 {
		all = append(all, must[*Recording](t)(s.Begin(plan(target, send(get), engine.Read{Responses: 1}), func(error) {})))
	}
	fill(t, s, 40)
	now := time.Now()
	for _, r := range all {
		r.Wrote(0, 0, engine.Write{Len: len(get), Start: now, End: now})
		r.Received(0, []byte("HTTP/1.1 200 OK\r\nContent-Length: 1048576\r\n\r\nstart"), now)
		if err := r.Finish(ran(random(1<<20)), nil); err == nil {
			t.Fatal("the results had room")
		}
	}
	if err := s.Close(); err == nil || !strings.Contains(err.Error(), "s1 cannot be written") || !strings.Contains(err.Error(), "s2 cannot be written") {
		t.Errorf("got %v", err)
	}
	s = reopen(t, s.Path())
	for _, r := range all {
		q := must[*Sequence](t)(s.Sequence(context.Background(), r.ID()))
		if q.Outcome != OutcomeInterrupted || len(q.Exchanges) != 1 || q.Exchanges[0].Status != 200 || q.Connections[0].Steps[0].Written != int64(len(get)) {
			t.Errorf("got %+v", q)
		}
	}
}

// Results that waited are written by the closing when there is room again.
func TestCloseWritesWhatWaits(t *testing.T) {
	s := openTest(t)
	r := must[*Recording](t)(s.Begin(plan(target, send(get), engine.Read{Responses: 1}), func(error) {}))
	fill(t, s, 0)
	if err := r.Finish(ran(random(1<<20)), nil); err == nil {
		t.Fatal("the results had room")
	}
	fill(t, s, -1)
	if err := s.Close(); err != nil {
		t.Error(err)
	}
	s = reopen(t, s.Path())
	if q := must[*Sequence](t)(s.Sequence(context.Background(), 1)); q.Outcome != "complete" || s.Recovered() != (Recovered{}) {
		t.Errorf("got %+v", q)
	}
}

// A disk that is slow and not full holds the browser for a moment only, and has all in
// the end.
func TestSlowDisk(t *testing.T) {
	t.Parallel() // it waits for maxHold
	s := openTest(t)
	hold, held := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := s.update(func(*sql.Tx) error { close(held); <-hold; return nil }); err != nil {
			t.Error(err)
		}
	})
	<-held
	l, passed := s.Live(opened), make(chan struct{})
	go func() {
		asks(l, page, 100)
		close(passed)
	}()
	select {
	case <-passed:
	case <-time.After(20 * time.Second):
		t.Error("the browser waits for the disk")
	}
	close(hold)
	wg.Wait()
	<-passed
	answers(l, html, "GET", 100, true)
	l.Close("closed", "")
	written(t, s)
	if got := history(t, s); !strings.Contains(got, "e1 GET / 200 text/html request 27 response 12 assumed false outcome complete") {
		t.Errorf("got\n%s", got)
	}
}

// An exchange that finds no room is counted, whether it is the first one or not.
func TestMissedExchangesAreCounted(t *testing.T) {
	for name, ask := range map[string]func(*Store) func(){
		"HTTP/1.1": func(s *Store) func() { l := s.Live(opened); return func() { asks(l, page, 100) } },
		"HTTP/2":   func(s *Store) func() { l := s.Live(openedStreams); return func() { l.Stream(1, asked, nil, nil) } },
		"unsent":   func(s *Store) func() { return func() { s.Unsent(opened, []byte(page), "refused") } },
	} {
		s := openTest(t)
		s.browser.mu.Lock()
		s.browser.limit = 0
		s.browser.mu.Unlock()
		one := ask(s)
		if err := s.LimitSize(4096); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			one()
		}
		if err := s.LimitSize(0); err != nil {
			t.Fatal(err)
		}
		written(t, s)
		missed := 0
		for _, gap := range must[[]Gap](t)(s.Gaps(t.Context(), time.Time{}, time.Now(), 10)) {
			missed += gap.Exchanges
		}
		if n := count(t, s, "SELECT count(*) FROM exchange"); missed != 3 || n != 0 {
			t.Errorf("%s: %d exchanges are counted and %d recorded, of 3", name, missed, n)
		}
	}
}
