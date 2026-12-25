package engine_test

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// kept returns how much more memory is in use after f, while its result lives.
func kept[T any](f func() T) (result T, used int64) {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	result = f()
	runtime.GC()
	runtime.ReadMemStats(&after)
	return result, int64(after.HeapAlloc) - int64(before.HeapAlloc)
}

func notice(m *engine.Message, kind engine.NoticeKind) engine.Notice {
	for _, n := range m.Notices {
		if n.Kind == kind {
			return n
		}
	}
	return engine.Notice{}
}

// soon fails when f takes far longer than work proportional to its input. What it
// catches takes minutes.
func soon(t *testing.T, what string, f func()) {
	t.Helper()
	start := time.Now()
	f()
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("%s took %v", what, took)
	}
}

// A peer that sends heads made of tiny lines fills the bytes kept, and not a
// hundred times more.
func TestHeaderFlood(t *testing.T) {
	const total = 16 << 20
	one := "HTTP/1.1 103 E\r\n" + strings.Repeat("a\n", 127<<10) + "\r\n"
	flood := strings.Repeat(one, total/len(one))
	p := newPeer(t, func(c *peerConn) {
		c.expect(len(get))
		c.say(flood)
	})
	result, used := kept(func() *engine.Result {
		return run(t, engine.Sequence{Target: p.target, MaxReceived: total, Connections: []engine.Connection{{Steps: []engine.Step{
			send(get), read(1), // until the peer closes
		}}}})
	})
	if used > 8*total {
		t.Errorf("%d MB kept for %d MB received", used>>20, total>>20)
	}
	interim := result.Connections[0].Exchanges[0].Interim
	if len(interim) < 10 {
		t.Fatalf("got %d interim responses", len(interim))
	}
	listed := 0
	for i, resp := range interim {
		sameBytes(t, resp.Raw, []byte(one))
		listed += len(resp.Headers)
		if len(resp.Headers) > engine.MaxHeaders || notice(&resp.Message, engine.NoticeUnlisted).Count != 127<<10-len(resp.Headers) {
			t.Fatalf("response %d: %d headers, notices %v", i, len(resp.Headers), resp.Notices)
		}
	}
	if listed < engine.MaxHeaders || listed > 200_000 {
		t.Errorf("%d headers listed", listed)
	}
}

// The limit of a connection holds whatever the number of messages, on both sides.
func TestHeadersOfAConnection(t *testing.T) {
	head := " / HTTP/1.1\r\nHost: a\r\n" + strings.Repeat("a:\n", 1500) + "\r\n"
	sent := strings.Repeat("GET"+head, 400)
	received := strings.Repeat("HTTP/1.1 204 N\r\n"+strings.Repeat("a:\n", 1500)+"\r\n", 400)
	reading := (&engine.Transcript{Sent: []byte(sent), Received: []byte(received), Expected: -1}).Read()
	if len(reading.Exchanges) != 400 {
		t.Fatalf("got %d exchanges", len(reading.Exchanges))
	}
	requests, responses := 0, 0
	for _, e := range reading.Exchanges {
		requests += len(e.Request.Headers)
		responses += len(e.Response.Headers)
	}
	if requests > 200_000 || responses > 200_000 || requests < 100_000 || responses < 100_000 {
		t.Errorf("%d and %d headers listed", requests, responses)
	}
	last := reading.Exchanges[399]
	if notice(&last.Request.Message, engine.NoticeUnlisted).Count != 1501 || notice(&last.Response.Message, engine.NoticeUnlisted).Count != 1500 {
		t.Errorf("got notices %v and %v", last.Request.Notices, last.Response.Notices)
	}
	equal(t, "host found", len(last.Request.Lookup("host")), 1)
}

// Requests are bounded too, and what is not read is reported.
func TestRequestFlood(t *testing.T) {
	stream := []byte(strings.Repeat("a\n\n", 1<<20))
	type parsed struct {
		requests []*engine.Request
		rest     []byte
	}
	got, used := kept(func() parsed {
		requests, rest := engine.ParseRequests(stream)
		return parsed{requests, rest}
	})
	if used > 64<<20 {
		t.Errorf("%d MB kept", used>>20)
	}
	equal(t, "requests", len(got.requests), engine.MaxRequests)
	equal(t, "rest", len(got.rest), len(stream)-3*engine.MaxRequests)
	last := got.requests[engine.MaxRequests-1]
	if notice(&last.Message, engine.NoticeUnread).Count != 1 {
		t.Errorf("got notices %v", last.Notices)
	}
	reading := (&engine.Transcript{Sent: []byte(strings.Repeat(get, engine.MaxRequests+1)), Received: []byte(strings.Repeat(ok, engine.MaxResponses)), Expected: -1}).Read()
	equal(t, "unparsed", reading.Unparsed, get)
	equal(t, "assumed", reading.Exchanges[0].Assumed, true)
}

// The end of a message, and what edits it, do not depend on what is listed.
func TestHeadersPastTheList(t *testing.T) {
	many := strings.Repeat("X: 1\r\n", engine.MaxHeaders)
	raw := "POST / HTTP/1.1\r\n" + many + "Host: a\r\nContent-Length: 3\r\n\r\nabc"
	req, rest := engine.ParseRequest([]byte(raw + get))
	equal(t, "rest", rest, get)
	equal(t, "body", req.Body, "abc")
	equal(t, "listed", len(req.Headers), engine.MaxHeaders)
	if len(req.Notices) != 1 || req.Notices[0].Kind != engine.NoticeUnlisted || req.Notices[0].Count != 2 {
		t.Errorf("got notices %v", req.Notices)
	}
	patched, err := req.Patch().SetBody([]byte("abcd")).AddHeader("New", "1").Bytes()
	if err != nil {
		t.Fatal(err)
	}
	sameBytes(t, patched, []byte("POST / HTTP/1.1\r\n"+many+"Host: a\r\nContent-Length: 4\r\nNew: 1\r\n\r\nabcd"))
	patched, err = req.Patch().Replace(req.Lookup("content-length")[0].Value, []byte("9")).SetBody([]byte("x")).Bytes()
	if err != nil {
		t.Fatal(err)
	}
	sameBytes(t, patched, []byte("POST / HTTP/1.1\r\n"+many+"Host: a\r\nContent-Length: 9\r\n\r\nx"))
}

// Many messages, then a long run of line endings: each message is read once.
func TestBlankBytesAreReadOnce(t *testing.T) {
	const size = 16 << 20
	blank := strings.Repeat("\r\n", size/2)
	body := fmt.Sprintf("Content-Length: %d\r\n\r\n", size) + blank
	soon(t, "reading responses", func() {
		received := strings.Repeat("HTTP/1.1 100 C\r\n\r\n", 9990) + "HTTP/1.1 200 OK\r\n" + body
		reading := (&engine.Transcript{Sent: []byte(get), Received: []byte(received), Expected: 1}).Read()
		equal(t, "complete", reading.Exchanges[0].Response.Complete, true)
	})
	soon(t, "reading requests", func() {
		requests, _ := engine.ParseRequests([]byte(strings.Repeat(get, 9990) + "POST / HTTP/1.1\r\nHost: a\r\n" + body))
		equal(t, "requests", len(requests), 9991)
	})
}

// A peer that answers a request whose head is not over does not have it parsed
// each time.
func TestInterimsDuringAHead(t *testing.T) {
	conn := openScripted(t, []byte(strings.Repeat("HTTP/1.1 100 C\r\n\r\n", 9990)), 1<<15)
	conn.Write([]byte("HEAD / HTTP/1.1\r\n" + strings.Repeat("a\n", 120<<10)))
	soon(t, "reading interim responses", func() {
		for range 9990 {
			stream, err := conn.ReadResponse()
			if err != nil {
				t.Fatal(err)
			}
			equal(t, "method", stream.Method(), "HEAD")
		}
	})
}

func TestCheckNext(t *testing.T) {
	for next, want := range map[string]int{
		"": 0, get: 0, "\r\n" + get: 0, "abc": 1, "\r\n": 1, "GET /": 1, "\r\r\n" + get: 1, "0\r\n\r\n": 1,
	} {
		req, _ := engine.ParseRequest([]byte(get))
		req.CheckNext([]byte(next), int64(len(next)))
		equal(t, fmt.Sprintf("notices before %q", next), len(req.Notices), want)
		requests, _ := engine.ParseRequests([]byte(get + next))
		equal(t, fmt.Sprintf("notices of the stream before %q", next), len(requests[0].Notices), want)
	}
	// The start of a longer stream proves nothing before its first line ends.
	req, _ := engine.ParseRequest([]byte(get))
	req.CheckNext([]byte("GET /"), 100)
	req.CheckNext([]byte("\r\n"), 100)
	equal(t, "notices", len(req.Notices), 0)
	req.CheckNext([]byte("abc\r\n"), 100)
	if len(req.Notices) != 1 || !strings.HasPrefix(req.Notices[0].Detail, "100 bytes") {
		t.Errorf("got %v", req.Notices)
	}
}
