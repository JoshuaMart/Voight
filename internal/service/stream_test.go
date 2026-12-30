package service

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/edit"
)

// A streamLab is a target in HTTP/2 that keeps the listing of each request.
type streamLab struct {
	Target
	mu       sync.Mutex
	received []string
}

func (l *streamLab) last() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.received) == 0 {
		return ""
	}
	return l.received[len(l.received)-1]
}

func newStreamLab(t *testing.T, answer func(st *engine.Stream, request string)) *streamLab {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	l := &streamLab{Target: Target{Scheme: "http", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port}}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				s := engine.NewSession(conn, engine.SessionOptions{})
				defer s.Close()
				for {
					st, err := s.Accept()
					if err != nil {
						return
					}
					go func() {
						head, err := st.ReadHead()
						if err != nil {
							return
						}
						body, _ := io.ReadAll(st)
						request := string(engine.List(head.Fields, st.Trailers(), body))
						l.mu.Lock()
						l.received = append(l.received, request)
						l.mu.Unlock()
						answer(st, request)
					}()
				}
			}()
		}
	}()
	return l
}

func pairs(all ...string) (fields []engine.Field) {
	for i := 0; i < len(all); i += 2 {
		fields = append(fields, engine.Field{Name: all[i], Value: all[i+1]})
	}
	return fields
}

// say answers with a body and headers.
func say(body string, headers ...string) func(*engine.Stream, string) {
	return func(st *engine.Stream, _ string) {
		st.WriteHead(append(pairs(":status", "200"), pairs(headers...)...), false)
		io.WriteString(st, body)
		st.End(nil)
	}
}

func (l *streamLab) request(listing string) SendRequest {
	r := rawRequest(l.Target, listing)
	r.Protocol = engine.ProtocolHTTP2
	return r
}

func TestSendInHTTP2(t *testing.T) {
	s, l := newTest(t), newStreamLab(t, say("hello", "content-type", "text/plain", "x-a", "b"))
	configure(t, s, ConfigureRequest{Headers: &[]string{}})
	body := NewBytes([]byte("a=1"))
	answer := mustSend(t, s, SendRequest{
		URL: fmt.Sprintf("http://127.0.0.1:%d/a?b=1", l.Port), Protocol: "h2",
		Headers: []Field{{"X-Up", "1"}, {"Host", "other.test"}}, Body: &body,
	})
	want := "HTTP/2\n:method: POST\n:scheme: http\n:authority: other.test\n:path: /a?b=1\nx-up: 1\ncontent-length: 3\n\na=1"
	if l.last() != want {
		t.Errorf("the target received\n%s", l.last())
	}
	e := answer.Exchanges[0]
	if e.Protocol != "h2" || e.Stream != 1 || e.Status != 200 || e.Method != "POST" || e.Path != "/a?b=1" || shown(e.Body) != "hello" || len(e.RequestNotices)+len(e.ResponseNotices) > 0 {
		t.Errorf("got %+v", e)
	}
	mustSend(t, s, rawRequest(newLab(t, response("", "hello")).Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	for protocol, ids := range map[string]string{"h2": "e1", "http/1.1": "e2", "": "e2 e1"} {
		if got := search(t, s, SearchRequest{Protocol: protocol, Text: "hello"}); got != ids {
			t.Errorf("%q: found %s", protocol, got)
		}
	}
	for side, want := range map[string]string{"request": want, "response": "HTTP/2\n:status: 200\ncontent-type: text/plain\nx-a: b\n\nhello"} {
		got, err := s.Raw(t.Context(), Owner, "e1", side, 0)
		if err != nil || string(got.Data) != want || got.Note != noteListing {
			t.Errorf("%s: got %+v, %v", side, got, err)
		}
	}
	// What is not a listing is refused before anything leaves.
	for _, wrong := range []string{"GET / HTTP/1.1\r\n\r\n", "HTTP/2\nnothing\n\n", ""} {
		if _, err := s.Send(t.Context(), Owner, l.request(wrong)); kindOf(err) != KindInvalid {
			t.Errorf("%q: got %v", wrong, err)
		}
	}
	if _, err := s.Send(t.Context(), Owner, rawRequest(l.Target, want)); kindOf(err) != KindInvalid {
		t.Errorf("a listing goes in HTTP/1.1: %v", err)
	}
	bad := l.request(want)
	bad.Protocol = "h3"
	if _, err := s.Send(t.Context(), Owner, bad); kindOf(err) != KindInvalid {
		t.Errorf("got %v", err)
	}
}

func TestReplayInHTTP2(t *testing.T) {
	s, l := newTest(t), newStreamLab(t, say("hello"))
	listing := "HTTP/2\n:path: /a\n:method: POST\n:scheme: http\n:authority: a\nx-inject: a\\r\\nb: c\ncontent-length: 9\nHTTP/2 trailers\nx-sum: 1\n\nabc"
	mustSend(t, s, l.request(listing))
	set := func(part, name, value string) edit.Edit {
		return edit.Edit{Op: "set", Part: part, Name: name, Value: []byte(`"` + value + `"`)}
	}
	replay := func(r ReplayRequest) *Replay {
		t.Helper()
		r.ID = "e1"
		answer, err := s.Replay(t.Context(), Owner, r)
		if err != nil {
			t.Fatal(err)
		}
		return answer
	}
	// The original goes as it was, with its wrong length.
	if replay(ReplayRequest{}); l.last() != listing {
		t.Errorf("got\n%s", l.last())
	}
	if replay(ReplayRequest{Edits: []edit.Edit{set("path", "", "/b")}}); l.last() != strings.Replace(listing, "/a", "/b", 1) {
		t.Errorf("got\n%s", l.last())
	}
	// The other version says what it changes, and stays the version of its replays.
	old := newLab(t, response("", "hello"))
	answer := replay(ReplayRequest{Protocol: "http/1.1", Target: &old.Target})
	if old.bytes() != "POST /a HTTP/1.1\r\nHost: a\r\nx-inject: a\r\nb: c\r\ncontent-length: 9\r\n\r\nabc" || len(answer.Lost) != 2 {
		t.Errorf("got %q, %v", old.bytes(), answer.Lost)
	}
	if e := answer.Exchanges[0]; e.Protocol != "" || e.Base != "e1" {
		t.Errorf("got %+v", e)
	}
	r, err := s.Replay(t.Context(), Owner, ReplayRequest{ID: answer.Exchanges[0].ID, Protocol: "h2", Target: &l.Target})
	if kindOf(err) != KindInvalid || !strings.Contains(err.Error(), "where the body ends") {
		t.Errorf("a body shorter than its length: got %+v, %v", r, err)
	}
	mustSend(t, s, rawRequest(old.Target, "GET /c HTTP/1.1\r\nHost: b\r\nConnection: close\r\n\r\n"))
	last := search(t, s, SearchRequest{Path: "/c"})
	r, err = s.Replay(t.Context(), Owner, ReplayRequest{ID: last, Protocol: "h2", Target: &l.Target})
	if err != nil || l.last() != "HTTP/2\n:method: GET\n:scheme: http\n:authority: b\n:path: /c\n\n" || fmt.Sprint(r.Lost) != "[{Connection HTTP/2 forbids this header: it is left out}]" {
		t.Errorf("got\n%s\n%+v, %v", l.last(), r, err)
	}
	// A length counts the value of a secret, whatever the version that it leaves in.
	mustSend(t, s, rawRequest(old.Target, "POST /d HTTP/1.1\r\nHost: b\r\nCookie: s=0123456789\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 3\r\n\r\na=1"))
	last = search(t, s, SearchRequest{Path: "/d"})
	named := []edit.Edit{{Op: "set", Part: "form", Name: "a", Value: []byte(`"{{` + last + `.cookie.s}}"`)}}
	if _, err := s.Replay(t.Context(), agent, ReplayRequest{ID: last, Protocol: "h2", Target: &l.Target, Edits: named}); err != nil || !strings.HasSuffix(l.last(), "content-length: 12\n\na=0123456789") {
		t.Errorf("got\n%s\n%v", l.last(), err)
	}
	last, _, _ = strings.Cut(search(t, s, SearchRequest{Path: "/d"}), " ")
	named = []edit.Edit{{Op: "set", Part: "form", Name: "a", Value: []byte(`"{{` + last + `.cookie.s}}x"`)}}
	if _, err := s.Replay(t.Context(), agent, ReplayRequest{ID: last, Protocol: "http/1.1", Target: &old.Target, Edits: named}); err != nil || !strings.HasSuffix(old.bytes(), "content-length: 13\r\n\r\na=0123456789x") {
		t.Errorf("got\n%s\n%v", old.bytes(), err)
	}
	if r.Comparison == nil || !r.Comparison.SameBody || len(r.Comparison.Headers) != 1 { // content-length
		t.Errorf("got %+v", r.Comparison)
	}
}

// A sequence as an agent writes it.
func TestSequenceInHTTP2(t *testing.T) {
	s := newTest(t)
	l := newStreamLab(t, say("ok"))
	document := fmt.Sprintf(`{"target":{"scheme":"http","host":"127.0.0.1","port":%d},"connections":[{"id":"a","protocol":"h2","steps":[
	  {"request":{"path":"/pay","headers":[{"name":"X-A","value":"1"}],"body":{"text":"a=1"},"times":20,"hold":true}},
	  {"request":{"raw":{"text":"HTTP/2\n:method: GET\n:path: /raw\nBad Name: x\n\n"}}},
	  {"release":{"settle_ms":10}},
	  {"read":{"responses":21}},
	  {"frames":[{"type":"HEADERS","flags":["END_HEADERS","END_STREAM"],"stream":99,"headers":[{"name":":method","value":"GET"},{"name":":path","value":"/frames"}]},{"type":"0x42","length":1,"payload":{"base64":"/w=="}}]},
	  {"read":{"responses":1}}
	]}]}`, l.Port)
	var r SequenceRequest
	if err := json.Unmarshal([]byte(document), &r, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	answer, err := s.Sequence(t.Context(), Owner, r)
	if err != nil {
		t.Fatal(err)
	}
	if len(answer.Exchanges) != 22 || answer.Exchanges[21].Path != "/frames" || answer.Exchanges[20].Path != "/raw" {
		t.Fatalf("got %d exchanges, %+v", len(answer.Exchanges), answer)
	}
	for _, e := range answer.Exchanges {
		if e.Status != 200 {
			t.Errorf("got %+v", e.Exchange)
		}
	}
	steps := answer.Connections[0].Steps
	if release := steps[21]; release.Kind != "release" || release.Released != 20 || release.Packets != 1 || release.Bytes != 200 {
		t.Errorf("got %+v", release)
	}
	if steps[0].Stream != 1 || !steps[0].Hold || len(steps[23].Frames) != 2 {
		t.Errorf("got %+v and %+v", steps[0], steps[23])
	}
	for _, wrong := range []string{
		`{"request":{"path":"/","raw":{"text":"HTTP/2\n\n"}}}`, `{"request":{"times":-1}}`, `{"request":{"times":100000}}`, `{"request":{"raw":{"text":"GET /"}}}`,
		`{"frames":[{"type":"NOPE"}]}`, `{"frames":[{"type":"DATA","flags":["NOPE"]}]}`, `{"frames":[{"type":"DATA","length":99999999}]}`,
		`{"release":false}`, `{"request":{}, "sleep":1}`,
	} {
		var step StepRequest
		if err := json.Unmarshal([]byte(wrong), &step, json.RejectUnknownMembers(true)); err != nil {
			continue
		}
		if _, err := step.build(l.Target); err == nil {
			t.Errorf("%s is accepted", wrong)
		}
	}
	for text, want := range map[string]engine.Step{
		`{"release":true}`: engine.Release{}, `{"release":{"settle_ms":0}}`: engine.Release{Settle: -1}, // 0 is the default of the engine
		`{"request":{"raw":"HTTP/2\n:path: /\n\na","hold":true,"ignore_window":true}}`: engine.Submit{Fields: pairs(":path", "/"), Body: []byte("a"), Hold: true, IgnoreWindow: true},
	} {
		var step StepRequest
		if err := json.Unmarshal([]byte(text), &step, json.RejectUnknownMembers(true)); err != nil {
			t.Fatal(err)
		}
		if got, err := step.build(l.Target); err != nil || !reflect.DeepEqual(got, []engine.Step{want}) {
			t.Errorf("%s: got %+v, %v", text, got, err)
		}
	}
	// Nor do several steps make more than one can.
	flood := SequenceRequest{Target: l.Target, Connections: []ConnectionRequest{{ID: "a", Protocol: "h2", Steps: []StepRequest{{Request: &RequestStep{Times: maxSteps}}, {Request: &RequestStep{Times: 2}}}}}}
	if _, err := s.Sequence(t.Context(), Owner, flood); kindOf(err) != KindInvalid {
		t.Errorf("got %v", err)
	}
	// A step of HTTP/2 needs a connection that speaks it.
	r.Connections[0].Protocol = ""
	if _, err := s.Sequence(t.Context(), Owner, r); kindOf(err) != KindInvalid {
		t.Errorf("got %v", err)
	}
}

// What a caller names twice leaves twice: it is the test.
func TestRepeatedFieldsInHTTP2(t *testing.T) {
	s, l := newTest(t), newStreamLab(t, say("ok"))
	configure(t, s, ConfigureRequest{Headers: &[]string{}})
	start := "HTTP/2\n:method: GET\n:scheme: http\n"
	own := fmt.Sprintf("127.0.0.1:%d", l.Port)
	for name, test := range map[string]struct {
		headers []Field
		want    string
	}{
		"both":              {[]Field{{":authority", "a"}, {"Host", "b"}}, ":authority: a\n:path: /\nhost: b\n"},
		"both, host first":  {[]Field{{"Host", "b"}, {":authority", "a"}}, ":authority: a\n:path: /\nhost: b\n"},
		"two hosts":         {[]Field{{"Host", "a"}, {"Host", "b"}}, ":authority: a\n:path: /\nhost: b\n"},
		"two paths":         {[]Field{{":path", "/a"}, {":path", "/b"}, {"X", "1"}}, ":authority: " + own + "\n:path: /a\n:path: /b\nx: 1\n"},
		"a path after":      {[]Field{{":path", "/a"}, {"x", "1"}, {":path", "/b"}}, ":authority: " + own + "\n:path: /a\nx: 1\n:path: /b\n"},
		"unknown, repeated": {[]Field{{":protocol", "a"}, {":protocol", "b"}}, ":authority: " + own + "\n:path: /\n:protocol: a\n:protocol: b\n"},
	} {
		t.Run(name, func(t *testing.T) {
			mustSend(t, s, SendRequest{URL: "http://" + own + "/", Protocol: "h2", Headers: test.headers})
			if l.last() != start+test.want+"\n" {
				t.Errorf("a send gave the target\n%s", l.last())
			}
			if _, err := s.Sequence(t.Context(), Owner, SequenceRequest{Target: l.Target, Connections: []ConnectionRequest{{ID: "a", Protocol: "h2", Steps: []StepRequest{
				{Request: &RequestStep{Headers: test.headers}}, {Read: &ReadStep{Responses: 1}},
			}}}}); err != nil || l.last() != start+test.want+"\n" {
				t.Errorf("a sequence gave the target\n%s%v", l.last(), err)
			}
		})
	}
}

// The length that Voight writes counts the value of a secret. One that the caller
// gives stays.
func TestLengthOfSecretsInHTTP2(t *testing.T) {
	const secret = "tok-0123456789-abcdefghij-0123456789"
	s, l := newTest(t), newStreamLab(t, say("ok"))
	mustSend(t, s, l.request("HTTP/2\n:method: GET\n:scheme: http\n:authority: a\n:path: /\ncookie: csrf="+secret+"\n\n"))
	body := NewBytes([]byte("csrf={{e1.cookie.csrf}}"))
	raw := NewBytes([]byte("HTTP/2\n:method: POST\n:path: /raw\ncontent-length: 23\n\ncsrf={{e1.cookie.csrf}}"))
	chunked := []Field{{"transfer-encoding", "chunked"}}
	if _, err := s.Sequence(t.Context(), agent, SequenceRequest{Target: l.Target, Connections: []ConnectionRequest{{ID: "a", Protocol: "h2", Steps: []StepRequest{
		{Request: &RequestStep{Path: "/race", Body: &body, Times: 3, Hold: true}},
		{Request: &RequestStep{Path: "/te", Body: &body, Headers: chunked}},
		{Request: &RequestStep{Path: "/given", Body: &body, Headers: []Field{{"Content-Length", "23"}}}},
		{Request: &RequestStep{Raw: &raw}},
		{Release: &ReleaseStep{}}, {Read: &ReadStep{Responses: 6}},
	}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(t.Context(), agent, SendRequest{URL: fmt.Sprintf("http://127.0.0.1:%d/te", l.Port), Protocol: "h2", Body: &body, Headers: chunked}); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, request := range l.received[1:] {
		head, got, _ := strings.Cut(request, "\n\n")
		if got != "csrf="+secret {
			t.Errorf("the target received the body %q", got)
		}
		_, path, _ := strings.Cut(head, ":path: ")
		path, _, _ = strings.Cut(path, "\n")
		_, length, _ := strings.Cut(head, "content-length: ")
		counts[path+" "+length]++
	}
	if want := fmt.Sprint(map[string]int{"/race 41": 3, "/te 41": 2, "/given 23": 1, "/raw 23": 1}); fmt.Sprint(counts) != want {
		t.Errorf("got %v and not %s", counts, want)
	}
}

// The secrets of HTTP/2 are hidden wherever they are cut, and an agent uses them by
// their name.
func TestSecretsInHTTP2(t *testing.T) {
	const session, token, fresh = `se\ss"ion-0123456789`, "tok-abcdefghij", "new-9876543210"
	s := newTest(t)
	l := newStreamLab(t, func(st *engine.Stream, request string) {
		say("you are "+session+" and "+token+" then "+fresh, "set-cookie", "fresh="+fresh+"; Path=/", "x-echo", session)(st, request)
	})
	request := fmt.Sprintf("HTTP/2\n:method: GET\n:scheme: http\n:authority: a\n:path: /\ncookie: theme=dark-mode-on\ncookie: session=%s\nauthorization: Bearer %s\n\n", strings.ReplaceAll(session, `\`, `\\`), token)
	mustSend(t, s, l.request(request))
	hidden := func(what, text string) {
		t.Helper()
		for _, secret := range []string{session, strings.ReplaceAll(session, `\`, `\\`), "ion-0123456789", token, fresh, "dark-mode-on"} {
			if strings.Contains(text, secret) {
				t.Errorf("%s has %q:\n%s", what, secret, text)
			}
		}
	}
	all := func(what string, answer any, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", what, err)
		}
		out, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		hidden(what, string(out))
		var text strings.Builder // what is in base64 too
		var walk func(any)
		walk = func(v any) {
			switch v := v.(type) {
			case map[string]any:
				for _, x := range v {
					walk(x)
				}
			case []any:
				for _, x := range v {
					walk(x)
				}
			case string:
				text.WriteString(v + "\n")
			}
		}
		var tree any
		json.Unmarshal(out, &tree)
		walk(tree)
		hidden(what, text.String())
	}
	read, err := s.Read(t.Context(), agent, ReadRequest{ID: "e1"})
	all("the read", read, err)
	for _, side := range []string{"request", "response"} {
		got, err := s.Raw(t.Context(), agent, "e1", side, 0)
		if hidden("the raw "+side, string(got.Data)); err != nil || !strings.Contains(got.Note, "HTTP/2") || !strings.Contains(got.Note, "masked") {
			t.Errorf("got %+v, %v", got, err)
		}
	}

	// By name: each crumb, all of them, and in raw frames.
	replayed, err := s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", Edits: []edit.Edit{{Op: "set", Part: "header", Name: "authorization", Value: []byte(`"{{e1.cookie.session}}"`)}}})
	all("the replay", replayed, err)
	if want := strings.Replace(request, "Bearer "+token, strings.ReplaceAll(session, `\`, `\\`), 1); l.last() != want {
		t.Errorf("the target received\n%s", l.last())
	}
	sent, err := s.Send(t.Context(), agent, SendRequest{
		URL: fmt.Sprintf("http://127.0.0.1:%d/", l.Port), Protocol: "h2", Body: new(NewBytes([]byte("x={{e1.set-cookie.fresh}}"))),
		Headers: []Field{{"cookie", "{{e1.cookie}}"}},
	})
	all("the send", sent, err)
	if got := l.last(); !strings.Contains(got, `cookie: theme=dark-mode-on; session=se\\ss`) || !strings.HasSuffix(got, "content-length: 16\n\nx="+fresh) {
		t.Errorf("the target received\n%s", got)
	}
	frames := SequenceRequest{Target: l.Target, Connections: []ConnectionRequest{{ID: "a", Protocol: "h2", Steps: []StepRequest{
		{Request: &RequestStep{Path: "/{{e1.authorization}}", Hold: true}}, {Release: &ReleaseStep{}},
		{Frames: []FrameStep{
			{Type: "HEADERS", Flags: []string{"END_HEADERS"}, Stream: 3, Headers: []Field{{":method", "POST"}, {":path", "/"}, {"cookie", "{{e1.cookie.session}}"}}},
			{Type: "DATA", Flags: []string{"END_STREAM"}, Stream: 3, Payload: new(NewBytes([]byte("{{e1.authorization}}")))},
		}},
		{Read: &ReadStep{Responses: 2}},
	}}}}
	played, err := s.Sequence(t.Context(), agent, frames)
	all("the sequence", played, err)
	l.mu.Lock()
	got := strings.Join(l.received[len(l.received)-2:], "\n")
	l.mu.Unlock()
	if !strings.Contains(got, "\n\nBearer "+token) || !strings.Contains(got, ":path: /Bearer "+token) {
		t.Errorf("the target received\n%s", got)
	}
	compared, err := s.Compare(t.Context(), agent, CompareRequest{ID: "e1", With: "e2"})
	all("the comparison", compared, err)
	for _, text := range []string{"ion-0123456789", token, "dark-mode"} {
		if found, err := s.Search(t.Context(), agent, SearchRequest{Text: text}); err != nil || len(found.Exchanges) > 0 {
			t.Errorf("%q is found by an agent: %v", text, err)
		}
	}
	// Nor does a copy have them, in any form.
	path := filepath.Join(t.TempDir(), "all.har")
	lost, err := s.ExportHAR(t.Context(), agent, HARRequest{File: path})
	all("the answer to the export", lost, err)
	har, err := os.ReadFile(path)
	if hidden("the HAR", string(har)); err != nil || !strings.Contains(string(har), `"httpVersion": "HTTP/2"`) && !strings.Contains(string(har), `"httpVersion":"HTTP/2"`) {
		t.Errorf("got %s, %v", har, err)
	}
	hidden("the copy", exported(t, s, agent))
	if !strings.Contains(exported(t, s, Owner), token) {
		t.Error("the copy of the owner lacks the token: the test proves nothing")
	}
	// A name goes to the host of its exchange only.
	other := newStreamLab(t, say("no"))
	elsewhere := SendRequest{URL: fmt.Sprintf("http://localhost:%d/", other.Port), Protocol: "h2", Headers: []Field{{"x", "{{e1.cookie}}"}}}
	if _, err := s.Send(t.Context(), agent, elsewhere); kindOf(err) != KindInvalid || other.last() != "" {
		t.Errorf("got %v, and %q", err, other.last())
	}
}

// A request that waits for its answer, and one whose end is held, have secrets
// before any exchange does.
func TestSecretsOfARunningStream(t *testing.T) {
	const token, held = "token-of-a-running-stream", "token-of-a-held-stream"
	s, answers := newTest(t), make(chan struct{})
	seen := make(chan struct{}, 2)
	l := newStreamLab(t, func(st *engine.Stream, request string) {
		seen <- struct{}{}
		<-answers
		say("ok")(st, request)
	})
	done := make(chan error, 1)
	go func() {
		step := func(value string, hold bool) StepRequest {
			return StepRequest{Request: &RequestStep{Headers: []Field{{"authorization", "Bearer " + value}}, Hold: hold}}
		}
		_, err := s.Sequence(t.Context(), Owner, SequenceRequest{Target: l.Target, Connections: []ConnectionRequest{{ID: "a", Protocol: "h2", Steps: []StepRequest{
			step(held, true), step(token, false), {Read: &ReadStep{Responses: 1}}, {Release: &ReleaseStep{}}, {Read: &ReadStep{Responses: 1}},
		}}}})
		done <- err
	}()
	<-seen
	file, whole := exported(t, s, agent), exported(t, s, Owner)
	page := newLab(t, response("", "last visitors: "+token+" "+held))
	mustSend(t, s, rawRequest(page.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	v, err := s.Read(t.Context(), agent, ReadRequest{ID: "e1", View: "body"})
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{token, held} {
		if strings.Contains(file, secret) || strings.Contains(shown(v.Response.Body), secret) {
			t.Errorf("%q is there", secret)
		}
		if !strings.Contains(whole, secret) {
			t.Errorf("the copy of the owner lacks %q: the test proves nothing", secret)
		}
	}
	close(answers)
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// A secret that the frames cut, on its way through the proxy, leaves in no copy.
func TestExportWhileAStreamArrives(t *testing.T) {
	const session, token = "0123456789abcdefghij", "tok-klmnopqrstuv"
	s, address := withProxy(t)
	next := make(chan struct{})
	l := newStreamLab(t, func(st *engine.Stream, request string) {
		st.WriteHead(pairs(":status", "200"), false)
		io.WriteString(st, "start 0123456789")
		<-next
		io.WriteString(st, "abcdefghij end")
		<-next
		st.End(nil)
	})
	v := visitThrough(t, address)
	v.ask(fmt.Sprintf("CONNECT 127.0.0.1:%d HTTP/1.1\r\n\r\n", l.Port), "HTTP/1.1 200 Connection established\r\n\r\n")
	browser := engine.NewSession(v.Conn, engine.SessionOptions{Client: true})
	defer browser.Close()
	st, err := browser.Open(nil, pairs(":method", "POST", ":scheme", "http", ":authority", "a", ":path", "/", "cookie", "theme=dark", "cookie", "session="+session, "authorization", "Bearer "+token), true)
	if err != nil {
		t.Fatal(err)
	}
	check := func(when string, parts ...string) {
		t.Helper()
		file, whole := exported(t, s, agent), exported(t, s, Owner)
		for _, part := range append(parts, session, token) {
			if strings.Contains(file, part) {
				t.Errorf("%s: the file has %q", when, part)
			}
		}
		for _, part := range append(parts, token) {
			if !strings.Contains(whole, part) {
				t.Errorf("%s: that of the owner has not %q: the test proves nothing", when, part)
			}
		}
	}
	waitRecorded(t, s, "start 0123456789")
	check("one piece", "0123456789")
	next <- struct{}{}
	waitRecorded(t, s, "abcdefghij end")
	check("two pieces", "0123456789", "abcdefghij")
	next <- struct{}{}
	st.ReadHead()
	if body, err := io.ReadAll(st); err != nil || string(body) != "start "+session+" end" {
		t.Errorf("got %q, %v", body, err)
	}
	read, err := s.Read(t.Context(), agent, ReadRequest{ID: "e1"})
	if err != nil || shown(read.Response.Body) != "start [secret:cookie.session] end" || read.Exchange.Protocol != "h2" {
		t.Errorf("got %+v, %v", read, err)
	}
	check("whole")
}
