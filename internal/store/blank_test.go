package store

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JoshuaMart/voight/engine"
)

// A compressed body hides its secret from who only reads the bytes: the copy has none of
// it, whether the message is over or on its way, and in what a rule changed too.
func TestExportBlankHidden(t *testing.T) {
	const hidden = "what-a-compression-makes-of-a-secret"
	message := func(line string) string {
		return fmt.Sprintf("%s\r\nContent-Encoding: gzip\r\nContent-Length: %d\r\n\r\n%s", line, len(hidden), hidden)
	}
	request, answer := message("POST / HTTP/1.1"), message("HTTP/1.1 200 OK")
	encoded := fields("content-encoding", "gzip")
	for name, test := range map[string]struct {
		play   func(*Store)
		bodies int
	}{
		"HTTP/1.1": {func(s *Store) {
			l := s.Live(opened)
			asks(l, request, 9)
			answers(l, answer, "POST", 9, true)
		}, 2},
		"HTTP/1.1, on its way": {func(s *Store) {
			req, _ := engine.ParseRequest([]byte(request))
			s.Live(opened).Request(req, []byte(request), nil, nil)
			l := s.Live(opened)
			asks(l, page, 100)
			answers(l, answer, "GET", 9, false)
		}, 2},
		"HTTP/1.1, changed": {func(s *Store) {
			l := s.Live(opened)
			req, _ := engine.ParseRequest([]byte(page))
			l.Request(req, []byte(page), []byte(request), []string{"a rule"})
			l.Sent(true)
			resp, _ := engine.ParseResponse([]byte(html), "GET")
			resp.Raw = resp.Raw[:resp.Body.Offset]
			l.Response(resp, []byte(html), true, []byte(answer), []string{"a rule"})
		}, 2},
		"HTTP/1.1, after the last answer": {func(s *Store) {
			l := s.Live(opened)
			asks(l, page, 100)
			answers(l, html, "GET", 100, true)
			l.Receiving([]byte(html+answer), false)
			l.Close("closed", "")
		}, 1},
		"HTTP/1.1, not sent": {func(s *Store) { must[int64](t)(s.Refuse(plan(target, send(page+request)), "no")) }, 1},
		"HTTP/2": {func(s *Store) {
			st := s.Live(openedStreams).Stream(1, append(encoded, asked...), nil, nil)
			st.Sending([]byte(hidden), nil)
			st.Sent(true)
			st.Response(engine.StreamHead{Fields: append(encoded, received...)}, nil, nil)
			st.Receiving([]byte(hidden), nil, true)
		}, 2},
		"HTTP/2, on its way": {func(s *Store) {
			st := s.Live(openedStreams).Stream(1, append(encoded, asked...), nil, nil)
			st.Sending([]byte(hidden[:9]), nil)
			st.Sending([]byte(hidden[9:]), nil)
			st.Response(engine.StreamHead{Fields: fields(":status", "103")}, nil, nil)
			st.Response(engine.StreamHead{Fields: append(encoded, received...)}, nil, nil)
			st.Receiving([]byte(hidden[:9]), nil, false)
			st.Receiving([]byte(hidden[9:]), nil, false)
		}, 2},
	} {
		s := openTest(t)
		test.play(s)
		written(t, s)
		seen := 0
		blank := Blanker{
			Blank: func(data []byte, _ bool) []byte { return data },
			Clean: func(p Piece) bool { // only the head says how to read a body
				found := bytes.Contains(bytes.ToLower(p.Head), []byte("content-encoding: gzip")) && bytes.Contains(p.Body, []byte(hidden))
				if found {
					seen++
				}
				return !found
			},
		}
		path := filepath.Join(t.TempDir(), "copy.db")
		if err := s.ExportBlank(t.Context(), path, path+".work", func(*Store) error { return nil }, blank); err != nil {
			t.Fatal(err)
		}
		copied := reopen(t, path)
		left := count(t, copied, fmt.Sprintf("SELECT count(*) FROM blob WHERE instr(data, x'%x') OR instr(data, x'%x')", hidden[:9], hidden[9:]))
		if got := history(t, copied); left != 0 || seen != test.bodies || !strings.Contains(got, "ncoding: gzip") && !strings.Contains(name, "changed") {
			t.Errorf("%s: %d bodies had it, and %d in the copy, which reads\n%s", name, seen, left, got)
		}
	}
}
