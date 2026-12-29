package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

const get = "GET /a?b=1 HTTP/1.1\r\nHost: lab.test\r\n\r\n"

const ok = "HTTP/1.1 200 OK\r\nContent-Type: Text/HTML; charset=utf-8\r\nContent-Length: 2\r\n\r\nok"

func openTest(t *testing.T) *Store {
	t.Helper()
	return reopen(t, filepath.Join(t.TempDir(), "a project?#%.db"))
}

func reopen(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func must[T any](t *testing.T) func(T, error) T {
	return func(value T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
}

// serve answers each request of a connection with the next response. It takes a
// read for a request.
func serve(t *testing.T, responses ...string) engine.Target {
	t.Helper()
	listener := must[net.Listener](t)(net.Listen("tcp", "127.0.0.1:0"))
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				buf := make([]byte, 1<<20)
				for _, r := range responses {
					if _, err := conn.Read(buf); err != nil {
						return
					}
					io.WriteString(conn, r)
				}
				io.Copy(io.Discard, conn)
			}()
		}
	}()
	return engine.Target{Scheme: "http", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port}
}

func plan(target engine.Target, steps ...engine.Step) Plan {
	return Plan{Actor: "owner", Scheme: target.Scheme, Host: target.Host, Port: target.Port, Connections: []engine.Connection{{ID: "main", Steps: steps}}}
}

func begin(t *testing.T, s *Store, p Plan) *Recording {
	t.Helper()
	return must[*Recording](t)(s.Begin(p, func(err error) { t.Errorf("recording failed: %v", err) }))
}

// play runs a plan and records it.
func play(t *testing.T, s *Store, target engine.Target, steps ...engine.Step) *Sequence {
	t.Helper()
	p := plan(target, steps...)
	r := begin(t, s, p)
	result, err := engine.Run(context.Background(), new(net.Dialer).DialContext, engine.Sequence{Target: target, Connections: p.Connections, Observer: r})
	if err := r.Finish(result, err); err != nil {
		t.Fatal(err)
	}
	return must[*Sequence](t)(s.Sequence(context.Background(), r.ID()))
}

func send(data string) engine.Send { return engine.Send{Data: []byte(data)} }

func TestRecord(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	target := serve(t, "HTTP/1.1 100 Continue\r\n\r\n"+ok, ok+"extra")
	q := play(t, s, target, engine.Send{Data: []byte(get), Split: []int{5, 9}}, engine.Read{Responses: 1}, send(get[:10]), engine.Sleep{Duration: 1}, send(get[10:]), engine.Read{Responses: 1})
	if q.Outcome != "complete" || q.Actor != "owner" || len(q.Exchanges) != 2 || len(q.Connections) != 1 {
		t.Fatalf("got %+v", q)
	}
	c := q.Connections[0]
	if c.Name != "main" || c.Outcome != "complete" || c.Remote == "" || c.Connected.IsZero() || len(c.Steps) != 6 {
		t.Errorf("got connection %+v", c)
	}
	if first := c.Steps[0]; first.Kind != "send" || first.Outcome != "complete" || first.Writes != 3 || first.Written != int64(len(get)) || len(first.Detail.Split) != 2 {
		t.Errorf("got step %+v", first)
	}
	if l := must[*Leftover](t)(s.Leftover(ctx, q.Exchanges[1].ID)); l == nil || string(l.Bytes) != "extra" || l.Size != 5 || l.At.IsZero() || c.Leftover != q.Exchanges[1].ID {
		t.Errorf("got leftover %+v of exchange %d", l, c.Leftover)
	}
	for i, e := range q.Exchanges {
		if e.Method != "GET" || e.Path != "/a?b=1" || e.Status != 200 || e.Type != "text/html" || e.Outcome != "complete" || e.Wait < 0 || e.ResponseSize != 2 {
			t.Errorf("got exchange %+v", e)
		}
		req := must[*Request](t)(s.Request(ctx, e.ID))
		if string(req.Bytes) != get || req.Size != int64(len(get)) || !req.Complete || req.Start.IsZero() {
			t.Errorf("got request %+v", req)
		}
		responses := must[[]Response](t)(s.Responses(ctx, e.ID))
		if len(responses) != 2-i || string(responses[len(responses)-1].Raw()) != ok {
			t.Errorf("exchange %d: got responses %+v", i, responses)
		}
	}
	// Bodies and sends are stored once, and nothing is left in the journal.
	if n := count(t, s, "SELECT count(*) FROM blob WHERE size = 2"); n != 1 {
		t.Errorf("the body is stored %d times", n)
	}
	if n := count(t, s, "SELECT count(*) FROM journal"); n != 0 {
		t.Errorf("%d events left in the journal", n)
	}
	if e := must[Exchange](t)(s.Exchange(ctx, q.Exchanges[1].ID)); e.Path != "/a?b=1" {
		t.Errorf("got %+v", e)
	}
	if _, err := s.Exchange(ctx, 99); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v", err)
	}
}

// A request whose response nobody waited for is not taken for answered, and what came
// before it is read with the last one that is.
func TestUnread(t *testing.T) {
	s := openTest(t)
	q := play(t, s, serve(t, ok+"extra"), send(get), engine.Read{Responses: 1}, send(get))
	if len(q.Exchanges) != 2 || q.Exchanges[0].Outcome != "complete" || q.Exchanges[1].Outcome != OutcomeUnread {
		t.Fatalf("got %+v", q.Exchanges)
	}
	if l := must[*Leftover](t)(s.Leftover(t.Context(), q.Exchanges[0].ID)); l == nil || string(l.Bytes) != "extra" {
		t.Errorf("got leftover %+v", l)
	}
}

func count(t *testing.T, s *Store, query string) (n int) {
	t.Helper()
	if err := s.reads.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A body larger than the limit is cut, and says so.
func TestLargeBodies(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	size := MaxBody + 1000
	body := strings.Repeat("r", size)
	target := serve(t, fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", size, body))
	upload := fmt.Sprintf("POST / HTTP/1.1\r\nHost: a\r\nContent-Length: %d\r\n\r\n", size) + strings.Repeat("q", size)
	q := play(t, s, target, send(upload), engine.Read{Responses: 1})
	response := must[[]Response](t)(s.Responses(ctx, q.Exchanges[0].ID))[0]
	if len(response.Body) != MaxBody || response.BodySize != int64(size) || !response.Complete {
		t.Errorf("kept %d of %d bytes", len(response.Body), response.BodySize)
	}
	req := must[*Request](t)(s.Request(ctx, q.Exchanges[0].ID))
	if len(req.Bytes) != MaxBody || req.Size != int64(len(upload)) {
		t.Errorf("kept %d of %d bytes", len(req.Bytes), req.Size)
	}
	// Two bodies that differ after the cut are not taken for one.
	target = serve(t, fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%sx", size, body[1:]))
	other := play(t, s, target, send(get), engine.Read{Responses: 1})
	if r := must[[]Response](t)(s.Responses(ctx, other.Exchanges[0].ID))[0]; r.Blob == response.Blob {
		t.Error("two different bodies share a record")
	}
}

func TestUnsent(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	target := engine.Target{Scheme: "http", Host: "cdn.test", Port: 80}
	id := must[int64](t)(s.Refuse(plan(target, send(get+get[:20]), send(get[20:])), "out of scope"))
	q := must[*Sequence](t)(s.Sequence(ctx, id))
	if q.Outcome != OutcomeRefused || q.Error != "out of scope" || q.End.IsZero() || len(q.Exchanges) != 2 || len(q.Connections) != 0 {
		t.Fatalf("got %+v", q)
	}
	e := q.Exchanges[1]
	if e.Unsent != "out of scope" || e.Path != "/a?b=1" || e.Connection != 0 {
		t.Errorf("got %+v", e)
	}
	if req := must[*Request](t)(s.Request(ctx, e.ID)); string(req.Bytes) != get {
		t.Errorf("got request %q", req.Bytes)
	}

	// A target that cannot be reached: only one connection says why.
	p := plan(target, send(get), engine.Read{Responses: 1})
	p.Connections = append(p.Connections, engine.Connection{ID: "other", Steps: []engine.Step{engine.Sleep{Duration: 1}}})
	r := begin(t, s, p)
	if err := r.Finish(nil, &engine.DialError{Connection: "main", Address: "cdn.test:80", Err: errors.New("no route")}); err != nil {
		t.Fatal(err)
	}
	q = must[*Sequence](t)(s.Sequence(ctx, r.ID()))
	c := q.Connections[0]
	if q.Outcome != OutcomeUnopened || c.Outcome != "failed" || c.Steps[0].Outcome != "skipped" || c.Steps[0].Written != 0 || !strings.Contains(q.Exchanges[0].Unsent, "no route") {
		t.Errorf("got %+v", q)
	}
	if other := q.Connections[1]; other.Outcome != "skipped" || other.Error != "" {
		t.Errorf("got %+v", other)
	}
	if got := left(t, s, 1); got != "2 false|3 false" {
		t.Errorf("got %s", got)
	}
}

// left says which exchanges after one left, for the sitemap, and checks their requests.
func left(t *testing.T, s *Store, after int64) string {
	t.Helper()
	var all []string
	_, err := s.EachAsked(context.Background(), after, 100, nil, func(a *Asked) error {
		if all = append(all, fmt.Sprint(a.ID, a.Left)); string(a.Request) != get || a.Open {
			t.Errorf("got %+v", a)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(all, "|")
}

// What was observed before a crash is all there after it.
func TestRecover(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	now := time.Now()
	p := plan(engine.Target{Scheme: "http", Host: "lab.test", Port: 80},
		send(get), engine.Read{Responses: 1}, engine.Send{Data: []byte(get), Split: []int{3}}, engine.Read{Responses: 1}, send(get))
	p.Connections = append(p.Connections, engine.Connection{ID: "idle", Steps: []engine.Step{engine.Sleep{Duration: time.Hour}, send(get)}})
	r := begin(t, s, p)
	r.Opened(0, engine.ConnInfo{RemoteAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 80}, Connected: now})
	r.Wrote(0, 0, engine.Write{Len: len(get), Start: now, End: now})
	r.Received(0, []byte(ok[:30]), now.Add(time.Millisecond))
	r.Received(0, []byte(ok[30:]+"HTTP/1.1 500 Oops\r\nContent-Length: 9\r\n\r\nhalf"), now.Add(2*time.Millisecond))
	r.Wrote(0, 2, engine.Write{Offset: len(get), Len: 3, Start: now, End: now})
	for deadline := time.Now().Add(10 * time.Second); count(t, s, "SELECT count(*) FROM journal") < 4; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the events are not written")
		}
	}
	// The death of the process: nothing finishes the recording.
	s.Close()

	s = reopen(t, s.Path())
	if s.Recovered() != (Recovered{Sequences: 1}) {
		t.Fatalf("recovered %+v", s.Recovered())
	}
	q := must[*Sequence](t)(s.Sequence(ctx, r.ID()))
	if q.Outcome != OutcomeInterrupted || q.End.IsZero() || len(q.Exchanges) != 4 {
		t.Fatalf("got %+v", q)
	}
	steps := q.Connections[0].Steps
	if steps[0].Written != int64(len(get)) || steps[0].Outcome != "complete" {
		t.Errorf("the send recorded is not certain: %+v", steps[0])
	}
	if steps[2].Written != -1 || steps[2].Writes != 1 || steps[4].Written != -1 || steps[4].Outcome != OutcomeInterrupted {
		t.Errorf("the other sends are taken for certain: %+v", steps)
	}
	if q.Connections[0].Remote != "127.0.0.1:80" {
		t.Errorf("got address %q", q.Connections[0].Remote)
	}
	for i, want := range []string{ok, "HTTP/1.1 500 Oops\r\nContent-Length: 9\r\n\r\nhalf", "", ""} {
		e := q.Exchanges[i]
		if req := must[*Request](t)(s.Request(ctx, e.ID)); string(req.Bytes) != get {
			t.Errorf("exchange %d: got request %q", i, req.Bytes)
		}
		var got string
		for _, p := range must[[]Response](t)(s.Responses(ctx, e.ID)) {
			got += string(p.Raw())
		}
		if got != want || (e.Outcome == "complete") != (i == 0) {
			t.Errorf("exchange %d ended with %q and %q", i, e.Outcome, got)
		}
	}
	// One that may not have left is not known to have.
	if got := left(t, s, 0); got != "1 true|2 true|3 false|4 false" {
		t.Errorf("got %s", got)
	}
	if q.Exchanges[0].Wait != time.Millisecond {
		t.Errorf("got a wait of %v", q.Exchanges[0].Wait)
	}
	s.Close()
	if s = reopen(t, s.Path()); s.Recovered() != (Recovered{}) {
		t.Error("the sequence is recovered twice")
	}
}

func TestClosedStoreRecordsNothing(t *testing.T) {
	s := openTest(t)
	s.Close()
	if _, err := s.Begin(plan(engine.Target{}, send(get)), nil); err == nil {
		t.Error("a sequence may start without a record")
	}
	if err := s.Close(); err != nil {
		t.Error(err)
	}
}

// The changes made together are independent.
func TestGroupedChanges(t *testing.T) {
	s := openTest(t)
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			err := s.update(func(tx *sql.Tx) error {
				if _, err := tx.Exec("INSERT INTO setting (name, value, actor, at) VALUES ('x', '1', 'owner', 0)"); err != nil {
					return err
				}
				if i%2 == 0 {
					return errors.New("no")
				}
				return nil
			})
			if (err != nil) != (i%2 == 0) {
				t.Errorf("change %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	if n := count(t, s, "SELECT count(*) FROM setting"); n != 50 {
		t.Errorf("%d changes kept, want 50", n)
	}
}

func TestFormats(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "p.db")
	if _, err := Open(path, false); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file: got %v", err)
	}

	// An older file runs what it lacks, and keeps its content.
	first := []string{"CREATE TABLE sequence (id INTEGER PRIMARY KEY, actor TEXT, at INT, scheme TEXT, host TEXT, port INT, ended_at INT, base_id INT); INSERT INTO sequence (id, ended_at) VALUES (7, 1)" +
		"; CREATE TABLE connection (id INT, sequence_id INT, actor TEXT, dialed_at INT, connected_at INT, ready_at INT, ended_at INT, scheme TEXT, host TEXT, port INT)" +
		"; CREATE TABLE call (at INT, ended_at INT, error TEXT)"}
	s := must[*Store](t)(open(path, true, first))
	s.Close()
	if _, err := open(path, false, append(first, "ALTER TABLE sequence ADD COLUMN x INT", "broken")); err == nil {
		t.Fatal("a migration that fails is accepted")
	}
	s = must[*Store](t)(open(path, false, append(first, "ALTER TABLE sequence ADD COLUMN x INT DEFAULT 3")))
	if n := count(t, s, "SELECT x FROM sequence WHERE id = 7"); n != 3 {
		t.Errorf("got %d", n)
	}
	s.Close()

	// A newer one is refused and left alone.
	before, _ := os.ReadFile(path)
	if _, err := open(path, false, first); err == nil || !strings.Contains(err.Error(), "newer version") {
		t.Errorf("a newer file: got %v", err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Error("a newer file was changed")
	}

	text := filepath.Join(dir, "text")
	os.WriteFile(text, []byte(strings.Repeat("hello ", 100)), 0o600)
	if _, err := Open(text, false); err == nil {
		t.Error("a text file is accepted")
	}
	if _, err := Open(dir, false); err == nil {
		t.Error("a directory is accepted")
	}
}

// A project of any earlier version opens with its history, one that died included.
func TestEachFormatOpens(t *testing.T) {
	const answer = "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\n\r\n"
	want := ""
	for version := 1; version <= len(migrations); version++ {
		path := filepath.Join(t.TempDir(), "p.db")
		db := must[*sql.DB](t)(connect(path))
		db.SetMaxOpenConns(1)
		if err := migrate(db, migrations[:version]); err != nil {
			t.Fatal(err)
		}
		for _, statement := range [][]any{
			{openConnection, 1}, {openConnection, 2}, {"UPDATE connection SET ended_at = 2000, outcome = 'closed' WHERE id = 1"},
			{"INSERT INTO blob (id, hash, size, data) VALUES (1, x'01', ?, ?), (2, x'02', 2, x'6f6b')", len(get), []byte(get)},
			{"INSERT INTO send (connection_id, at, start, blob_id, written) VALUES (1, 1000, 0, 1, ?), (2, 1000, 0, 1, ?)", len(get), len(get)},
			{openedExchange, 1, 1}, {openedRequest, 1, 1, 0, len(get), 1000, 1000, 1},
			{"UPDATE exchange SET outcome = 'complete', status = 200, type = 'text/html', response_size = 2"},
			{"INSERT INTO response (exchange_id, connection_id, interim, start, head, blob_id, method, complete) VALUES (1, 1, 0, 0, ?, 2, 'GET', 1)", []byte(answer)},
			{openedExchange, 2, 2}, {openedRequest, 2, 2, 0, len(get), 1000, 1000, 1},
			{journaled, 2, 0, 0, len(answer) + 4, []byte(answer + "half"), 1500, 1500},
			{"INSERT INTO note (exchange_id, actor, at, text) VALUES (1, 'owner', 1, 'mine')"},
		} {
			if _, err := db.Exec(statement[0].(string), statement[1:]...); err != nil {
				t.Fatalf("format %d: %s: %v", version, statement[0], err)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		s := reopen(t, path)
		if s.Recovered() != (Recovered{Browser: 1}) {
			t.Errorf("format %d: recovered %+v", version, s.Recovered())
		}
		got := history(t, s)
		if want == "" {
			want = got
			for _, part := range []string{"e1 GET / 200 text/html", `"ok" of 2`, "outcome complete", "e2 GET /a?b=1 200 text/html", `"half" of 4`, "outcome interrupted"} {
				if !strings.Contains(got, part) {
					t.Errorf("%q is not in\n%s", part, got)
				}
			}
		}
		if got != want {
			t.Errorf("format %d reads as\n%s\nwant\n%s", version, got, want)
		}
		whole := Exchange{ID: 1, Connection: 1, Actor: "proxy", At: time.Unix(0, 1000), Scheme: "https", Host: "lab.test", Port: 443, Method: "GET", Path: "/",
			Status: 200, Type: "text/html", Outcome: "complete", Protocol: engine.ProtocolHTTP1, ResponseSize: 2, Wait: -1, Whole: -1, Gave: -1, Opened: -1, Tags: []string{}}
		if e := must[Exchange](t)(s.Exchange(t.Context(), 1)); !reflect.DeepEqual(e, whole) {
			t.Errorf("format %d: got %+v", version, e)
		}
		if notes := must[[]Note](t)(s.Notes(t.Context(), 1)); len(notes) != 1 || notes[0].Text != "mine" {
			t.Errorf("format %d: got notes %+v", version, notes)
		}
	}
}

func TestFileModes(t *testing.T) {
	s := openTest(t)
	play(t, s, serve(t, ok), send(get), engine.Read{Responses: 1})
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(s.Path()), "*"))
	if len(files) < 2 {
		t.Errorf("got files %v", files)
	}
	for _, name := range files {
		if info, err := os.Stat(name); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v", name, info.Mode(), err)
		}
	}
	s.Close()
	if files, _ = filepath.Glob(filepath.Join(filepath.Dir(s.Path()), "*")); len(files) != 1 {
		t.Errorf("a closed project is made of %v", files)
	}
}

func TestSearch(t *testing.T) {
	s := openTest(t)
	target := func(host string) engine.Target { return engine.Target{Scheme: "https", Host: host, Port: 443} }
	requests := []struct{ host, request, response string }{
		{"lab.test", "GET /Users/1 HTTP/1.1\r\n\r\n", ok},
		{"a.lab.test", "POST /login HTTP/1.1\r\n\r\n", "HTTP/1.1 403 No\r\nContent-Type: application/json\r\nContent-Length: 0\r\n\r\n"},
		{"xlab.test", "GET /caf\xe9\x00 HTTP/1.1\r\n\r\n", "HTTP/1.1 500 No\r\nContent-Length: 0\r\n\r\n"},
	}
	for _, q := range requests {
		r := begin(t, s, plan(target(q.host), send(q.request), engine.Read{Responses: 1}))
		transcript := engine.Transcript{Sent: []byte(q.request), Received: []byte(q.response), Expected: 1}
		if err := r.Finish(&engine.Result{Connections: []engine.ConnectionResult{{Reading: transcript.Read(), Outcome: "complete", Steps: make([]engine.StepResult, 2)}}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	must[int64](t)(s.Refuse(plan(target("lab.test"), send(requests[0].request)), "no"))
	if err := s.Annotate(2, "owner", Annotation{Tag: []string{"idor", "todo"}, Text: "look"}); err != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	for _, test := range []struct {
		filter Filter
		want   string
	}{
		{Filter{}, "4 3 2 1"},
		{Filter{Host: "lab.test"}, "4 1"},
		{Filter{Host: "*.lab.test"}, "2"},
		{Filter{Path: "users"}, "4 1"},
		{Filter{Path: "/caf\xe9"}, "3"},
		{Filter{Method: "post"}, "2"},
		{Filter{Status: []Range{{400, 499}, {200, 200}}}, "2 1"},
		{Filter{Type: "JSON"}, "2"},
		{Filter{Size: &Range{1, 10}}, "1"},
		{Filter{Actor: "proxy"}, ""},
		{Filter{Tag: "idor"}, "2"},
		{Filter{Unsent: &yes}, "4"},
		{Filter{Unsent: &no, Before: 3}, "2 1"},
		{Filter{Sequence: 3}, "3"},
		{Filter{Protocol: "h2"}, ""},
		{Filter{Only: []int64{4, 2, 9}}, "4 2"},
		{Filter{Only: []int64{}}, ""},
	} {
		var got []string
		for _, e := range must[[]Exchange](t)(s.Search(context.Background(), test.filter, 10)) {
			got = append(got, fmt.Sprint(e.ID))
		}
		if strings.Join(got, " ") != test.want {
			t.Errorf("%+v: got %v, want %s", test.filter, got, test.want)
		}
	}
	if e := must[Exchange](t)(s.Exchange(context.Background(), 3)); e.Path != "/caf\xe9\x00" {
		t.Errorf("the path was changed: %q", e.Path)
	}
}

func TestNotesAndSettings(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	if err := s.Annotate(1, "owner", Annotation{Text: "a"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v", err)
	}
	must[int64](t)(s.Refuse(plan(engine.Target{Host: "a"}, send(get)), "no"))
	for _, a := range []Annotation{{Text: "first", Tag: []string{"b", "a"}}, {Text: "second", Tag: []string{"a"}, Untag: []string{"b", "c"}}} {
		if err := s.Annotate(1, "agent:x", a); err != nil {
			t.Fatal(err)
		}
	}
	notes := must[[]Note](t)(s.Notes(ctx, 1))
	if len(notes) != 2 || notes[1].Text != "second" || notes[0].Actor != "agent:x" {
		t.Errorf("got %+v", notes)
	}
	if e := must[Exchange](t)(s.Exchange(ctx, 1)); strings.Join(e.Tags, " ") != "a" {
		t.Errorf("got tags %v", e.Tags)
	}

	rate := 1.5
	if err := s.Setting(ctx, "rate", &rate); err != nil || rate != 1.5 {
		t.Errorf("a setting never given: %v, %v", rate, err)
	}
	for _, v := range []float64{2, 3} {
		if err := s.Set("owner", map[string]any{"rate": v}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Setting(ctx, "rate", &rate); err != nil || rate != 3 {
		t.Errorf("got %v, %v", rate, err)
	}
	changes, left, err := s.Changes(ctx, 0, 10)
	if err != nil || left != 0 || len(changes) != 2 || string(changes[1].Value) != "2" || changes[0].Actor != "owner" {
		t.Errorf("got %+v, %d left, %v", changes, left, err)
	}
	last, left, err := s.Changes(ctx, 0, 1)
	if err != nil || left != 1 || len(last) != 1 || last[0].ID != changes[0].ID {
		t.Errorf("got %+v, %d left, %v", last, left, err)
	}
	if last, left, err = s.Changes(ctx, last[0].ID, 1); err != nil || left != 0 || len(last) != 1 || last[0].ID != changes[1].ID {
		t.Errorf("got %+v, %d left, %v", last, left, err)
	}
}

func TestRebuildAndExport(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	play(t, s, serve(t, ok), send(get), engine.Read{Responses: 1})
	must[int64](t)(s.Refuse(plan(engine.Target{Host: "a"}, send(get)), "no"))
	want := must[[]Exchange](t)(s.Search(ctx, Filter{}, 10))
	if n := must[int](t)(s.Rebuild(ctx)); n != 0 {
		t.Errorf("%d exchanges changed for nothing", n)
	}
	if err := s.update(func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE exchange SET method = 'X', path = '', status = 1, type = 'y'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := must[int](t)(s.Rebuild(ctx)); n != 2 {
		t.Errorf("%d exchanges changed", n)
	}

	path := filepath.Join(t.TempDir(), "copy.db")
	if err := s.Export(ctx, path); err != nil {
		t.Fatal(err)
	}
	if err := s.Export(ctx, path); !errors.Is(err, fs.ErrExist) {
		t.Errorf("an export overwrites a file: %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("got mode %v, %v", info.Mode(), err)
	}
	copied := reopen(t, path)
	got := must[[]Exchange](t)(copied.Search(ctx, Filter{}, 10))
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

// Those past the first group are rebuilt too, each once.
func TestRebuildALongHistory(t *testing.T) {
	const exchanges = 2*rebuildGroup + 1
	s := openTest(t)
	must[int64](t)(s.Refuse(plan(target, send(strings.Repeat(get, exchanges))), "no"))
	change(t, s, []any{"UPDATE exchange SET method = 'X'"})
	if n := must[int](t)(s.Rebuild(t.Context())); n != exchanges {
		t.Errorf("%d exchanges changed", n)
	}
	if n := count(t, s, "SELECT count(*) FROM exchange WHERE method = 'GET'"); n != exchanges {
		t.Errorf("%d exchanges are right", n)
	}
}

// An export that fails leaves no file: neither one that looks whole and prevents the next
// try, nor the complete copy that a blank one starts from.
func TestExportFails(t *testing.T) {
	s := openTest(t)
	must[int64](t)(s.Refuse(plan(target, send(get)), "no"))
	dir := t.TempDir()
	path, work := filepath.Join(dir, "copy.db"), filepath.Join(dir, "work.db")
	left := func(want string) {
		t.Helper()
		var names []string
		for _, entry := range must[[]os.DirEntry](t)(os.ReadDir(dir)) {
			names = append(names, entry.Name())
		}
		if got := strings.Join(names, " "); got != want {
			t.Errorf("the files are %q, want %q", got, want)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Export(ctx, path); err == nil {
		t.Error("a cancelled export succeeds")
	}
	left("")
	impossible := errors.New("impossible")
	if err := s.ExportBlank(t.Context(), path, work, func(*Store) error { return impossible }); !errors.Is(err, impossible) {
		t.Errorf("got %v", err)
	}
	left("")
	if err := s.ExportBlank(t.Context(), path, work, func(*Store) error { return nil }); err != nil {
		t.Error(err)
	}
	left("copy.db")
}

// What Voight sends waits for the disk, which a power cut does not take back. The traffic
// of the browser does not, whichever came before.
func TestSynchronous(t *testing.T) {
	s := openTest(t)
	const normal, full = 1, 2
	for _, test := range []struct {
		jobs chan job
		want int
	}{{s.jobs, full}, {s.browserJobs, normal}, {s.browserJobs, normal}, {s.jobs, full}} {
		var mode int
		if err := s.change(test.jobs, func(tx *sql.Tx) error { return tx.QueryRow("PRAGMA synchronous").Scan(&mode) }); err != nil || mode != test.want {
			t.Errorf("got mode %d, %v, want %d", mode, err, test.want)
		}
	}
}

// The secrets of a request are learned from what leaves: a request in several sends is read
// as one, and the end of a connection is never glued to the start of the next.
func TestSent(t *testing.T) {
	s := openTest(t)
	p := plan(target, send(get[:10]), engine.Sleep{Duration: 1}, send(get[10:]))
	p.Connections = append(p.Connections, engine.Connection{ID: "other", Steps: []engine.Step{send(page)}})
	begin(t, s, p)
	var all []string
	yield := func(data []byte, listing bool) { all = append(all, fmt.Sprint(string(data), listing)) }
	last := must[int64](t)(s.Sent(t.Context(), 0, yield))
	if want := []string{get + "false", page + "false"}; !slices.Equal(all, want) {
		t.Errorf("got %q", all)
	}
	all = nil
	if again := must[int64](t)(s.Sent(t.Context(), last, yield)); again != last || len(all) != 0 {
		t.Errorf("got %d after %d, with %q", again, last, all)
	}
}
