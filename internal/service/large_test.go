package service

import (
	"database/sql"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestLargeHistory measures what the masking costs on a history of the size given
// by VOIGHT_TEST_EXCHANGES.
func TestLargeHistory(t *testing.T) {
	size, _ := strconv.Atoi(os.Getenv("VOIGHT_TEST_EXCHANGES"))
	if size == 0 {
		t.Skip("VOIGHT_TEST_EXCHANGES is not set")
	}
	s := newTest(t)
	page := strings.Repeat("<li>an item of the page, with some text</li>\n", 100)
	l := newLab(t, response("Content-Type: text/html\r\nSet-Cookie: csrf=0123456789abcdef; Path=/\r\n", page))
	const each = 500
	var group sync.WaitGroup
	slots := make(chan bool, 16)
	for from := 0; from < size; from += each {
		slots <- true
		group.Go(func() {
			defer func() { <-slots }()
			var steps []StepRequest
			for i := range each {
				text := fmt.Sprintf("GET /item/%d HTTP/1.1\r\nHost: a\r\nCookie: session=session-value-%06d; lang=fr\r\n\r\n", from+i, (from+i)/50)
				steps = append(steps, StepRequest{Send: &SendStep{Text: &text}}, StepRequest{Read: &ReadStep{Responses: 1, TimeoutMS: 60_000}})
			}
			if _, err := s.Sequence(t.Context(), Owner, SequenceRequest{Target: l.Target, TimeoutMS: 600_000, Connections: []ConnectionRequest{{ID: "a", Steps: steps}}}); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	measure := func(what string, do func(actor string) error) {
		for _, actor := range []string{Owner, agent, agent} {
			start := time.Now()
			if err := do(actor); err != nil {
				t.Error(err)
			}
			t.Logf("%-28s %-11s %v", what, actor, time.Since(start).Round(10*time.Microsecond))
		}
	}
	measure("the last exchanges", func(actor string) error { _, err := s.Search(t.Context(), actor, SearchRequest{}); return err })
	measure("a read", func(actor string) error { _, err := s.Read(t.Context(), actor, ReadRequest{ID: "e10"}); return err })
	for _, text := range []string{"nowhere", "an item", "session-value-000001", "session-value", "session"} {
		measure("a search of "+text, func(actor string) error {
			_, err := s.Search(t.Context(), actor, SearchRequest{Text: text})
			return err
		})
	}
}

// TestLargeSitemap measures the routes on a history of the size given by
// VOIGHT_TEST_EXCHANGES, a fifth of it replays, and what they cost to the traffic.
func TestLargeSitemap(t *testing.T) {
	size, _ := strconv.Atoi(os.Getenv("VOIGHT_TEST_EXCHANGES"))
	if size == 0 {
		t.Skip("VOIGHT_TEST_EXCHANGES is not set")
	}
	s := newTest(t)
	l := newLab(t, response("Content-Type: application/json\r\n", `{"ok":true}`))
	const each = 500
	var group sync.WaitGroup
	slots := make(chan bool, 16)
	for from := 0; from < size; from += each {
		slots <- true
		group.Go(func() {
			defer func() { <-slots }()
			var steps []StepRequest
			for i := from; i < from+each; i++ {
				// 300 routes, some with a body, and 2000 pages that make one.
				path := fmt.Sprintf("/api/v1/collection-%c%c/%d/part-%c?page=%d&sort=name", 'a'+i%10, 'a'+i%7, i, 'a'+i%4, i%50)
				if i%11 == 0 {
					path = fmt.Sprintf("/articles/%x-title-of-%d", i%2000, i%2000)
				}
				text := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: a\r\nCookie: session=session-value-%06d; lang=fr\r\n\r\n", path, i%4)
				if i%5 == 0 {
					body := fmt.Sprintf(`{"name":"n%d","tags":[1,2],"address":{"city":"x"}}`, i)
					text = fmt.Sprintf("POST %s HTTP/1.1\r\nHost: a\r\nContent-Type: application/json\r\nContent-Length: %d\r\nCookie: session=session-value-%06d\r\n\r\n%s", path, len(body), i%4, body)
				}
				steps = append(steps, StepRequest{Send: &SendStep{Text: &text}}, StepRequest{Read: &ReadStep{Responses: 1, TimeoutMS: 60_000}})
			}
			if _, err := s.Sequence(t.Context(), Owner, SequenceRequest{Target: l.Target, TimeoutMS: 600_000, Connections: []ConnectionRequest{{ID: "a", Steps: steps}}}); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	mustConfigure(t, s, ConfigureRequest{Identities: []IdentityRequest{{Name: "alice", From: "e1", Take: []string{"cookie.session"}}, {Name: "bob", From: "e2", Take: []string{"cookie.session"}}}})
	path := s.project.store.Path()
	if _, err := s.Open("other", MayCreate); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE exchange SET base_id = id - id % 100 + 1, actor = 'agent:a' WHERE id % 5 = 3"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open("test", MustExist); err != nil {
		t.Fatal(err)
	}
	send := func() time.Duration {
		start := time.Now()
		mustSend(t, s, rawRequest(l.Target, "GET /api/v1/new/1?a=1 HTTP/1.1\r\nHost: a\r\n\r\n"))
		return time.Since(start)
	}
	measure := func(what string, actor string, r SitemapRequest) {
		start := time.Now()
		m := mustMap(t, s, actor, r)
		t.Logf("%-34s %-10s %8v  %d routes", what, actor, time.Since(start).Round(10*time.Microsecond), m.Coverage.Routes)
	}
	alone := time.Duration(0)
	for range 20 {
		alone = max(alone, send())
	}
	// The slowest: the first answer, that reads all of the requests. Sends go on meanwhile.
	done, during, count := make(chan bool), time.Duration(0), 0
	group.Go(func() {
		for {
			select {
			case <-done:
				return
			default:
				during, count = max(during, send()), count+1
			}
		}
	})
	measure("the first time", Owner, SitemapRequest{})
	close(done)
	group.Wait()
	t.Logf("the slowest send: %v alone, %v among %d during the first answer", alone, during, count)
	measure("again", Owner, SitemapRequest{})
	send()
	measure("after a new exchange", Owner, SitemapRequest{})
	measure("the first time, secrets included", agent, SitemapRequest{})
	send()
	measure("after a new exchange", agent, SitemapRequest{})
	measure("with a path", agent, SitemapRequest{Path: "part-a"})
	measure("of one route", agent, SitemapRequest{ID: "e1"})
	measure("not tried as bob", agent, SitemapRequest{NotTried: leftParameter, As: "bob"})
	start := time.Now()
	found, err := s.Search(t.Context(), agent, SearchRequest{Route: "e1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%-34s %-10s %8v  %d exchanges", "a search in a route", agent, time.Since(start).Round(10*time.Microsecond), len(found.Exchanges))
	for name, r := range map[string]SearchRequest{
		"a search as bob": {As: "bob"}, "a search as anybody, of a path not there": {As: Anonymous, Path: "/nowhere"}, "a search as undeclared": {As: "undeclared", Path: "/nowhere"},
	} {
		start := time.Now()
		found, err := s.Search(t.Context(), agent, r)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%-34s %-10s %8v  %d exchanges", name, agent, time.Since(start).Round(10*time.Microsecond), len(found.Exchanges))
	}
	var memory runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&memory)
	t.Logf("%d MB in use", memory.HeapAlloc>>20)
}
