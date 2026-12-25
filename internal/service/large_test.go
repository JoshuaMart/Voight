package service

import (
	"fmt"
	"os"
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
