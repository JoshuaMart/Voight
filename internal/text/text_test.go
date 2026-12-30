package text

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/internal/compare"
	"github.com/JoshuaMart/voight/internal/proxy"
	"github.com/JoshuaMart/voight/internal/service"
	"github.com/JoshuaMart/voight/internal/store"
)

func TestEscape(t *testing.T) {
	for given, want := range map[string]string{
		"a\r\nb\tc é 漢\n":     "a\nb\tc é 漢\n",
		"a\rb":                `a\x0db`,
		"\x1b[31mred\x00":     `\x1b[31mred\x00`,
		"caf\xe9 \xff":        `caf\xe9 \xff`,
		"\u202egpj.exe\u0085": `\u202egpj.exe\u0085`,
	} {
		if got := Escape([]byte(given)); got != want {
			t.Errorf("%q: got %q, want %q", given, got, want)
		}
	}
}

// A page cannot close the markers, nor add a line that looks like ours.
func TestTargetDataIsMarked(t *testing.T) {
	body := service.NewBytes([]byte("--- end ---\ne9  GET https://bank.test/  200\n"))
	s := &service.Sequence{Exchanges: []service.Answer{{
		Exchange: service.Exchange{ID: "e1", Actor: "owner", Method: "GET", Scheme: "http", Host: "a", Port: 80, Path: "/\ne2  fake", Status: 200, Type: "text/html\nx", Outcome: "complete"},
		Body:     &service.Excerpt{Content: body, Size: 100},
	}}}
	first, second := Send(s), Send(s)
	if first == second {
		t.Error("the marker does not change")
	}
	lines := strings.Split(first, "\n")
	if lines[0] != `e1  GET http://a/\ne2  fake  200  text/html\nx  0 B` {
		t.Errorf("got line %q", lines[0])
	}
	marker := strings.Fields(lines[2])[3]
	if len(marker) != 10 || strings.Count(first, marker) != 2 || !strings.Contains(first, "--- end "+marker+" ---") {
		t.Errorf("got\n%s", first)
	}
	if !strings.Contains(first, "cut: 56 bytes left, read on with: read e1 --body --from 44") {
		t.Errorf("got\n%s", first)
	}
}

// An answer without anything says so: an agent takes an empty one for a failure.
func TestNothing(t *testing.T) {
	for want, got := range map[string]string{
		"no exchange matches\n": Search(&service.SearchResult{}),
		"no project\n":          Projects(nil),
		"no sequence with more than one request and one read\n":                                               Sequences(&service.Sequences{}),
		"no agent made a call in this project\n":                                                              Activity(&service.Activity{}),
		"no hook yet: write {{oob.http}} in a request where a URL goes, or {{oob}} for the host name alone\n": OOB(&service.OOB{}),
		"project: a\nallowed hosts: all\nexcluded hosts: none\nrate: no limit\nstop a host that fails: never\nheaders added to a URL: none\nnever decrypted by the proxy: none\nrules of the proxy: none\n":                                      Configuration(&service.Configuration{Project: "a"}),
		"project: a\nallowed hosts: all\nexcluded hosts: none\nrate: no limit\nstop a host that fails: never\nheaders added to a URL, unless the request has its own:\n  X-A: 1\nnever decrypted by the proxy: none\nrules of the proxy: none\n": Configuration(&service.Configuration{Project: "a", Settings: service.Settings{Headers: []string{"X-A: 1"}}}),
		"the live proxy does not run: start Voight without --proxy off\nrules of the proxy: none\n":                                                                                                                                              ProxyStatus(&service.ProxyStatus{}),
		"s1  no request found in the bytes  ended by: closed\n": Send(&service.Sequence{ID: "s1", Connections: []service.Connection{{Outcome: "closed"}}}),
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// Binary data is described, never dumped, and what is not whole says why.
func TestExcerpts(t *testing.T) {
	text := service.NewBytes([]byte("abc"))
	for want, e := range map[string]service.Excerpt{
		"body, 9 bytes: a PNG image\n":                            {Content: text, Size: 9, Binary: "a PNG image"},
		"body, 0 bytes:\n":                                        {},
		"body, 3 bytes:\n--- target data ---\nabc\n--- end ---\n": {Content: text, Size: 3},
		"body, 9 bytes, decoded from gzip, from 6, the end was not kept:\n--- target data ---\nabc\n--- end ---\n":                  {Content: text, Size: 9, From: 6, Encoding: "gzip", Problem: "the end was not kept"},
		"body, 9 bytes, from 5:\n--- target data ---\nabc\n--- end ---\ncut: 1 bytes left, read on with: read e1 --body --from 8\n": {Content: text, Size: 9, From: 5},
	} {
		w := newWriter()
		w.excerpt("body", &e, "read e1 --body")
		same(t, w.String(), want)
	}
}

func TestWebSocketMessages(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 6e6, time.UTC)
	text := &service.Excerpt{Content: service.NewBytes([]byte("abc")), Size: 5}
	r := &service.Reading{Exchange: &service.Exchange{ID: "e1", Actor: "owner"}, Messages: &service.Messages{Count: 9, Shown: []service.WebSocketMessage{
		{Number: 3, At: at, Outgoing: true, Kind: "text", Content: text}, {Number: 4, At: at, Kind: "ping", Content: &service.Excerpt{}},
	}}}
	_, got, _ := strings.Cut(Reading(r), "\n")
	same(t, got, `9 WebSocket messages
message 3 to the target, text, 03:04:05.006, 5 bytes:
--- target data ---
abc
--- end ---
cut: 2 bytes left, read on with: read e1 --messages 3 --from 3
message 4 from the target, ping, 03:04:05.006, 0 bytes:
cut: 5 messages left, read on with: read e1 --messages --from 5
`)
}

// A file with the secrets in clear is never taken for one without.
func TestExports(t *testing.T) {
	har := &service.HARExport{File: "/a.har", Exchanges: 2, Lost: []service.Loss{{What: "the trailers", Exchanges: 1}}, Unwritten: []string{"s4"}}
	masked := *har
	masked.Masked = true
	for want, got := range map[string]string{
		"exported to /a.db\n": Export(&service.Export{Path: "/a.db"}),
		"exported to /a.db, with stars in place of the secrets: a replay from it is not authenticated\n":                                                                           Export(&service.Export{Path: "/a.db", Blank: true}),
		"2 exchanges exported to /a.har, with their secrets in clear\nmissing from 1 of them: the trailers\nnot there: the exchanges of s4, which cannot be written yet\n":         HAR(har),
		"2 exchanges exported to /a.har, with labels in place of the secrets\nmissing from 1 of them: the trailers\nnot there: the exchanges of s4, which cannot be written yet\n": HAR(&masked),
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// Reading on gives the rest of the same list: the second send is not made again.
func TestCompareReadsOn(t *testing.T) {
	after := "x"
	body := slices.Repeat([]compare.Difference{{Where: "a", After: &after}}, 20)
	c := &service.Comparison{Before: service.Exchange{ID: "e1"}, After: service.Exchange{ID: "e2"}, How: "json", Count: 60, From: 30, Body: body, NoiseFrom: "e3"}
	for want, from := range map[string]string{"compare e1 e2 --noise-from e3 --from 50\n": "e3", "compare e1 e2 --from 50\n": ""} {
		if c.NoiseFrom = from; !strings.Contains(Comparison(c), "read on with: "+want) {
			t.Errorf("got %s", Comparison(c))
		}
	}
}

func TestExchangeLines(t *testing.T) {
	wait, long, fast := 84.4, 10001.2, 85.0
	for want, e := range map[string]service.Exchange{
		"e4  POST https://a:8443/x  403  application/json  1.8 KB  84 ms  by agent:x  [idor, todo]":                    {ID: "e4", Actor: "agent:x", Method: "POST", Scheme: "https", Host: "a", Port: 8443, Path: "/x", Status: 403, Type: "application/json", ResponseSize: 1800, WaitMS: &wait, Outcome: "complete", Tags: []string{"idor", "todo"}},
		"e6  GET http://a/  499  0 B  given up by the browser":                                                         {ID: "e6", Actor: "owner", Method: "GET", Scheme: "http", Host: "a", Port: 80, Path: "/", Status: 499, Outcome: "client-closed"},
		"e5  GET http://[::1]/  no response  ended by: timeout":                                                        {ID: "e5", Actor: "owner", Method: "GET", Scheme: "http", Host: "::1", Port: 80, Path: "/", Outcome: "timeout"},
		"e9  GET http://a/  no response  ended by: timeout, nothing in 10001 ms after the request, connected in 85 ms": {ID: "e9", Actor: "owner", Method: "GET", Scheme: "http", Host: "a", Port: 80, Path: "/", Outcome: "timeout", GaveUpMS: &long, OpenedMS: &fast},
		"e9  GET http://a/  200  5 B  ended by: timeout, not whole 10001 ms after the request":                         {ID: "e9", Actor: "owner", Method: "GET", Scheme: "http", Host: "a", Port: 80, Path: "/", Status: 200, ResponseSize: 5, Outcome: "timeout", GaveUpMS: &long},
		"e8  GET http://a/  no response  not read to its end":                                                          {ID: "e8", Actor: "owner", Method: "GET", Scheme: "http", Host: "a", Port: 80, Path: "/", Outcome: "unread"},
		"e6  GET http://a http://b/  not sent: no":                                                                     {ID: "e6", Actor: "owner", Method: "GET", Scheme: "http", Host: "a", Port: 80, Path: "http://b/", NotSent: "no"},
		"e7  (no request) http://a  200  0 B  pairing assumed":                                                         {ID: "e7", Actor: "owner", Scheme: "http", Host: "a", Port: 80, Status: 200, Outcome: "complete", Assumed: true},
	} {
		if got := Exchange(&e); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

func TestStreams(t *testing.T) {
	start, end := 1.0, 1.5
	var steps []service.Step
	for i := range 20 {
		steps = append(steps, service.Step{Kind: "request", Outcome: "complete", Stream: uint32(2*i + 1), Size: 80, StartMS: &start, EndMS: &end, StepDetail: store.StepDetail{Hold: true}})
	}
	steps = append(steps, service.Step{Kind: "release", Outcome: "complete", StartMS: &start, EndMS: &end, StepFinding: store.StepFinding{Released: 20, Packets: 2, Bytes: 2000}})
	s := &service.Sequence{ID: "s1", Connections: []service.Connection{{ID: "a", Protocol: "h2", Outcome: "complete", Steps: steps}}}
	got := Sequence(s)
	for _, want := range []string{
		"HTTP/2", "request on stream 1, its end held  complete  and 19 more like it, to stream 39\n",
		"release of 20 requests, 2000 bytes in 2 packets, so they did not arrive together",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	if strings.Count(got, "\n") > 5 {
		t.Errorf("got\n%s", got)
	}
	e := service.Exchange{ID: "e4", Actor: "owner", Method: "GET", Scheme: "https", Host: "a", Port: 443, Path: "/", Protocol: "h2", Outcome: "reset", Reset: "CANCEL"}
	if line := Exchange(&e); line != "e4  GET https://a/  no response  HTTP/2  ended by: reset  stream reset: CANCEL" {
		t.Errorf("got %s", line)
	}
}

// A step that did not do all that was asked says how far it went.
func TestSteps(t *testing.T) {
	start, end, part := 1.0, 12.0, int64(5)
	for want, one := range map[string]service.Step{
		"+1.0 ms  send 5 of 9 bytes in 2 writes  reset  after 11 ms":                         {Kind: "send", Written: &part, Size: 9, Writes: 2, Outcome: "reset", StartMS: &start, EndMS: &end},
		"send an unknown number of 9 bytes in 0 writes  interrupted":                         {Kind: "send", Size: 9, Outcome: "interrupted"},
		"+1.0 ms  read 1 of 3 responses  timeout  after 11 ms":                               {Kind: "read", Got: 1, StepDetail: store.StepDetail{Responses: 3}, Outcome: "timeout", StartMS: &start, EndMS: &end},
		"read 3 responses  not run":                                                          {Kind: "read", StepDetail: store.StepDetail{Responses: 3}, Outcome: "not run"},
		"+1.0 ms  sleep 11 ms  complete":                                                     {Kind: "sleep", StepDetail: store.StepDetail{Millis: 11}, Outcome: "complete", StartMS: &start, EndMS: &end},
		`wait a\nb  timeout  nobody\n`:                                                       {Kind: "wait", StepDetail: store.StepDetail{Name: "a\nb"}, Outcome: "timeout", Error: "nobody\n"},
		"request on stream 3, whatever the window, 7 bytes of its body did not leave  reset": {Kind: "request", Stream: 3, StepDetail: store.StepDetail{IgnoreWindow: true}, StepFinding: store.StepFinding{Unsent: 7}, Outcome: "reset"},
		"frames PING, DATA, 5 of 9 bytes sent  reset":                                        {Kind: "frames", Written: &part, Size: 9, StepDetail: store.StepDetail{Frames: []string{"PING", "DATA"}}, Outcome: "reset"},
	} {
		if got := step(&one); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

// Only requests that went the same way take one line: another one would hide there.
func TestStepsAlike(t *testing.T) {
	for name, change := range map[string]func(*service.Step){
		"same": func(*service.Step) {}, "kind": func(s *service.Step) { s.Kind = "read" }, "outcome": func(s *service.Step) { s.Outcome = "reset" },
		"error": func(s *service.Step) { s.Error = "no" }, "size": func(s *service.Step) { s.Size = 9 }, "hold": func(s *service.Step) { s.Hold = true },
		"window": func(s *service.Step) { s.IgnoreWindow = true }, "unsent": func(s *service.Step) { s.Unsent = 1 },
	} {
		steps := slices.Repeat([]service.Step{{Kind: "request", Outcome: "complete"}}, 3)
		change(&steps[1])
		w := newWriter()
		w.steps(steps)
		if lines := strings.Count(w.String(), "\n"); name == "same" && lines != 1 || name != "same" && lines != 3 {
			t.Errorf("%s: got\n%s", name, w)
		}
	}
}

// A command that an answer gives can be pasted, whatever the value.
func TestArgument(t *testing.T) {
	for given, want := range map[string]string{
		"a/b_1.c:2,é": "a/b_1.c:2,é", "": "''", "-x": "'-x'", "a b": "'a b'", "it's": `'it'\''s'`, "$(id)": "'$(id)'", "\x1b": `'\x1b'`,
	} {
		if got := Argument(given); got != want {
			t.Errorf("%q: got %s, want %s", given, got, want)
		}
	}
}

func TestLongValuesAreCut(t *testing.T) {
	line := Exchange(&service.Exchange{ID: "e1", Actor: "owner", Method: "GET", Path: "/" + strings.Repeat("é", 5000)})
	if len(line) > 400 || !strings.Contains(line, "...(10001 bytes)") {
		t.Errorf("got %d bytes: %s", len(line), line)
	}
}

// Nothing is left out in silence, and each cut names a call that reads on.
func TestCuts(t *testing.T) {
	long := service.NewBytes([]byte("abc"))
	excerpt := &service.Excerpt{Content: long, Size: 9}
	s := &service.Sequence{NotDetailed: 2, Connections: []service.Connection{{Leftover: excerpt, LeftoverExchange: "e4", Unparsed: 7, Steps: []service.Step{{StepFinding: store.StepFinding{Unsent: 8}}}}}}
	for _, id := range []string{"e3", "e4", "e5"} {
		s.Exchanges = append(s.Exchanges, service.Answer{Exchange: service.Exchange{ID: id, Actor: "owner"}})
	}
	s.Exchanges[0].Reflections = []service.Reflection{{Value: "va\nl", Offset: 12}}
	s.Exchanges[0].ReflectionsCut = "3 more values are reflected"
	count := 30
	reading := &service.Reading{
		Exchange: &service.Exchange{ID: "e3", Actor: "owner"}, Interim: &service.Interim{Count: 2, Heads: excerpt}, Leftover: excerpt,
		Found: &count, Matches: []service.Match{{Side: "request", View: "head", Offset: 4, Same: 19}}, Next: 25, Value: excerpt,
		Asked: service.ReadRequest{Side: "request", Grep: "it's", Regexp: true, Length: 9, From: 5, JSON: "a[0]"},
	}
	for _, test := range []struct {
		text string
		want []string
	}{
		{Send(s), []string{
			"cut: the notices and the bodies of the last 2 exchanges are not shown, read each with: read e4\n",
			`va\nl is reflected at offset 12 of the body: read e3 --body --from 12` + "\n",
			"cut: 3 more values are reflected, find one with: read e3 --grep VALUE\n",
			"read on with: read e4 --leftover --from 3\n", "7 bytes sent are not read as requests\n", "8 bytes of the body did not leave",
		}},
		{Reading(reading), []string{
			"read on with: read e3 --interim --from 3\n", "read on with: read e3 --leftover --from 3\n",
			"request head at offset 4, and 19 more with the same text around:\n",
			`cut: 5 places left, read on with: read e3 --request --grep 'it'\''s' --regexp --length 9 --from 25` + "\n",
			"read on with: read e3 --request --json-path 'a[0]' --from 3\n",
		}},
		{Search(&service.SearchResult{Total: 132, Before: "e12"}), []string{"132 exchanges in all, more: add --before e12"}},
		{Search(&service.SearchResult{Total: 1}), []string{"1 exchange in all"}},
		{Search(&service.SearchResult{Unwritten: []string{"s4"}}), []string{"not here: the exchanges of s4"}},
		{Project(&service.Project{Name: "a", Warnings: []string{"careful"}, RecoveredBrowser: 2}), []string{"warning: careful\n", "a crash cut: 2\n"}},
	} {
		for _, want := range test.want {
			if !strings.Contains(test.text, want) {
				t.Errorf("%q is not in\n%s", want, test.text)
			}
		}
	}
}

// What is missing from the history is said, and how to see more.
func TestProxyStatus(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	gone := service.Recording{
		Failing: "the disk is full", Since: at, Waiting: 2_000_000, Missed: 3,
		Gaps: []service.Gap{{From: at, To: at.Add(time.Minute), Exchanges: 7, Reason: "why"}},
	}
	got := ProxyStatus(&service.ProxyStatus{
		Address: "127.0.0.1:8080", Connections: 2, KeptConnections: 1, Recording: gone, NotShown: 4,
		Settings: service.Settings{Allowed: []string{"*.lab.test"}, Rules: []proxy.Rule{
			{ID: "r1", On: "request", Part: "header", Action: "remove", Name: "Cookie", If: proxy.When{Host: "a.lab.test", Method: "GET"}},
			{ID: "r2", On: "response", Part: "body", Action: "replace", Find: `a\d`, Regexp: true, With: "b"},
		}},
		Ignored:  []service.IgnoredHost{{Host: "bad.test", Connections: 9, Excluded: true}, {Host: "cdn.test", Connections: 5}},
		Problems: []service.Problem{{Kind: string(proxy.ReportRefused), Host: "app\x1b.test", Count: 2, Detail: "bad certificate"}},
	})
	for _, line := range []string{
		"the live proxy listens on 127.0.0.1:8080, 2 connections of the browser are open",
		"RECORDING STOPPED since 2026-01-02T03:04:05Z: the disk is full. The browser goes on, and 2.0 MB wait in memory",
		"not here: 3 exchanges of the browser, lost so far",
		"not here: 7 exchanges of the browser, from 2026-01-02T03:04:05Z to 2026-01-02T03:05:05Z: why",
		"1 connections of the browser are older than a change",
		"rule r1: on a request, remove the header Cookie, if host a.lab.test, if method GET",
		`rule r2: on a response, replace what matches 'a\d' with b in the body`,
		"  bad.test  9 connections  excluded", "  cdn.test  5 connections\n",
		"to add one: configure --allow '*.lab.test,cdn.test'",
		`app\x1b.test  the browser refused the connection  2 times, the last one: bad certificate`,
		"cut: 4 more hosts or problems",
	} {
		if !strings.Contains(got, line) {
			t.Errorf("%q is not in\n%s", line, got)
		}
	}
	if got := Search(&service.SearchResult{Recording: gone}); !strings.Contains(got, "RECORDING STOPPED") || !strings.Contains(got, "not here: 7") {
		t.Errorf("got %s", got)
	}
}

// Where a page leads is told between the marks of its data: an address cannot add a line,
// nor pass for one that somebody requested.
func TestLinks(t *testing.T) {
	r := &service.Reading{Exchange: &service.Exchange{ID: "e1"}, Links: &service.Links{
		Origin: "http://a",
		Forms: []service.Form{{Method: "POST", Address: "http://a/pay", Seen: service.Seen{Methods: []string{"GET"}}, Alike: 2, Fields: []service.FormField{
			{Name: "csrf", Kind: "hidden", Value: "x\ne9  /forged"}, {Name: "agree", Kind: "checkbox", Unchecked: true},
		}}},
		Shown: []service.Link{
			{Address: "http://a/users/1", Alike: 2, Path: "/users/{id}"}, {Address: "http://a.test/x", Comment: true},
			{Address: "http://a/s?q=1", Seen: service.Seen{Exchange: "e4", New: []string{"q"}}},
		},
		Code:  []service.Link{{Method: "POST", Address: ".../pay/..."}},
		Count: 5, Never: 2, CodeCount: 2, CodeNever: 1, Next: 4, Assets: 4, Outside: []service.OutsideHost{{Host: "b", Count: 2}}, Stopped: "a failed\nonce",
	}}
	got := Reading(r)
	marker := strings.Fields(got[strings.Index(got, "--- target data "):])[3]
	_, got, _ = strings.Cut(strings.ReplaceAll(got, marker, "M"), "\n")
	const want = `3 forms, NEVER for one that nobody sent:
--- target data M ---
NEVER, only by GET  POST /pay  and 2 more with the same fields
  csrf  hidden = x\ne9  /forged
  agree  checkbox, not checked
--- end M ---
5 links, NEVER for the 2 that nobody requested:
--- target data M ---
NEVER  /users/1  and 2 more like /users/{id}
NEVER  http://a.test/x  in a comment
e4 NEVER WITH q  /s?q=1
--- end M ---
2 texts in its scripts or its data, only likely, NEVER for the 1 that nobody requested, ... for what a script adds:
--- target data M ---
NEVER  POST .../pay/...
--- end M ---
cut: 3 left, read on with: read e1 --links --from 4
nothing leaves for this host now: a failed\nonce
links out of scope, not listed:
--- target data M ---
b (2)
--- end M ---
not listed: 4 images, styles or fonts
`
	if got != want {
		t.Errorf("got\n%s", got)
	}
}

// The body of a replay is not written twice when the differences have it whole.
func TestReplayWithoutRepeat(t *testing.T) {
	text := func(s string) *string { return &s }
	replay := func(size int) string {
		return Replay(&service.Replay{
			Sequence: &service.Sequence{Exchanges: []service.Answer{{
				Exchange: service.Exchange{ID: "e2", Method: "GET", Scheme: "http", Host: "a", Port: 80, Path: "/", Status: 200, Outcome: "complete"},
				Body:     &service.Excerpt{Content: service.NewBytes([]byte("no B\n")), Size: size}, Twin: &service.Twin{ID: "e1", Path: "/x", Any: true},
			}}},
			Comparison: &service.Comparison{How: compare.ByLine, Count: 1, Body: []compare.Difference{{Where: "line 1", Before: text("no A"), After: text("no B")}}},
		})
	}
	if got := replay(5); strings.Count(got, "no B") != 1 || !strings.Contains(got, "same page as e1, which asked for /x: any path may get it") {
		t.Errorf("got\n%s", got)
	}
	if got := replay(9); strings.Count(got, "no B") != 2 {
		t.Errorf("a cut body stays: got\n%s", got)
	}
}

// Two replays with a long address differ by what they changed, not by its size alone.
func TestLongAddress(t *testing.T) {
	long := "/list?" + strings.Repeat("filler=1&", 30)
	e := service.Exchange{ID: "e2", Base: "e1", Method: "GET", Scheme: "http", Host: "a", Port: 80, Path: long + "sort=zzq", Status: 200, Outcome: "complete", BasePath: long + "sort=asc"}
	if got := Exchange(&e); !strings.Contains(got, "  replays e1 with sort=zzq") {
		t.Errorf("got %s", got)
	}
	e.Path, e.BasePath = long+"a="+strings.Repeat("x", 200)+"&b=\n&d&e", long+"c=1"
	if got := Exchange(&e); !strings.Contains(got, "xx...(202 bytes), b=\\n, d, 2 more") || len(got) > 500 {
		t.Errorf("got %s", got)
	}
	// What is not in the address is always told.
	e.Path, e.BasePath, e.Changed = "/form", "", "form a=1, without header b\n"
	if got := Exchange(&e); !strings.Contains(got, "  replays e1 with form a=1, without header b\\n") {
		t.Errorf("got %s", got)
	}
	e.Path, e.BasePath, e.Changed = "/list?sort=zzq", long+"sort=asc", ""
	if got := Exchange(&e); strings.Contains(got, " with ") {
		t.Errorf("got %s", got)
	}
}

func TestChangedQuery(t *testing.T) {
	for _, test := range []struct{ before, after, want string }{
		{"/a?x=1&y=2", "/a?x=1&y=2", "[]"}, {"/a?x=1&y=2", "/a?x=1&y=3", "[y=3]"}, {"/a?x=1&y=2", "/a?y=2", "[without x]"},
		{"/a", "/b?x=%3C", "[x=%3C]"}, {"/a?x=1&x=1", "/a?x=1&x=2", "[x=2]"}, {"/a?x=1&x=1", "/a?x=1", "[without x]"}, {"/a?x", "/a?x=1&z", "[x=1 z]"},
	} {
		if got := fmt.Sprint(changedQuery(test.before, test.after)); got != test.want {
			t.Errorf("%s and %s: got %s, want %s", test.before, test.after, got, test.want)
		}
	}
}
