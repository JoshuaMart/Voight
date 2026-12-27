package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

var opened = Opened{Actor: "proxy", Scheme: "http", Host: "lab.test", Port: 80}

// asks reports a request that leaves in pieces of some size.
func asks(l *Live, raw string, piece int) {
	req, _ := engine.ParseRequest([]byte(raw))
	head := len(raw) - len(req.Body.Bytes)
	first := max(head, min(piece, len(raw)))
	l.Request(req, []byte(raw[:first]), nil, nil)
	for at := first; at < len(raw); at += piece {
		l.Sending([]byte(raw[at:min(at+piece, len(raw))]))
	}
	l.Sent(true)
}

// answers reports a response that comes in pieces, whole or not.
func answers(l *Live, raw, method string, piece int, whole bool) {
	full, _ := engine.ParseResponse([]byte(raw), method)
	resp, _ := engine.ParseResponse(full.Raw[:full.Body.Offset], method)
	resp.Start, resp.Framing = time.Now(), full.Framing
	first := max(len(resp.Raw), min(piece, len(raw)))
	l.Response(resp, []byte(raw[:first]), whole && first == len(raw), nil, nil)
	for at := first; at < len(raw); at += piece {
		end := min(at+piece, len(raw))
		l.Receiving([]byte(raw[at:end]), whole && end == len(raw))
	}
}

func written(t *testing.T, s *Store) {
	t.Helper()
	if err := s.browser.flush(); err != nil {
		t.Fatal(err)
	}
}

// history describes all that is recorded of the browser.
func history(t *testing.T, s *Store) string {
	t.Helper()
	ctx := context.Background()
	var b strings.Builder
	all := must[[]Exchange](t)(s.Search(ctx, Filter{}, 1000))
	slices.Reverse(all)
	for _, e := range all {
		fmt.Fprintf(&b, "e%d %s %s %d %s request %d response %d assumed %v outcome %s\n", e.ID, e.Method, e.Path, e.Status, e.Type, e.RequestSize, e.ResponseSize, e.Assumed, e.Outcome)
		if req, err := s.Request(ctx, e.ID); err == nil {
			fmt.Fprintf(&b, "  sent %q of %d, complete %v\n", req.Bytes, req.Size, req.Complete)
		}
		for _, r := range must[[]Response](t)(s.Responses(ctx, e.ID)) {
			fmt.Fprintf(&b, "  received %q %q of %d, interim %v complete %v method %s\n", r.Head, r.Body, r.BodySize, r.Interim, r.Complete, r.Method)
		}
		if l := must[*Leftover](t)(s.Leftover(ctx, e.ID)); l != nil {
			fmt.Fprintf(&b, "  leftover %q of %d\n", l.Bytes, l.Size)
		}
	}
	return b.String()
}

const (
	page    = "GET / HTTP/1.1\r\nHost: a\r\n\r\n"
	post    = "POST /form HTTP/1.1\r\nHost: a\r\nContent-Length: 10\r\n\r\n0123456789"
	head    = "HEAD /h HTTP/1.1\r\nHost: a\r\n\r\n"
	html    = "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nContent-Length: 12\r\n\r\nhello, world"
	chunked = "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nhello\r\n0\r\n\r\n"
	early   = "HTTP/1.1 103 Early Hints\r\nLink: </a>\r\n\r\n"
)

// What is recorded does not depend on the pieces, and is what the transcript of
// the connection says.
func TestLive(t *testing.T) {
	want := ""
	for _, piece := range []int{1 << 20, 7, 1} {
		s := openTest(t)
		l := s.Live(opened)
		asks(l, page, piece)
		answers(l, html, "GET", piece, true)
		asks(l, post, piece)
		asks(l, head, piece) // before the answer to the one above
		answers(l, early, "POST", piece, true)
		answers(l, chunked, "POST", piece, true)
		answers(l, "HTTP/1.1 200 OK\r\nContent-Length: 500\r\n\r\n", "HEAD", piece, true)
		asks(l, page, piece)
		l.Close(string(engine.OutcomeClosed), "")
		written(t, s)
		got := history(t, s)
		if want == "" {
			want = got
			for _, part := range []string{
				"e1 GET / 200 text/html request 27 response 12 assumed false outcome complete",
				"e2 POST /form 200  request 62 response 15 assumed false outcome complete", "103 Early Hints", "interim true",
				`"5\r\nhello\r\n0\r\n\r\n"`, "e3 HEAD /h 200  request 29 response 0 assumed false outcome complete", "e4 GET / 0  request 27 response 0 assumed false outcome closed",
			} {
				if !strings.Contains(got, part) {
					t.Errorf("%q is not in\n%s", part, got)
				}
			}
		}
		if got != want {
			t.Errorf("in pieces of %d:\n%s\nwant\n%s", piece, got, want)
		}
		if n := count(t, s, "SELECT count(*) FROM journal") + count(t, s, "SELECT count(*) FROM connection WHERE ended_at IS NULL"); n != 0 {
			t.Errorf("%d rows are left", n)
		}
		if s.Close(); s.Recovered() != (Recovered{}) {
			t.Error("nothing was to recover")
		}
		if s = reopen(t, s.Path()); s.Recovered() != (Recovered{}) || history(t, s) != want {
			t.Error("the history changed")
		}
	}
}

// Whatever was reported is in the file at once: Voight may die after any call,
// and what it had passed on is found. An exchange in progress reads as it is.
func TestLiveSurvives(t *testing.T) {
	const stream = "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\ndata: 1\n\ndata: 2\n\n"
	for name, test := range map[string]struct {
		play       func(*Live)
		open, dead []string
	}{
		"a request on its way": {
			func(l *Live) {
				req, _ := engine.ParseRequest([]byte(post))
				l.Request(req, []byte(post[:60]), nil, nil)
			},
			[]string{"outcome \n", `01234567" of 60, complete false`},
			[]string{"e1 POST /form 0  request 60", `01234567" of 60, complete false`, "outcome interrupted"},
		},
		"a request without its answer": {
			func(l *Live) { asks(l, post, 5); answers(l, early, "POST", 100, true) },
			[]string{"789\" of 62, complete true", "103 Early Hints", "outcome \n"},
			[]string{"789\" of 62, complete true", "103 Early Hints", "outcome interrupted"},
		},
		"half a head, after an answer": {
			func(l *Live) {
				asks(l, page, 100)
				answers(l, html, "GET", 100, true)
				asks(l, post, 100)
				l.Receiving([]byte("HTTP/1.1 500 Oops\r\nX-Error: SQL"), false)
			},
			[]string{"e1 GET / 200", "e2 POST /form 0", "outcome \n"},
			[]string{"e1 GET / 200", "e2 POST /form 500", `received "HTTP/1.1 500 Oops\r\nX-Error: SQL" ""`, "outcome interrupted"},
		},
		"a stream": {
			func(l *Live) { asks(l, page, 100); answers(l, stream, "GET", 9, false) },
			[]string{"e1 GET / 200 text/event-stream", `data: 2\n\n" of 18`, "outcome \n"},
			[]string{"e1 GET / 200 text/event-stream", "response 18", `data: 2\n\n" of 18`, "complete false", "outcome interrupted"},
		},
		"a tunnel": {
			func(l *Live) {
				asks(l, page, 100)
				answers(l, "HTTP/1.1 101 Switching\r\nUpgrade: other\r\n\r\n", "GET", 100, true)
				l.Receiving([]byte("banner"), false)
				l.Sending([]byte("hello"))
			},
			[]string{"e1 GET / 101", "outcome \n"},
			[]string{"e1 GET / 101", "outcome complete", `leftover "banner" of 6`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := openTest(t)
			l := s.Live(opened)
			test.play(l)
			got := history(t, s)
			for _, part := range test.open {
				if !strings.Contains(got, part) {
					t.Errorf("%q is not in\n%s", part, got)
				}
			}
			s.Close() // the connection is still open
			s = reopen(t, s.Path())
			if s.Recovered() != (Recovered{Browser: 1}) {
				t.Errorf("recovered %+v", s.Recovered())
			}
			got = history(t, s)
			for _, part := range test.dead {
				if !strings.Contains(got, part) {
					t.Errorf("%q is not in\n%s", part, got)
				}
			}
			if n := count(t, s, "SELECT count(*) FROM journal"); n != 0 {
				t.Errorf("%d events are left", n)
			}
		})
	}
}

// Each report of bytes returns once they are in the file, and not only the last one: they go
// to the target or to the browser right after.
func TestLiveWaitsForTheFile(t *testing.T) {
	req, _ := engine.ParseRequest([]byte(post))
	at := len(post) - len(req.Body.Bytes)
	resp, _ := engine.ParseResponse([]byte(html), "POST")
	resp.Raw = resp.Raw[:resp.Body.Offset]
	head := engine.StreamHead{Fields: received}
	s := openTest(t)
	l := s.Live(opened)
	var st *LiveStream
	for _, call := range []struct {
		name string
		make func()
	}{
		{"Request", func() { l.Request(req, []byte(post[:at]), nil, nil) }},
		{"Sending", func() { l.Sending([]byte(post[at:])) }},
		{"Response", func() { l.Sent(true); l.Response(resp, resp.Raw, false, nil, nil) }},
		{"Receiving", func() { l.Receiving([]byte(html[len(resp.Raw):]), false) }},
		{"Message", func() { l.Message(true, 1, []byte("hello"), 5, "") }},
		{"Unsent", func() { s.Unsent(opened, []byte(page), "refused") }},
		{"Stream", func() { st = s.Live(openedStreams).Stream(1, asked, nil, nil) }},
		{"Sending on a stream", func() { st.Sending([]byte("a"), nil) }},
		{"trailers on a stream", func() { st.Sending(nil, fields("sum", "1")) }},
		{"Response on a stream", func() { st.Sent(true); st.Response(head, nil, nil) }},
		{"Receiving on a stream", func() { st.Receiving([]byte("a"), nil, false) }},
	} {
		began := time.Now()
		call.make()
		slow := time.Since(began) >= maxHold // it may then go on: see TestSlowDisk
		s.browser.mu.Lock()
		left := s.browser.added - s.browser.written
		s.browser.mu.Unlock()
		if left != 0 && !slow {
			t.Errorf("%s returns before %d changes are in the file", call.name, left)
		}
	}
}

func TestLiveTunnel(t *testing.T) {
	s := openTest(t)
	l := s.Live(opened)
	asks(l, page, 100)
	answers(l, "HTTP/1.1 101 Switching\r\nUpgrade: websocket\r\n\r\n", "GET", 100, true)
	l.Message(true, 1, []byte("hello"), 5, "")
	l.Message(false, 2, []byte("abc"), 20<<20, "why")
	ctx := context.Background()
	if e := must[Exchange](t)(s.Exchange(ctx, 1)); e.Outcome != "" || e.Status != 101 {
		t.Errorf("got %+v", e)
	}
	var all []Message
	if err := s.Messages(ctx, 1, 2, func(m Message) bool { all = append(all, m); return true }); err != nil || len(all) != 1 {
		t.Fatalf("got %+v, %v", all, err)
	}
	if m := all[0]; m.Number != 2 || m.Outgoing || m.Opcode != 2 || string(m.Data) != "abc" || m.Size != 20<<20 || m.Problem != "why" || m.At.IsZero() {
		t.Errorf("got %+v", m)
	}
	if n := must[int](t)(s.CountMessages(ctx, 1)); n != 2 {
		t.Errorf("%d messages", n)
	}
	l.Close(string(engine.OutcomeClosed), "")
	written(t, s)
	if e := must[Exchange](t)(s.Exchange(ctx, 1)); e.Outcome != "complete" {
		t.Errorf("got %+v", e)
	}
}

// Bytes that nobody asked for, first or after an answer, whatever the pieces.
func TestLiveUnasked(t *testing.T) {
	for _, piece := range []int{100, 7} {
		s := openTest(t)
		l := s.Live(opened)
		answers(l, html, "", piece, true)
		asks(l, page, piece)
		answers(l, html, "GET", piece, true)
		l.Receiving([]byte("more"), false)
		l.Close(string(engine.OutcomeClosed), "")
		l = s.Live(opened)
		l.Receiving([]byte("220 hello"), false)
		l.Close(string(engine.OutcomeReset), "why")
		written(t, s)
		got := history(t, s)
		for _, part := range []string{"e1   200 text/html request 0", "e2 GET / 200 text/html request 27 response 12 assumed true", `leftover "more" of 4`, "e3   0  request 0", `leftover "220 hello" of 9`} {
			if !strings.Contains(got, part) {
				t.Errorf("in pieces of %d, %q is not in\n%s", piece, part, got)
			}
		}
	}
}

// The wait is from the end of the request to the start of the answer. One that starts
// before its request answers something else.
func TestLiveWait(t *testing.T) {
	s := openTest(t)
	for i, test := range []struct {
		asked, sent bool
		after       time.Duration
		low, high   time.Duration
		assumed     bool
	}{
		{true, true, time.Hour, 59 * time.Minute, time.Hour, false},
		{true, false, time.Hour, 0, 0, false}, // before the end of the request
		{true, true, -time.Hour, 0, 0, true},
		{false, false, 0, -1, -1, true},
	} {
		l := s.Live(opened)
		start := time.Now().Add(test.after)
		if test.asked {
			req, _ := engine.ParseRequest([]byte(page))
			l.Request(req, []byte(page), nil, nil)
		}
		if test.sent {
			l.Sent(true)
		}
		resp, _ := engine.ParseResponse([]byte(html), "GET")
		resp.Raw, resp.Start = resp.Raw[:resp.Body.Offset], start
		l.Response(resp, []byte(html), true, nil, nil)
		if e := must[Exchange](t)(s.Exchange(t.Context(), int64(i+1))); e.Wait < test.low || e.Wait > test.high || e.Assumed != test.assumed {
			t.Errorf("e%d: got a wait of %v, assumed %v", i+1, e.Wait, e.Assumed)
		}
		l.Close("closed", "")
	}
}

// A message past what is kept has its size and the hash of all its bytes, so that
// two of them can be told apart.
func TestLiveLargeMessages(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	const size = 25 << 20
	body := bytes.Repeat([]byte("0123456789abcdef"), size/16)
	raw := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n", size)
	upload := fmt.Sprintf("POST /up HTTP/1.1\r\nHost: a\r\nContent-Length: %d\r\n\r\n", size)
	for range 2 {
		l := s.Live(opened)
		asks(l, upload+string(body), 1<<20)
		answers(l, raw+string(body), "POST", 300_000, true)
		l.Close(string(engine.OutcomeClosed), "")
	}
	body[size-1] = 'X'
	l := s.Live(opened)
	asks(l, page, 100)
	answers(l, raw+string(body), "GET", 1<<20, true)
	asks(l, upload+string(body), 1<<20)
	written(t, s)
	req := must[*Request](t)(s.Request(ctx, 4))
	if req.Size != int64(len(upload)+size) || len(req.Bytes) != MaxBody {
		t.Errorf("got %d of %d bytes", len(req.Bytes), req.Size)
	}
	var blobs []int64
	for id := int64(1); id <= 3; id++ {
		r := must[[]Response](t)(s.Responses(ctx, id))[0]
		if r.BodySize != size || len(r.Body) != MaxBody || !r.Complete {
			t.Errorf("e%d: got %d of %d bytes", id, len(r.Body), r.BodySize)
		}
		blobs = append(blobs, r.Blob)
	}
	if blobs[0] != blobs[1] || blobs[0] == blobs[2] {
		t.Errorf("got bodies %v", blobs)
	}
	if n := count(t, s, "SELECT count(*) FROM blob WHERE hash IS NULL"); n != 0 {
		t.Errorf("%d bodies without a hash", n)
	}
}

// What a rule changed is kept in both forms, a crash included.
func TestLiveRules(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	l := s.Live(opened)
	req, _ := engine.ParseRequest([]byte(page))
	l.Request(req, []byte(page), []byte("GET /before HTTP/1.1\r\n\r\n"), []string{"r1 changed the request"})
	l.Sent(true)
	resp, _ := engine.ParseResponse([]byte(html), "GET")
	at := resp.Body.Offset
	resp.Raw = resp.Raw[:at]
	l.Response(resp, []byte(html[:at]), false, []byte("HTTP/1.1 201 Changed\r\n\r\n"), []string{"r2 changed the response"})
	for range 2 {
		sent, received, err := s.BrowserSide(ctx, 1)
		if err != nil || sent == nil || received == nil || string(sent.Bytes) != "GET /before HTTP/1.1\r\n\r\n" || string(received.Bytes) != "HTTP/1.1 201 Changed\r\n\r\n" {
			t.Fatalf("got %v, %v, %v", sent, received, err)
		}
		if e := must[Exchange](t)(s.Exchange(ctx, 1)); strings.Join(e.Rules, "|") != "r1 changed the request|r2 changed the response" || e.Path != "/" || e.Status != 200 {
			t.Errorf("got %+v", e)
		}
		s.Close()
		s = reopen(t, s.Path())
	}
}

// With a full disk, the browser goes on without waiting. What fits in memory is
// written later; the rest is counted.
func TestLiveFullDisk(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	l := s.Live(opened)
	asks(l, page, 100)
	answers(l, html, "GET", 100, true)
	written(t, s)
	size := count(t, s, "SELECT page_count FROM pragma_page_count") * 4096
	if err := s.LimitSize(int64(size)); err != nil {
		t.Fatal(err)
	}
	s.browser.mu.Lock()
	s.browser.limit = 1 << 20
	s.browser.mu.Unlock()
	noise := func(i int) string {
		return fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: 100000\r\n\r\n%s", strings.Repeat(fmt.Sprint(i%10), 100_000))
	}
	const exchanges = 30
	open := s.Live(opened)
	asks(open, page, 100)
	for i := range exchanges {
		asks(l, page, 100)
		answers(l, noise(i), "GET", 1<<20, true)
	}
	answers(open, noise(0), "GET", 60_000, false)
	state := s.Browser()
	if state.Failing == nil || state.Since.IsZero() || state.Waiting > 2<<20 || state.Missed.Exchanges == 0 || state.Missed.Exchanges >= exchanges || !strings.Contains(state.Missed.Reason, "full") {
		t.Fatalf("got %+v", state)
	}
	if err := s.WritePending(); err == nil {
		t.Error("nothing is said to wait")
	}
	if again := s.Browser(); !again.Since.Equal(state.Since) {
		t.Errorf("failing since %v, then since %v", state.Since, again.Since)
	}
	missed := state.Missed.Exchanges

	if err := s.LimitSize(0); err != nil {
		t.Fatal(err)
	}
	written(t, s)
	if state := s.Browser(); state != (BrowserState{}) {
		t.Errorf("got %+v", state)
	}
	gaps := must[[]Gap](t)(s.Gaps(ctx, time.Time{}, time.Now(), 10))
	if len(gaps) != 1 || gaps[0].Exchanges != missed || !gaps[0].To.After(gaps[0].From) || gaps[0].Reason == "" {
		t.Errorf("got %+v", gaps)
	}
	if later := must[[]Gap](t)(s.Gaps(ctx, time.Now(), time.Now(), 10)); len(later) != 0 {
		t.Errorf("got %+v", later)
	}
	// Those that came after what is read take no place from it.
	for i := range 3 {
		at := time.Now().Add(time.Duration(i+1) * time.Hour).UnixNano()
		if _, err := s.write.Exec("INSERT INTO gap (started_at, ended_at, exchanges, reason) VALUES (?, ?, 1, 'later')", at, at); err != nil {
			t.Fatal(err)
		}
	}
	if old := must[[]Gap](t)(s.Gaps(ctx, time.Time{}, time.Now(), 2)); len(old) != 1 || old[0].Reason == "later" {
		t.Errorf("got %+v", old)
	}
	if n := count(t, s, "SELECT count(*) FROM exchange"); n != 2+exchanges-missed {
		t.Errorf("%d exchanges, %d missed", n, missed)
	}
	// The same connection is recorded again, under another one in the file.
	asks(l, "GET /again HTTP/1.1\r\n\r\n", 100)
	answers(l, html, "GET", 100, true)
	l.Close("closed", "")
	open.Close("closed", "")
	written(t, s)
	got := history(t, s)
	if !strings.Contains(got, "GET /again 200 text/html") || !strings.Contains(got, "outcome unrecorded") {
		t.Errorf("got\n%.3000s", got)
	}
	if n := count(t, s, "SELECT count(*) FROM connection WHERE ended_at IS NULL") + count(t, s, "SELECT count(*) FROM journal") + count(t, s, "SELECT count(*) FROM exchange WHERE outcome IS NULL"); n != 0 {
		t.Errorf("%d things are still open\n%.3000s", n, got)
	}
}

// A change that is impossible costs its connection, and nothing else.
func TestLiveImpossibleChange(t *testing.T) {
	s := openTest(t)
	bad, good := s.Live(opened), s.Live(opened)
	asks(bad, page, 100)
	bad.mu.Lock()
	bad.add(bad.conn, 0, func(*sql.Tx) error { return errors.New("impossible") })
	bad.mu.Unlock()
	asks(good, post, 100)
	answers(good, html, "POST", 100, true)
	written(t, s)
	asks(bad, page, 100) // it waits for the first answer to start a new record
	answers(bad, html, "GET", 100, true)
	answers(bad, html, "GET", 100, true)
	asks(bad, head, 100)
	bad.Close("closed", "")
	good.Close("closed", "")
	written(t, s)
	got := history(t, s)
	for _, part := range []string{"outcome unrecorded", "POST /form 200", "HEAD /h 0"} {
		if !strings.Contains(got, part) {
			t.Errorf("%q is not in\n%s", part, got)
		}
	}
	if gaps := must[[]Gap](t)(s.Gaps(context.Background(), time.Time{}, time.Now(), 10)); len(gaps) != 1 || gaps[0].Exchanges != 1 || gaps[0].Reason != "impossible" {
		t.Errorf("got %+v", gaps)
	}
}

func TestCloseLosesTheBrowser(t *testing.T) {
	s := openTest(t)
	l := s.Live(opened)
	asks(l, page, 100)
	written(t, s) // the end of the request too, which nothing waits for
	if err := s.LimitSize(4096); err != nil {
		t.Fatal(err)
	}
	answers(l, "HTTP/1.1 200 OK\r\nContent-Length: 300000\r\n\r\n"+strings.Repeat("x", 300_000), "GET", 1<<20, true)
	l.Close("closed", "")
	if err := s.Close(); err == nil || !strings.Contains(err.Error(), "2 changes") {
		t.Errorf("got %v", err)
	}
	s = reopen(t, s.Path())
	if got := history(t, s); !strings.Contains(got, "e1 GET / 0") || !strings.Contains(got, "outcome interrupted") {
		t.Errorf("got\n%s", got)
	}
}

// An answer that comes once the browser has left is whole, and was not used.
func TestLiveLeft(t *testing.T) {
	for _, piece := range []int{1 << 20, 7} {
		s := openTest(t)
		l := s.Live(opened)
		asks(l, page, piece)
		answers(l, html, "GET", piece, true)
		asks(l, post, piece)
		l.Left()
		answers(l, html, "POST", piece, true)
		l.Close("closed", "")
		written(t, s)
		got := history(t, s)
		for _, part := range []string{"e1 GET / 200 text/html request 27 response 12 assumed false outcome complete", "e2 POST /form 200 text/html request 62 response 12 assumed false outcome client-closed"} {
			if !strings.Contains(got, part) {
				t.Errorf("%q is not in\n%s", part, got)
			}
		}
		if strings.Contains(got, "complete false") {
			t.Errorf("a message is not whole in\n%s", got)
		}
	}
}

func TestLiveUnsent(t *testing.T) {
	s := openTest(t)
	s.Unsent(opened, []byte("CONNECT lab.test:443 HTTP/1.1\r\n\r\n"), "refused")
	written(t, s)
	if e := must[Exchange](t)(s.Exchange(context.Background(), 1)); e.Unsent != "refused" || e.Method != "CONNECT" || e.Actor != "proxy" || e.Outcome != "" {
		t.Errorf("got %+v", e)
	}
}
