package store

import (
	"context"
	"database/sql"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// change runs statements, each a query and its arguments, as the live proxy will.
func change(t *testing.T, s *Store, statements ...[]any) {
	t.Helper()
	if err := s.update(func(tx *sql.Tx) error {
		for _, statement := range statements {
			if _, err := tx.Exec(statement[0].(string), statement[1:]...); err != nil {
				return fmt.Errorf("%s: %w", statement[0], err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

const (
	openConnection = "INSERT INTO connection (id, actor, scheme, host, port, connected_at) VALUES (?, 'proxy', 'https', 'lab.test', 443, 1000)"
	openedExchange = "INSERT INTO exchange (id, connection_id, actor, at, scheme, host, port, method, path) VALUES (?, ?, 'proxy', 1000, 'https', 'lab.test', 443, 'GET', '/')"
	openedRequest  = "INSERT INTO request (exchange_id, connection_id, start, size, started_at, ended_at, complete) VALUES (?, ?, ?, ?, ?, ?, ?)"
	journaled      = "INSERT INTO journal (connection_id, outgoing, start, size, data, started_at, ended_at) VALUES (?, ?, ?, ?, ?, ?, ?)"
)

func sentWhole(t *testing.T, s *Store, connection int, start int, data string) {
	t.Helper()
	if err := s.update(func(tx *sql.Tx) error {
		blob, err := putBlob(tx, []byte(data))
		if err == nil {
			_, err = insert(tx, "INSERT INTO send (connection_id, at, start, blob_id, written) VALUES (?, 1000, ?, ?, ?)", connection, start, blob, len(data))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// A crash cuts the connections of a browser: each exchange in progress keeps its
// identifier, and what was seen of it.
func TestRecoverBrowser(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	const partial = "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\ndata: 1\n\n"
	upload := fmt.Sprintf("POST /up HTTP/1.1\r\nHost: a\r\nContent-Length: %d\r\n\r\n", 20<<20)
	const switched = "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\n\r\n"

	// 1: an exchange that ended, then a stream still open.
	change(t, s, []any{openConnection, 1})
	sentWhole(t, s, 1, 0, get)
	sentWhole(t, s, 1, len(get), get)
	change(t, s,
		[]any{openedExchange, 1, 1}, []any{"UPDATE exchange SET outcome = 'complete' WHERE id = 1"},
		[]any{openedRequest, 1, 1, 0, len(get), 1000, 1000, 1},
		[]any{openedExchange, 2, 1}, []any{openedRequest, 2, 1, len(get), len(get), 2000, 3000, 1},
		[]any{"INSERT INTO response (exchange_id, connection_id, interim, start, head, method, complete) VALUES (2, 1, 0, 40, x'48', 'GET', 0)"},
		[]any{journaled, 1, 0, 40, 20, []byte(partial[:20]), 5000, 5000},
		[]any{journaled, 1, 0, 60, len(partial) - 20, []byte(partial[20:]), 6000, 6000},
	)
	// 2: a large upload on its way, of which the journal stopped keeping the bytes.
	change(t, s, []any{openConnection, 2}, []any{openedExchange, 3, 2}, []any{openedRequest, 3, 2, 0, len(upload), 1000, nil, 0},
		[]any{journaled, 2, 1, 0, len(upload), []byte(upload), 1000, 1100},
		[]any{journaled, 2, 1, len(upload), 1 << 20, []byte(strings.Repeat("u", 1<<20)), 1100, 1200},
		[]any{journaled, 2, 1, len(upload) + 1<<20, 12 << 20, []byte{}, 1200, 1300},
		[]any{journaled, 2, 0, 0, 25, []byte("HTTP/1.1 100 Continue\r\n\r\n"), 1150, 1150},
	)
	// 3: a WebSocket. 4: nothing yet. 5: a request whose exchange is not there.
	change(t, s, []any{openConnection, 3})
	sentWhole(t, s, 3, 0, get)
	change(t, s, []any{openedExchange, 4, 3}, []any{openedRequest, 4, 3, 0, len(get), 1000, 1000, 1},
		[]any{journaled, 3, 0, 0, len(switched), []byte(switched), 1500, 1500},
		[]any{openConnection, 4},
		[]any{openConnection, 5}, []any{journaled, 5, 1, 0, 10, []byte(get[:10]), 1000, 1000},
	)
	s.Close()

	s = reopen(t, s.Path())
	if s.Recovered() != (Recovered{Browser: 5}) {
		t.Fatalf("recovered %+v", s.Recovered())
	}
	if n := count(t, s, "SELECT count(*) FROM journal") + count(t, s, "SELECT count(*) FROM connection WHERE ended_at IS NULL OR outcome <> 'interrupted'"); n != 0 {
		t.Errorf("%d events or connections are left", n)
	}
	for id, want := range map[int64]struct {
		outcome, response string
		size              int64
		wait              time.Duration
	}{
		2: {OutcomeInterrupted, partial, int64(len(get)), 2000},
		3: {OutcomeInterrupted, "HTTP/1.1 100 Continue\r\n\r\n", int64(len(upload)) + 13<<20, -1},
		4: {"complete", switched, int64(len(get)), 500},
		5: {OutcomeInterrupted, "", 10, -1},
	} {
		e := must[Exchange](t)(s.Exchange(ctx, id))
		if e.Outcome != want.outcome || e.Wait != want.wait || e.RequestSize != want.size || e.Sequence != 0 || e.Actor != "proxy" {
			t.Errorf("got %+v, want %+v", e, want)
		}
		var got string
		for _, r := range must[[]Response](t)(s.Responses(ctx, id)) {
			got += string(r.Raw())
		}
		if got != want.response {
			t.Errorf("e%d: got response %q", id, got)
		}
		if req := must[*Request](t)(s.Request(ctx, id)); req.Size != want.size {
			t.Errorf("e%d: got a request of %d bytes", id, req.Size)
		}
	}
	if req := must[*Request](t)(s.Request(ctx, 3)); len(req.Bytes) != len(upload)+1<<20 || req.Complete || !strings.HasPrefix(string(req.Bytes), upload) {
		t.Errorf("%d bytes of the upload are kept", len(req.Bytes))
	}
	if n := count(t, s, "SELECT count(*) FROM blob WHERE hash IS NULL"); n != 1 {
		t.Errorf("%d bodies without a hash", n)
	}
	if n := count(t, s, "SELECT start FROM response WHERE exchange_id = 2"); n != 40 {
		t.Errorf("the response starts at %d", n)
	}
	s.Close()
	if s = reopen(t, s.Path()); s.Recovered() != (Recovered{}) {
		t.Error("the connections are recovered twice")
	}
}

// Reading a request costs the same whatever its connection carried.
func TestLongConnection(t *testing.T) {
	const exchanges = 8000
	ctx := context.Background()
	s := openTest(t)
	change(t, s, []any{openConnection, 1})
	at := 0
	path := func(i int) string { return fmt.Sprintf("GET /%d HTTP/1.1\r\nHost: a\r\n\r\n", i) }
	if err := s.update(func(tx *sql.Tx) error {
		for i := 1; i <= exchanges; i++ {
			blob, err := putBlob(tx, []byte(path(i)))
			if err != nil {
				return err
			}
			if _, err := insert(tx, "INSERT INTO send (connection_id, at, start, blob_id, written) VALUES (1, 0, ?, ?, ?)", at, blob, len(path(i))); err != nil {
				return err
			}
			if _, err := tx.Exec(openedExchange, i, 1); err != nil {
				return err
			}
			if _, err := tx.Exec(openedRequest, i, 1, at, len(path(i)), 1, 1, 1); err != nil {
				return err
			}
			at += len(path(i))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{1, exchanges / 2, exchanges} {
		if req := must[*Request](t)(s.Request(ctx, int64(i))); string(req.Bytes) != path(i) {
			t.Errorf("got %q", req.Bytes)
		}
		next, size, err := s.Next(ctx, int64(i))
		if err != nil || (i < exchanges) != (size > 0) || i < exchanges && !strings.HasPrefix(string(next), "GET /") || len(next) > 100 {
			t.Errorf("after request %d: %q, %d, %v", i, next, size, err)
		}
	}
	// A count is asserted, and not a duration: a read that went through every send
	// of the connection would allocate for each.
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := range 200 {
		must[*Request](t)(s.Request(ctx, int64(1+i*exchanges/200)))
	}
	runtime.ReadMemStats(&after)
	if each := (after.Mallocs - before.Mallocs) / 200; each > 1000 {
		t.Errorf("%d allocations to read a request", each)
	}
}

// A crash in the middle of an answer made to fill the memory does not prevent the
// project from opening, nor from being rebuilt.
func TestRecoverFlood(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	r := begin(t, s, plan(target, send(get), engine.Read{Responses: 1}))
	one := "HTTP/1.1 103 E\r\n" + strings.Repeat("a\n", 127<<10) + "\r\n"
	now := time.Now()
	r.Wrote(0, 0, engine.Write{Len: len(get), Start: now, End: now})
	for range 40 {
		r.Received(0, []byte(one), now)
	}
	for deadline := time.Now().Add(20 * time.Second); count(t, s, "SELECT count(*) FROM journal") < 41; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the events are not written")
		}
	}
	s.Close()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	s = reopen(t, s.Path())
	must[int](t)(s.Rebuild(ctx))
	runtime.ReadMemStats(&after)
	// All the headers would take 830 MB on their own, twice that while they grow.
	if used := (after.TotalAlloc - before.TotalAlloc) >> 20; used > 500 {
		t.Errorf("%d MB allocated for 10 MB received", used)
	}
	if all := must[[]Response](t)(s.Responses(ctx, 1)); len(all) != 40 || string(all[39].Head) != one {
		t.Errorf("got %d responses", len(all))
	}
}
