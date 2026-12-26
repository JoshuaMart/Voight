package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A lab is a server that answers each read with the same bytes, and records what
// it receives.
type lab struct {
	Target
	connections atomic.Int32
	mu          sync.Mutex
	received    bytes.Buffer
}

func newLab(t *testing.T, answer string) *lab {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	l := &lab{Target: Target{Scheme: "http", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port}}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			l.connections.Add(1)
			go func() {
				defer conn.Close()
				buf := make([]byte, 1<<16)
				for {
					n, err := conn.Read(buf)
					l.mu.Lock()
					l.received.Write(buf[:n])
					l.mu.Unlock()
					if err != nil {
						return
					}
					io.WriteString(conn, answer)
				}
			}()
		}
	}()
	return l
}

func (l *lab) url(path string) string { return fmt.Sprintf("http://127.0.0.1:%d%s", l.Port, path) }

func (l *lab) bytes() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.received.String()
}

func response(headers, body string) string {
	return fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n%s\r\n%s", len(body), headers, body)
}

func newTest(t *testing.T) *Service {
	t.Helper()
	s, err := New(Options{Dir: t.TempDir(), Own: []netip.AddrPort{netip.MustParseAddrPort("127.0.0.1:1")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open("test", MayCreate); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Stop() })
	return s
}

func rawRequest(target Target, data string) SendRequest {
	b := NewBytes([]byte(data))
	return SendRequest{Target: &target, Raw: &b, TimeoutMS: 5000}
}

func mustSend(t *testing.T, s *Service, r SendRequest) *Sequence {
	t.Helper()
	answer, err := s.Send(t.Context(), "owner", r)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func search(t *testing.T, s *Service, r SearchRequest) string {
	t.Helper()
	result, err := s.Search(t.Context(), Owner, r)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, e := range result.Exchanges {
		ids = append(ids, e.ID)
	}
	if result.Before != "" {
		ids = append(ids, "before "+result.Before)
	}
	return strings.Join(ids, " ")
}

func kindOf(err error) Kind {
	var known *Error
	if errors.As(err, &known) {
		return known.Kind
	}
	return Kind(fmt.Sprint(err))
}

func TestRawSendIsExact(t *testing.T) {
	s, l := newTest(t), newLab(t, response("", "ok"))
	const odd = "GET /\x00\xff HTTP/1.1\nHost : elsewhere.test\nTransfer-Encoding: \x0bchunked\n\n"
	answer := mustSend(t, s, rawRequest(l.Target, odd))
	if l.bytes() != odd {
		t.Errorf("the target received %q", l.bytes())
	}
	if len(answer.Exchanges) != 1 || len(answer.Exchanges[0].RequestNotices) < 3 || answer.Exchanges[0].Actor != "owner" {
		t.Errorf("got %+v", answer.Exchanges)
	}
	data, cut, err := raw(t, s, "e1", "request", 0)
	if string(data) != odd || cut || err != nil {
		t.Errorf("recorded %q, %v, %v", data, cut, err)
	}
	if data, _, _ = raw(t, s, "e1", "", 0); string(data) != response("", "ok") {
		t.Errorf("recorded %q", data)
	}

	// The bytes that follow the length announced are reported.
	answer = mustSend(t, s, rawRequest(l.Target, "POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 2\r\n\r\nabcdef"))
	if n := answer.Exchanges[0].RequestNotices; len(n) != 1 || n[0].Kind != "length-mismatch" || !answer.Exchanges[0].Assumed {
		t.Errorf("got notices %+v", n)
	}
}

func TestStructuredSend(t *testing.T) {
	s, l := newTest(t), newLab(t, response("", "ok"))
	body := NewBytes([]byte("a=1"))
	mustSend(t, s, SendRequest{URL: l.url("/a/../b//%2e?x=é#f"), Headers: []Field{{"X", "1"}}, Body: &body})
	want := fmt.Sprintf("POST /a/../b//%%2e?x=é#f HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nX: 1\r\nContent-Length: 3\r\n\r\na=1", l.Port)
	if l.bytes() != want {
		t.Errorf("got  %q\nwant %q", l.bytes(), want)
	}
	// A request for a host sent to another, with its own Host.
	mustSend(t, s, SendRequest{Target: &l.Target, URL: "https://intern.test?a", Method: "PUT"})
	mustSend(t, s, SendRequest{URL: l.url(""), Headers: []Field{{"hOST", "x"}}})
	if got := strings.TrimPrefix(l.bytes(), want); got != "PUT /?a HTTP/1.1\r\nHost: intern.test\r\n\r\nGET / HTTP/1.1\r\nhOST: x\r\n\r\n" {
		t.Errorf("got %q", got)
	}
}

func TestInvalidSends(t *testing.T) {
	s := newTest(t)
	b := NewBytes(nil)
	target := Target{Scheme: "http", Host: "a"}
	for name, r := range map[string]SendRequest{
		"empty": {}, "raw without target": {Raw: &b}, "both": {Raw: &b, Target: &target, URL: "http://a"},
		"no scheme": {URL: "a.test/"}, "other scheme": {URL: "ftp://a"}, "no host": {URL: "http:///a"}, "credentials": {URL: "http://u:p@a/"},
		"port": {URL: "http://a:99999/"}, "no bytes": {Target: &target, Raw: &Bytes{}}, "negative": {URL: "http://a", Responses: -1},
	} {
		if _, err := s.Send(t.Context(), "owner", r); kindOf(err) != KindInvalid {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if got := search(t, s, SearchRequest{}); got != "" {
		t.Errorf("invalid calls are recorded: %s", got)
	}
}

func TestParseTarget(t *testing.T) {
	for given, want := range map[string]Target{
		"https://Lab.test": {"https", "Lab.test", 0}, "HTTP://a:81/": {"http", "a", 81}, "http://[::1]:8080": {"http", "::1", 8080}, "http://[::1]": {"http", "::1", 0},
	} {
		if got, err := ParseTarget(given); err != nil || got != want {
			t.Errorf("%s: got %+v, %v", given, got, err)
		}
	}
	for _, given := range []string{"", "a", "a:80", "http://", "http://a:0", "http://a:b", "http://a/b"} {
		if got, err := ParseTarget(given); err == nil {
			t.Errorf("%s: got %+v", given, got)
		}
	}
}

func TestScope(t *testing.T) {
	s, l := newTest(t), newLab(t, response("", "ok"))
	allow := func(hosts ...string) {
		t.Helper()
		if _, err := s.Configure(t.Context(), "owner", ConfigureRequest{Allowed: &hosts}); err != nil {
			t.Fatal(err)
		}
	}
	allow("*.lab.test")
	sequence := SequenceRequest{Target: l.Target}
	for _, id := range []string{"a", "b"} {
		data := "GET /" + id + " HTTP/1.1\r\n\r\n"
		sequence.Connections = append(sequence.Connections, ConnectionRequest{ID: id, Steps: []StepRequest{{Send: &SendStep{Text: &data}}}})
	}
	_, err := s.Sequence(t.Context(), "owner", sequence)
	var refused *Error
	if !errors.As(err, &refused) || refused.Kind != KindNotSent || !strings.Contains(refused.Message, "allowed: *.lab.test") || strings.Join(refused.Exchanges, " ") != "e1 e2" {
		t.Fatalf("got %+v", err)
	}
	if l.connections.Load() != 0 {
		t.Error("a refused sequence opened a connection")
	}
	yes := true
	if got := search(t, s, SearchRequest{NotSent: &yes, Text: "GET /b"}); got != "e2" {
		t.Errorf("the refusal is not found: %q", got)
	}
	if r, err := s.Read(t.Context(), Owner, ReadRequest{ID: "s1"}); err != nil || r.Sequence.Outcome != "refused" {
		t.Errorf("got %+v, %v", r, err)
	}

	// The scope looks at the connection, not at what the bytes say.
	allow("127.0.0.1")
	mustSend(t, s, rawRequest(l.Target, "GET http://evil.test/ HTTP/1.1\r\nHost: evil.test\r\n\r\n"))
	if !strings.Contains(l.bytes(), "evil.test") {
		t.Error("the request did not leave")
	}
	if _, err := s.Configure(t.Context(), "owner", ConfigureRequest{Allowed: &[]string{"http://a"}}); kindOf(err) != KindInvalid {
		t.Errorf("got %v", err)
	}

	// The settings stay with the project, with their author.
	if _, err := s.Open("other", MayCreate); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.Configure(t.Context(), "", ConfigureRequest{}); len(c.Allowed) != 0 || c.Project != "other" {
		t.Errorf("the scope followed: %+v", c)
	}
	if _, err := s.Open("test", MustExist); err != nil {
		t.Fatal(err)
	}
	c, err := s.Configure(t.Context(), "", ConfigureRequest{History: true})
	if err != nil || strings.Join(c.Allowed, " ") != "127.0.0.1" || len(c.Changes) != 2 || c.Changes[0].Actor != "owner" {
		t.Errorf("got %+v, %v", c, err)
	}
}

func TestRate(t *testing.T) {
	s, l := newTest(t), newLab(t, response("", "ok")+response("", "ok"))
	rate := 10.0
	if _, err := s.Configure(t.Context(), "owner", ConfigureRequest{Rate: &rate}); err != nil {
		t.Fatal(err)
	}
	two := "GET / HTTP/1.1\r\nHost: a\r\n\r\n"
	r := rawRequest(l.Target, strings.Repeat(two, 12)) // more than the bucket: goes, and leaves a debt
	if a := mustSend(t, s, r); a.WaitedMS != 0 {
		t.Errorf("the first sequence waited %v ms", a.WaitedMS)
	}
	if a := mustSend(t, s, rawRequest(l.Target, two)); a.WaitedMS < 100 {
		t.Errorf("the second sequence waited %v ms", a.WaitedMS)
	}
	negative := -1.0
	if _, err := s.Configure(t.Context(), "owner", ConfigureRequest{Rate: &negative}); kindOf(err) != KindInvalid {
		t.Errorf("got %v", err)
	}
}

// The example of docs/agents/sequences.md, then the forms it does not show.
func TestSequenceJSON(t *testing.T) {
	const document = `{
	  "target": { "scheme": "https", "host": "lab.test", "port": 443 },
	  "connections": [
	    { "id": "attack", "steps": [
	      { "send": { "text": "POST / HTTP/1.1\r\n\r\n", "split": [12], "gap_ms": 50 } },
	      { "read": { "responses": 1, "timeout_ms": 5000 } },
	      { "signal": "poisoned" }
	    ] },
	    { "id": "victim", "steps": [
	      { "wait": "poisoned" },
	      { "wait": { "name": "poisoned", "timeout_ms": 10 } },
	      { "barrier": { "name": "b" } },
	      { "send": { "base64": "/w==" } },
	      { "sleep": 5 },
	      { "close": true }
	    ] }
	  ]
	}`
	var r SequenceRequest
	if err := json.Unmarshal([]byte(document), &r, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	for _, c := range r.Connections {
		for i, step := range c.Steps {
			if _, err := step.build(r.Target); err != nil {
				t.Errorf("%s, step %d: %v", c.ID, i, err)
			}
		}
	}
	if w := r.Connections[1].Steps; w[0].Wait.Name != "poisoned" || w[1].Wait.TimeoutMS != 10 || w[3].Send.Base64[0] != 0xff {
		t.Errorf("got %+v", w)
	}
	for _, wrong := range []string{`{"steps":[{"wait":{"nam":"a"}}]}`, `{"steps":[{"send":{"text":"a","gap":1}}]}`, `{"steps":[{"send":{"text":"\ud800"}}]}`} {
		if err := json.Unmarshal([]byte(wrong), new(ConnectionRequest), json.RejectUnknownMembers(true)); err == nil {
			t.Errorf("%s is accepted", wrong)
		}
	}
	s, two := newTest(t), int64(1)
	for _, step := range []StepRequest{{}, {Sleep: &two, Close: new(bool)}, {Close: new(bool)}, {Send: &SendStep{}}, {Read: &ReadStep{}}, {Wait: &NamedStep{Name: "x"}}} {
		r := SequenceRequest{Target: Target{Scheme: "http", Host: "a"}, Connections: []ConnectionRequest{{ID: "a", Steps: []StepRequest{step}}}}
		if step.Sleep != nil {
			continue // close: false counts for nothing
		}
		if _, err := s.Sequence(t.Context(), "owner", r); kindOf(err) != KindInvalid {
			t.Errorf("%+v: got %v", step, err)
		}
	}
}

func TestSearchText(t *testing.T) {
	var packed bytes.Buffer
	w := gzip.NewWriter(&packed)
	io.WriteString(w, "<p>The Needle\xff</p>")
	w.Close()
	s := newTest(t)
	l := newLab(t, response("Content-Encoding: gzip\r\nX-Head: Marker\r\n", packed.String()))
	for i := range 450 { // several pages, and the same body each time
		path := "/other"
		if i == 0 {
			path = "/first?q=Needle"
		}
		mustSend(t, s, SendRequest{URL: l.url(path)})
	}
	for _, test := range []struct {
		request SearchRequest
		want    string
	}{
		{SearchRequest{Text: "NEEDLE", Limit: 2}, "e450 e449 before e449"},
		{SearchRequest{Text: "NEEDLE", Limit: 2, Before: "e3"}, "e2 e1"},
		{SearchRequest{Text: "NEEDLE", Exact: true}, ""},
		{SearchRequest{Text: "needle", In: "request"}, "e1"},
		{SearchRequest{Text: "marker", Path: "first", In: "response"}, "e1"},
		{SearchRequest{Text: "eedle\xff<", Path: "first"}, "e1"},
		{SearchRequest{Text: "absent"}, ""},
		{SearchRequest{Sequence: "s7", Status: []string{"2xx", "404"}}, "e7"},
	} {
		if got := search(t, s, test.request); got != test.want {
			t.Errorf("%+v: got %q, want %q", test.request, got, test.want)
		}
	}
	for _, wrong := range []SearchRequest{{Host: "http://a"}, {Status: []string{"4x"}}, {Status: []string{"9-1"}}, {Sequence: "e1"}, {Before: "s1"}, {In: "x", Text: "a"}, {In: "request"}, {Limit: -1}, {Limit: 5000}} {
		if _, err := s.Search(t.Context(), Owner, wrong); kindOf(err) != KindInvalid {
			t.Errorf("%+v: got %v", wrong, err)
		}
	}
}

func TestRead(t *testing.T) {
	s := newTest(t)
	body := `{"user": {"roles": ["admin", "dev"], "id": 9007199254740993, "a.b": null}, "text": "` + strings.Repeat("é", 5000) + `end"}`
	l := newLab(t, response("Content-Type: application/json\r\n", body))
	mustSend(t, s, SendRequest{URL: l.url("/x?name=value")})
	read := func(r ReadRequest) *Reading {
		t.Helper()
		r.ID = "e1"
		v, err := s.Read(t.Context(), Owner, r)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	show := func(e *Excerpt) string {
		data, _ := e.Content.Data()
		return string(data)
	}

	v := read(ReadRequest{})
	if v.Request == nil || v.Response == nil || v.Request.Body != nil || !strings.HasPrefix(show(v.Request.Head), "GET /x") || v.Response.Body.Size != len(body) || v.Times.ResponseStart.IsZero() {
		t.Errorf("got %+v", v)
	}
	// Reading on from each excerpt gives the whole.
	whole := ""
	for {
		v := read(ReadRequest{View: "body", From: len(whole), Length: 777})
		if v.Request != nil || v.Response.Body.From != len(whole) {
			t.Fatalf("got %+v", v)
		}
		part := show(v.Response.Body)
		if whole += part; part == "" || len(whole) >= len(body) {
			break
		}
	}
	if whole != body {
		t.Error("the parts do not make the whole")
	}
	if v = read(ReadRequest{View: "head", Side: "request"}); v.Response != nil || v.Request == nil {
		t.Errorf("got %+v", v)
	}
	if v = read(ReadRequest{Grep: "ADMIN"}); *v.Found != 1 || v.Matches[0].Side != "response" || v.Matches[0].Offset != strings.Index(body, "admin") {
		t.Errorf("got %+v", v.Matches)
	}
	if v = read(ReadRequest{Grep: "é"}); *v.Found != 5000 || len(v.Matches) != maxMatches {
		t.Errorf("found %d", *v.Found)
	}
	for path, want := range map[string]string{
		"user.roles[1]": `"dev"`, "$.user.id": "9007199254740993", `user["a.b"]`: "null", "user.roles": `["admin", "dev"]`,
	} {
		if v = read(ReadRequest{JSON: path}); show(v.Value) != want {
			t.Errorf("%s: got %q", path, show(v.Value))
		}
	}
	for _, r := range []ReadRequest{
		{ID: "e1", JSON: "user.none"}, {ID: "e1", JSON: "user[0]"}, {ID: "e1", JSON: "user..id"}, {ID: "e1", JSON: "user.roles[9]"}, {ID: "e1", JSON: "text.a"}, {ID: "e1", JSON: "[", Side: "request"},
		{ID: "x"}, {ID: "e0"}, {ID: "e-1"}, {ID: "e1", View: "tail"}, {ID: "e1", Side: "left"}, {ID: "e1", From: 3}, {ID: "e1", View: "body", From: -1}, {ID: "e1", View: "body", Grep: "a"}, {ID: "s1", View: "body"},
	} {
		if _, err := s.Read(t.Context(), Owner, r); kindOf(err) != KindInvalid {
			t.Errorf("%+v: got %v", r, err)
		}
	}
	for _, id := range []string{"e99", "s99"} {
		if _, err := s.Read(t.Context(), Owner, ReadRequest{ID: id}); kindOf(err) != KindNotFound {
			t.Errorf("%s: got %v", id, err)
		}
	}
}

func TestExcerpts(t *testing.T) {
	if e := excerpt([]byte("aé"), 0, 2); *e.Content.Text != "a" || e.Size != 3 {
		t.Errorf("got %+v", e)
	}
	if e := excerpt([]byte("\x89PNG\r\n\x1a\n\x00\x00"), 0, 100); e.Binary == "" || e.Length() != 0 {
		t.Errorf("got %+v", e)
	}
	if e := excerpt([]byte("caf\xe9 au lait"), 0, 100); e.Binary != "" || string(e.Content.Base64) != "caf\xe9 au lait" {
		t.Errorf("got %+v", e)
	}
	if e := excerpt([]byte("abc"), 10, 5); e.From != 3 || e.Length() != 0 {
		t.Errorf("got %+v", e)
	}

	// A value sent that comes back far in the page is shown.
	s := newTest(t)
	l := newLab(t, response("", strings.Repeat("x", 9000)+"<b>it's me</b>"))
	a := mustSend(t, s, SendRequest{URL: l.url("/?q=it%27s+me&short=me")}).Exchanges[0]
	if len(a.Reflections) != 1 || a.Reflections[0].Value != "it's me" || a.Reflections[0].Offset != 9003 || a.Body.Length() > answerBudget {
		t.Errorf("got %+v", a.Reflections)
	}
}

// Nothing leaves when it cannot be recorded.
func TestNoRecordNoSend(t *testing.T) {
	s, l := newTest(t), newLab(t, response("", "ok"))
	s.project.store.Close()
	if _, err := s.Send(t.Context(), "owner", rawRequest(l.Target, "GET / HTTP/1.1\r\n\r\n")); kindOf(err) != KindInternal {
		t.Errorf("got %v", err)
	}
	if l.connections.Load() != 0 {
		t.Error("a connection was opened")
	}
}

func raw(t *testing.T, s *Service, id, side string, number int) ([]byte, bool, error) {
	t.Helper()
	r, err := s.Raw(t.Context(), Owner, id, side, number)
	if r.Note != "" {
		t.Errorf("the owner reads %q", r.Note)
	}
	return r.Data, r.Cut, err
}

func TestOwnAddress(t *testing.T) {
	s := newTest(t)
	for _, host := range []string{"127.0.0.1", "localhost", "0.0.0.0", "::ffff:127.0.0.1"} {
		_, err := s.Send(t.Context(), "owner", rawRequest(Target{"http", host, 1}, "GET / HTTP/1.1\r\n\r\n"))
		if kindOf(err) != KindNotSent {
			t.Errorf("%s: got %v", host, err)
		}
		if host != "localhost" && !strings.Contains(err.Error(), "Voight itself") {
			t.Errorf("%s: got %v", host, err)
		}
	}
}

// A sequence in progress is recorded when Voight stops, the project changes, or
// the caller leaves.
func TestInterruptedSequences(t *testing.T) {
	for name, interrupt := range map[string]func(*Service, context.CancelFunc){
		"stop":    func(s *Service, _ context.CancelFunc) { s.Stop() },
		"project": func(s *Service, _ context.CancelFunc) { s.Open("other", MayCreate) },
		"caller":  func(_ *Service, leave context.CancelFunc) { leave() },
	} {
		t.Run(name, func(t *testing.T) {
			s, l := newTest(t), newLab(t, "HTTP/1.1 200 OK\r\nContent-Length: 9\r\n\r\nhalf")
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			done := make(chan *Sequence, 1)
			go func() {
				answer, err := s.Send(ctx, "owner", rawRequest(l.Target, "GET / HTTP/1.1\r\n\r\n"))
				if err != nil {
					t.Error(err)
				}
				done <- answer
			}()
			for l.bytes() == "" {
				time.Sleep(time.Millisecond)
			}
			// The record was there before the first byte left.
			if v, err := s.Read(t.Context(), Owner, ReadRequest{ID: "s1"}); err != nil || v.Sequence.Outcome != "running" || v.Sequence.Connections[0].Steps[0].Size == 0 {
				t.Errorf("the target has a request that is not recorded: %+v, %v", v, err)
			}
			waitRecorded(t, s, "half")
			interrupt(s, leave)
			answer := <-done
			if answer == nil || answer.Outcome != "cancelled" || len(answer.Exchanges) != 1 || answer.Exchanges[0].Status != 200 || answer.Exchanges[0].Outcome != "cancelled" {
				t.Errorf("got %+v", answer)
			}
		})
	}
}

func TestProjects(t *testing.T) {
	s := newTest(t)
	open := func(name string, creation Creation, want Kind) {
		t.Helper()
		_, err := s.Open(name, creation)
		if want == "" && err != nil || want != "" && kindOf(err) != want {
			t.Errorf("open %q: got %v, want %q", name, err, want)
		}
	}
	open("two", MustExist, KindNotFound)
	open("two", MustCreate, "")
	open("two", MustCreate, KindInvalid)
	open("two", MustExist, "")
	for _, name := range []string{"", "../a", ".hidden", "a/b", "a b", strings.Repeat("a", 200)} {
		open(name, MayCreate, KindInvalid)
	}
	all, err := s.Projects()
	if err != nil || len(all) != 2 || all[0].Name != "test" || all[0].Open || !all[1].Open {
		t.Errorf("got %+v, %v", all, err)
	}
	if s.LastProject() != "two" {
		t.Errorf("the last project is %s", s.LastProject())
	}
	path := t.TempDir() + "/copy.db"
	if _, err := s.Export(t.Context(), Owner, path); err != nil {
		t.Error(err)
	}
	if _, err := s.Export(t.Context(), Owner, path); kindOf(err) != KindInvalid {
		t.Errorf("got %v", err)
	}
	if _, err := s.Export(t.Context(), Owner, "relative"); kindOf(err) != KindInvalid {
		t.Errorf("got %v", err)
	}
	if err := s.Stop(); err != nil {
		t.Error(err)
	}
	if _, err := s.Search(t.Context(), Owner, SearchRequest{}); kindOf(err) != KindStopped {
		t.Errorf("got %v", err)
	}
	open("two", MayCreate, KindStopped)
}

func TestNote(t *testing.T) {
	s, l := newTest(t), newLab(t, response("", "ok"))
	mustSend(t, s, SendRequest{URL: l.url("/")})
	e, err := s.Note(t.Context(), "owner", NoteRequest{ID: "e1", Text: "look", Tag: []string{"idor"}})
	if err != nil || strings.Join(e.Tags, " ") != "idor" {
		t.Errorf("got %+v, %v", e, err)
	}
	if v, _ := s.Read(t.Context(), Owner, ReadRequest{ID: "e1"}); len(v.Notes) != 1 || v.Notes[0].Text != "look" {
		t.Errorf("got %+v", v.Notes)
	}
	for _, r := range []NoteRequest{{ID: "e1"}, {ID: "s1", Text: "a"}, {ID: "e1", Tag: []string{"a b"}}, {ID: "e1", Tag: []string{""}}} {
		if _, err := s.Note(t.Context(), "owner", r); kindOf(err) != KindInvalid {
			t.Errorf("%+v: got %v", r, err)
		}
	}
	if _, err := s.Note(t.Context(), "owner", NoteRequest{ID: "e9", Text: "a"}); kindOf(err) != KindNotFound {
		t.Errorf("got %v", err)
	}
}

// waitRecorded waits until bytes received by a running sequence are on the disk.
func waitRecorded(t *testing.T, s *Service, text string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file://"+s.project.store.Path()+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for deadline, found := time.Now().Add(20*time.Second), 0; found == 0; time.Sleep(time.Millisecond) {
		db.QueryRow("SELECT count(*) FROM journal WHERE instr(data, CAST(? AS BLOB)) > 0", text).Scan(&found)
		if time.Now().After(deadline) {
			t.Fatalf("%q is not recorded", text)
		}
	}
}

func shown(e *Excerpt) string {
	data, _ := e.Content.Data()
	return string(data)
}

// What came after the last response asked for is read, found and searched whole.
func TestLeftover(t *testing.T) {
	s := newTest(t)
	const early = "HTTP/1.1 103 Early Hints\r\nLink: </hint>\r\n\r\n"
	smuggled := response("", strings.Repeat("A", 9000)+"NEEDLE")
	l := newLab(t, early+early+response("", "ok")+smuggled)
	get := "GET / HTTP/1.1\r\nHost: a\r\n\r\n"
	a := mustSend(t, s, rawRequest(l.Target, get))
	c := a.Connections[0]
	if c.Leftover == nil || c.Leftover.Size != len(smuggled) || c.LeftoverExchange != "e1" {
		t.Fatalf("got %+v", c)
	}
	read := func(r ReadRequest) *Reading {
		t.Helper()
		r.ID = "e1"
		v, err := s.Read(t.Context(), Owner, r)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	whole := ""
	for len(whole) < len(smuggled) {
		v := read(ReadRequest{Side: "leftover", From: len(whole)})
		if v.Request != nil || v.Response != nil || shown(v.Leftover) == "" {
			t.Fatalf("got %+v", v)
		}
		whole += shown(v.Leftover)
	}
	if whole != smuggled {
		t.Error("the parts do not make the whole")
	}
	if v := read(ReadRequest{Grep: "needle"}); *v.Found != 1 || v.Matches[0].Side != "leftover" || v.Matches[0].Offset != strings.Index(smuggled, "NEEDLE") {
		t.Errorf("got %+v", v.Matches)
	}
	if got := search(t, s, SearchRequest{Text: "NEEDLE"}); got != "e1" {
		t.Errorf("found %q", got)
	}
	if got := search(t, s, SearchRequest{Text: "NEEDLE", In: "request"}); got != "" {
		t.Errorf("found %q", got)
	}
	if data, cut, err := raw(t, s, "e1", "leftover", 0); string(data) != smuggled || cut || err != nil {
		t.Errorf("got %d bytes, %v, %v", len(data), cut, err)
	}

	// The interim responses are read the same way.
	v := read(ReadRequest{})
	if v.Interim == nil || v.Interim.Count != 2 || v.Leftover == nil || v.Interim.Heads.Size != 2*len(early) {
		t.Errorf("got %+v", v)
	}
	if v = read(ReadRequest{Side: "interim", From: len(early)}); shown(v.Interim.Heads) != early {
		t.Errorf("got %+v", v.Interim.Heads)
	}
	if v = read(ReadRequest{Grep: "</hint>", From: 1}); *v.Found != 2 || len(v.Matches) != 1 || v.Matches[0].Side != "interim" || v.Matches[0].Offset < len(early) {
		t.Errorf("got %+v", v.Matches)
	}
	if data, _, err := raw(t, s, "e1", "interim", 0); string(data) != early+early || err != nil {
		t.Errorf("got %q, %v", data, err)
	}

	// A target that speaks first: nothing was asked, and it is found all the same.
	pause := int64(100)
	banner := server(t, func(c net.Conn) { io.WriteString(c, "220 BANNER"); io.Copy(io.Discard, c) })
	answer, err := s.Sequence(t.Context(), "owner", SequenceRequest{Target: banner, Connections: []ConnectionRequest{{ID: "a", Steps: []StepRequest{{Sleep: &pause}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := search(t, s, SearchRequest{Text: "banner"}); got != "e2" || answer.Connections[0].LeftoverExchange != "e2" {
		t.Errorf("found %q", got)
	}
	for _, r := range []ReadRequest{{ID: "e2", Side: "interim"}, {ID: "e1", Side: "leftover", View: "head"}, {ID: "e1", Side: "leftover", JSON: "a"}, {ID: "s1", Side: "leftover"}} {
		if _, err := s.Read(t.Context(), Owner, r); kindOf(err) != KindInvalid {
			t.Errorf("%+v: got %v", r, err)
		}
	}
}

// server plays a script on each connection.
func server(t *testing.T, script func(net.Conn)) Target {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { defer conn.Close(); script(conn) }()
		}
	}()
	return Target{Scheme: "http", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port}
}

// Every value sent that comes back is reported, whatever carried it and however
// many there are.
func TestReflections(t *testing.T) {
	s := newTest(t)
	page := strings.Repeat("-", answerBudget-2) + "straddle " // starts in the excerpt, ends after it
	query := "/?s=straddle"
	for i := range 25 {
		page += fmt.Sprintf("value%02d ", i)
		query += fmt.Sprintf("&p=value%02d", i)
	}
	l := newLab(t, response("", page+"c%6Fok1e and cook5"))
	a := mustSend(t, s, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\nCookie: x=cook5; y=c%6Fok1e\r\n\r\n")).Exchanges[0]
	if len(a.Reflections) != 2 || a.Reflections[0].Value != "cook5" || a.Reflections[1].Value != "c%6Fok1e" || a.ReflectionsCut != "" {
		t.Errorf("cookies: got %+v", a.Reflections)
	}
	a = mustSend(t, s, rawRequest(l.Target, "GET "+query+" HTTP/1.1\r\nHost: a\r\n\r\n")).Exchanges[0]
	if len(a.Reflections) != maxReflections || a.Reflections[0].Value != "straddle" || a.Reflections[0].Offset != answerBudget-2 || a.Reflections[3].Around != nil {
		t.Errorf("query: got %+v", a.Reflections)
	}
	if a.ReflectionsCut != "6 more values are reflected" {
		t.Errorf("got %q", a.ReflectionsCut)
	}
	if _, cut := reflections(make([]string, maxValues+3), nil, 0, 0); cut != "3 of the values sent were not looked for" {
		t.Errorf("got %q", cut)
	}
}

// The time of an answer counts from the end of the request, and is 0 when it came
// before.
func TestWait(t *testing.T) {
	s := newTest(t)
	body := strings.Repeat("x", 30<<20)
	request := rawRequest(Target{}, fmt.Sprintf("POST / HTTP/1.1\r\nHost: a\r\nContent-Length: %d\r\n\r\n", len(body))+body)
	const pause = 500 * time.Millisecond
	early := server(t, func(c net.Conn) {
		time.Sleep(pause)
		io.WriteString(c, "HTTP/1.1 413 No\r\nContent-Length: 0\r\n\r\n")
		time.Sleep(pause)
		io.Copy(io.Discard, c)
	})
	request.Target = &early
	if wait := mustSend(t, s, request).Exchanges[0].WaitMS; wait == nil || *wait != 0 {
		t.Errorf("an answer during the write: got %v", *wait)
	}
}

// The name checked and recorded is the one that is resolved, and the bytes stay as
// typed. The scope refuses it here, so that the test asks no name server.
func TestUnicodeHost(t *testing.T) {
	s := newTest(t)
	if _, err := s.Configure(t.Context(), "owner", ConfigureRequest{Excluded: &[]string{"BÜCHER.test"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(t.Context(), "owner", SendRequest{URL: "http://bücher.test:1/"}); kindOf(err) != KindNotSent {
		t.Errorf("got %v", err)
	}
	v, err := s.Read(t.Context(), Owner, ReadRequest{ID: "e1"})
	if err != nil {
		t.Fatal(err)
	}
	if dialed := (Target{"http", "bücher.test", 1}).engine().Address(); v.Exchange.Host != "xn--bcher-kva.test" || dialed != v.Exchange.Host+":1" {
		t.Errorf("recorded %s, dialed %s", v.Exchange.Host, dialed)
	}
	if !strings.Contains(shown(v.Request.Head), "Host: bücher.test:1") {
		t.Errorf("got %q", shown(v.Request.Head))
	}
}

// Once the project has changed, nothing says that it has not.
func TestOpenWarns(t *testing.T) {
	s := newTest(t)
	os.Remove(s.lastPath())
	if err := os.Mkdir(s.lastPath(), 0o700); err != nil { // its name cannot be written
		t.Fatal(err)
	}
	p, err := s.Open("other", MustCreate)
	if err != nil || !p.Open || p.Name != "other" || p.Size == 0 || len(p.Warnings) != 1 {
		t.Errorf("got %+v, %v", p, err)
	}
	if c, err := s.Configure(t.Context(), "owner", ConfigureRequest{}); err != nil || c.Project != "other" {
		t.Errorf("got %+v, %v", c, err)
	}
}

// With a full disk, the results of a sequence are said to wait, no other one
// leaves, and the project does not change.
func TestFullDisk(t *testing.T) {
	s := newTest(t)
	noise := make([]byte, 1<<20)
	rand.Read(noise)
	large, small := newLab(t, response("", string(noise))), newLab(t, response("", "ok"))
	get := "GET / HTTP/1.1\r\nHost: a\r\n\r\n"
	mustSend(t, s, rawRequest(small.Target, get))
	s.project.store.LimitSize(60 * 4096)
	_, err := s.Send(t.Context(), "owner", rawRequest(large.Target, get))
	if kindOf(err) != KindInternal || !strings.Contains(err.Error(), "s2 ran") {
		t.Fatalf("got %v", err)
	}
	if v, err := s.Read(t.Context(), Owner, ReadRequest{ID: "s2"}); err != nil || v.Sequence.Outcome != "unwritten" || v.Sequence.Error == "" {
		t.Errorf("got %+v, %v", v, err)
	}
	if r, err := s.Search(t.Context(), Owner, SearchRequest{}); err != nil || len(r.Exchanges) != 1 || strings.Join(r.Unwritten, " ") != "s2" {
		t.Errorf("got %+v, %v", r, err)
	}
	if _, err := s.Send(t.Context(), "owner", rawRequest(small.Target, get)); kindOf(err) != KindInternal || !strings.Contains(err.Error(), "nothing was sent") {
		t.Errorf("got %v", err)
	}
	if n := small.connections.Load(); n != 1 {
		t.Errorf("%d connections were opened", n)
	}
	if _, err := s.Open("other", MayCreate); kindOf(err) != KindInternal || !strings.Contains(err.Error(), "test stays open") {
		t.Errorf("got %v", err)
	}
	s.project.store.LimitSize(0)
	mustSend(t, s, rawRequest(small.Target, get)) // writes what waited first
	if v, err := s.Read(t.Context(), Owner, ReadRequest{ID: "s2"}); err != nil || v.Sequence.Outcome == "unwritten" || len(v.Sequence.Exchanges) != 1 {
		t.Errorf("got %+v, %v", v, err)
	}
	if _, err := s.Open("other", MayCreate); err != nil {
		t.Error(err)
	}
}

func TestNotDetailed(t *testing.T) {
	s, l := newTest(t), newLab(t, strings.Repeat(response("", "ok"), 25))
	r := rawRequest(l.Target, strings.Repeat("GET / HTTP/1.1\r\nHost: a\r\n\r\n", 25))
	r.Responses = 25
	a := mustSend(t, s, r)
	if len(a.Exchanges) != 25 || a.NotDetailed != 5 || a.Exchanges[19].Body == nil || a.Exchanges[20].Body != nil {
		t.Errorf("%d exchanges, %d without detail", len(a.Exchanges), a.NotDetailed)
	}
}

// A secret that nobody read before is shown by its name at once, not refused.
func TestFirstReadOfAJSONSecret(t *testing.T) {
	s := newTest(t)
	l := newLab(t, response("Content-Type: application/json\r\n", `{"csrf":"Zk3v9QpL7xW2mT8r","a":1}`))
	mustSend(t, s, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	mustConfigure(t, s, ConfigureRequest{Identities: []IdentityRequest{{Name: "bob", Hosts: []string{"127.0.0.1"}, Tokens: []string{"csrf=another-value-1"}}}})
	for range 2 {
		r, err := s.Read(t.Context(), agent, ReadRequest{ID: "e1", JSON: "csrf"})
		if err != nil {
			t.Fatal(err)
		}
		if got := shown(r.Value); !strings.Contains(got, "[secret:token.csrf]") {
			t.Errorf("got %s", got)
		}
	}
}
