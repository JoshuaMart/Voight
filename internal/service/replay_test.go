package service

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/JoshuaMart/voight/internal/compare"
	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/proxy"
)

const agent = AgentPrefix + "test"

// A script is a server that answers the request of each connection, once its head
// is whole, with what a function says.
type script struct {
	Target
	mu       sync.Mutex
	received []string
}

func newScript(t *testing.T, answer func(request string) string) *script {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	l := &script{Target: Target{Scheme: "http", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port}}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				buf, n := make([]byte, 1<<16), 0
				for !strings.Contains(string(buf[:n]), "\n\r\n") && !strings.Contains(string(buf[:n]), "\n\n") {
					more, err := conn.Read(buf[n:])
					if err != nil {
						return
					}
					n += more
				}
				l.mu.Lock()
				l.received = append(l.received, string(buf[:n]))
				l.mu.Unlock()
				io.WriteString(conn, answer(string(buf[:n])))
				io.Copy(io.Discard, conn)
			}()
		}
	}()
	return l
}

func (l *script) last() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.received[len(l.received)-1]
}

func (l *script) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.received)
}

func edits(t *testing.T, text string) []edit.Edit {
	t.Helper()
	var all []edit.Edit
	if err := json.Unmarshal([]byte("["+text+"]"), &all, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	return all
}

func differences(all []compare.Difference) string {
	var out []string
	for _, d := range all {
		line := d.Where
		if d.Before != nil {
			line += " -" + *d.Before
		}
		if d.After != nil {
			line += " +" + *d.After
		}
		out = append(out, line)
	}
	return strings.Join(out, "|")
}

// accounts answers with the document of the number asked, a time that changes,
// and the session that asked.
func accounts(t *testing.T) *script {
	calls := 0
	var mu sync.Mutex
	return newScript(t, func(request string) string {
		mu.Lock()
		defer mu.Unlock()
		calls++
		id := request[strings.Index(request, "id=")+3:][:1]
		return response(fmt.Sprintf("Content-Type: application/json\r\nX-Call: %d\r\n", calls),
			fmt.Sprintf(`{"id":%s,"at":%d,"owner":"user %s","filler":"%s"}`, id, calls, id, strings.Repeat("f", 2000)))
	})
}

func TestReplay(t *testing.T) {
	s, l := newTest(t), accounts(t)
	const request = "GET /doc?x=%41&id=1 HTTP/1.1\r\nhOsT: a\r\nCookie: session=0123456789abcdef; b=1\r\nX-Odd :  y \r\n\r\n"
	mustSend(t, s, rawRequest(l.Target, request))
	r, err := s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", Edits: edits(t, `{"op":"set","part":"query","name":"id","value":"2"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(request, "id=1", "id=2", 1); l.last() != want {
		t.Errorf("sent %q, want %q", l.last(), want)
	}
	e := r.Exchanges[0]
	if e.ID != "e2" || e.Base != "e1" || e.Actor != agent || differences(r.Comparison.Headers) != "x-call -1 +2" ||
		differences(r.Comparison.Body) != `id -1 +2|at -1 +2|owner -"user 1" +"user 2"` {
		t.Errorf("got %+v, %s, %s", e.Exchange, differences(r.Comparison.Headers), differences(r.Comparison.Body))
	}

	// What changes by itself is left out, and says so.
	r, err = s.Replay(t.Context(), agent, ReplayRequest{ID: "e2", Noise: true, Edits: edits(t, `{"op":"set","part":"query","name":"id","value":"3"}`)})
	if err != nil {
		t.Fatal(err)
	}
	c := r.Comparison
	if differences(c.Headers)+differences(c.Body) != `id -2 +3|owner -"user 2" +"user 3"` || fmt.Sprint(c.Noise) != "[header x-call at]" || c.NoiseFrom != "e3" || r.Exchanges[0].ID != "e4" {
		t.Errorf("got %+v", c)
	}
	if again := read(t, s, "e3").Exchange; again.Base != "e2" || again.Actor != agent {
		t.Errorf("the second send of the original: got %+v", again)
	}
	// The chain goes back to the original.
	if v := read(t, s, "e4"); len(v.Chain) != 2 || v.Chain[0].ID != "e2" || v.Chain[1].ID != "e1" {
		t.Errorf("got %+v", v.Chain)
	}
	// Two exchanges, one page at a time.
	full, err := s.Compare(t.Context(), agent, CompareRequest{ID: "e1", With: "e4"})
	if err != nil || full.Count != 4 || differences(full.Headers) != "x-call -1 +4" {
		t.Errorf("got %+v, %v", full, err)
	}
	if rest, err := s.Compare(t.Context(), agent, CompareRequest{ID: "e1", With: "e4", From: 3}); err != nil || differences(rest.Headers)+differences(rest.Body) != `owner -"user 1" +"user 3"` {
		t.Errorf("got %+v, %v", rest, err)
	}
	// The same answer is not shown again.
	same := newLab(t, response("", strings.Repeat("same ", 100)))
	mustSend(t, s, rawRequest(same.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	if r, err = s.Replay(t.Context(), Owner, ReplayRequest{ID: "e5"}); err != nil || !r.Comparison.SameBody || r.Exchanges[0].Body != nil {
		t.Errorf("got %+v, %v", r, err)
	}
}

// A replay that is refused sends nothing at all, and one that fails once the original left
// says so.
func TestNoiseOfAReplayThatFails(t *testing.T) {
	s, l := newTest(t), newLab(t, response("", "hello"))
	mustSend(t, s, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	nobody := Target{Scheme: "http", Host: "127.0.0.1", Port: closed.Addr().(*net.TCPAddr).Port}
	closed.Close()
	_, err = s.Replay(t.Context(), Owner, ReplayRequest{ID: "e1", Noise: true, Target: &nobody})
	if kindOf(err) != KindNotSent || !strings.Contains(err.Error(), "e2") {
		t.Errorf("got %v", err)
	}
	if _, err := s.Configure(t.Context(), Owner, ConfigureRequest{Allowed: &[]string{"127.0.0.1"}}); err != nil {
		t.Fatal(err)
	}
	before := l.connections.Load()
	_, err = s.Replay(t.Context(), Owner, ReplayRequest{ID: "e1", Noise: true, Target: &Target{Scheme: "http", Host: "elsewhere.test", Port: 80}})
	if kindOf(err) != KindNotSent || l.connections.Load() != before || strings.Contains(err.Error(), "original") {
		t.Errorf("got %v, and %d connections", err, l.connections.Load()-before)
	}
}

// A long comparison is read in parts, against the second send that the first part
// made.
func TestCompareReadsOnWithNoise(t *testing.T) {
	s := newTest(t)
	calls := 0
	l := newScript(t, func(request string) string {
		calls++
		var b strings.Builder
		for i := range 400 {
			fmt.Fprintf(&b, "line %d of %.4s\nat %d\n", i, request[5:], calls)
		}
		return response("Content-Type: text/plain\r\n", b.String())
	})
	for _, path := range []string{"/one1", "/two2"} {
		mustSend(t, s, rawRequest(l.Target, "GET "+path+" HTTP/1.1\r\nHost: a\r\n\r\n"))
	}
	seen := map[string]bool{}
	r := CompareRequest{ID: "e1", With: "e2", Noise: true}
	for {
		c, err := s.Compare(t.Context(), agent, r)
		if err != nil || c.Count != 400 || c.NoiseFrom != "e3" || len(c.Body) == 0 {
			t.Fatalf("got %+v, %v", c, err)
		}
		for _, d := range c.Body {
			if seen[d.Where] || !strings.Contains(*d.After, "two2") {
				t.Errorf("got %s: %s", d.Where, *d.After)
			}
			seen[d.Where] = true
		}
		if r = (CompareRequest{ID: "e1", With: "e2", NoiseFrom: "e3", From: c.From + len(c.Body)}); r.From == c.Count {
			break
		}
	}
	if len(seen) != 400 || l.count() != 3 {
		t.Errorf("%d differences, %d requests", len(seen), l.count())
	}
	for _, r := range []CompareRequest{{ID: "e1", With: "e2", Noise: true, NoiseFrom: "e3"}, {ID: "e1", With: "e2", NoiseFrom: "s1"}, {ID: "e1", With: "e2", NoiseFrom: "e9"}} {
		if _, err := s.Compare(t.Context(), agent, r); err == nil {
			t.Errorf("%+v is accepted", r)
		}
	}
}

func read(t *testing.T, s *Service, id string) *Reading {
	t.Helper()
	v, err := s.Read(t.Context(), Owner, ReadRequest{ID: id})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// The excerpt is the part that changed, with what comes just before.
func TestReplayShowsTheChange(t *testing.T) {
	s := newTest(t)
	l := newScript(t, func(request string) string {
		word := "first"
		if strings.Contains(request, "changed") {
			word = "SECOND"
		}
		return response("Content-Type: text/plain\r\n", strings.Repeat("line of text\n", 500)+word+strings.Repeat("\nline of text", 500))
	})
	mustSend(t, s, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	r, err := s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", Edits: edits(t, `{"op":"set","part":"path","value":"/changed"}`)})
	if err != nil {
		t.Fatal(err)
	}
	body := r.Exchanges[0].Body
	if body.From == 0 || !strings.Contains(shown(body), "line of text\nSECOND") || differences(r.Comparison.Body) != "line 501 -first +SECOND" {
		t.Errorf("got %+v, %s", body, differences(r.Comparison.Body))
	}
}

func TestReplayRaw(t *testing.T) {
	s, l := newTest(t), newLab(t, response("", "ok"))
	mustSend(t, s, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	const odd = "POST / HTTP/1.1\nContent-Length: 3\nTransfer-Encoding : chunked\n\n0\n\nX"
	raw := NewBytes([]byte(odd))
	if _, err := s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", Raw: &raw}); err != nil || !strings.HasSuffix(l.bytes(), odd) {
		t.Errorf("got %q, %v", l.bytes(), err)
	}
	if got := search(t, s, SearchRequest{}); got != "e3 e2 e1" || read(t, s, "e2").Exchange.Base != "e1" {
		t.Errorf("got %s", got)
	}
}

// What cannot be done sends nothing, and says why.
func TestReplayErrors(t *testing.T) {
	s, l := newTest(t), accounts(t)
	mustSend(t, s, rawRequest(l.Target, "POST /doc?id=1&id=2 HTTP/1.1\r\nHost: a\r\nCookie: session=0123456789abcdef\r\nContent-Type: application/json\r\nContent-Length: 7\r\n\r\n{\"a\":1 "))
	other := &Target{Scheme: "http", Host: "localhost", Port: l.Port}
	raw := NewBytes([]byte("x"))
	cookie := func(value string) []edit.Edit {
		return edits(t, `{"op":"set","part":"cookie","name":"session","value":"`+value+`"}`)
	}
	for name, test := range map[string]struct {
		request ReplayRequest
		want    string
	}{
		"ambiguous":        {ReplayRequest{ID: "e1", Edits: edits(t, `{"op":"set","part":"query","name":"id","value":"3"}`)}, `not sent: edit 1: 2 parameters are named "id"; give index 0 or 1, or all`},
		"body":             {ReplayRequest{ID: "e1", Edits: edits(t, `{"op":"convert","to":"form"}`)}, "not sent: edit 1: the body is not JSON at offset"},
		"both":             {ReplayRequest{ID: "e1", Raw: &raw, Edits: cookie("a")}, "not both"},
		"unknown":          {ReplayRequest{ID: "e9"}, "e9 does not exist"},
		"sequence":         {ReplayRequest{ID: "s1"}, "a sequence"},
		"another host":     {ReplayRequest{ID: "e1", Target: other}, "not sent: the request has secrets of 127.0.0.1"},
		"label":            {ReplayRequest{ID: "e1", Edits: cookie("[secret:cookie.session]")}, "stands for a value that you cannot read"},
		"no exchange":      {ReplayRequest{ID: "e1", Edits: cookie("{{bob.cookie}}")}, "not sent: {{bob.cookie}}: no identity is named \"bob\""},
		"no such one":      {ReplayRequest{ID: "e1", Edits: cookie("{{e7.cookie}}")}, "e7 does not exist"},
		"no cookie":        {ReplayRequest{ID: "e1", Edits: cookie("{{e1.cookie.nope}}")}, `there are ["session"]`},
		"no header":        {ReplayRequest{ID: "e1", Edits: cookie("{{e1.authorization}}")}, "e1 has no header authorization"},
		"secret elsewhere": {ReplayRequest{ID: "e1", Target: other, Edits: cookie("{{e1.cookie.session}}")}, "it belongs to 127.0.0.1, and this goes to localhost"},
	} {
		_, err := s.Replay(t.Context(), agent, test.request)
		if err == nil || !strings.Contains(err.Error(), test.want) || kindOf(err) != KindInvalid && kindOf(err) != KindNotFound {
			t.Errorf("%s: got %v, want %q", name, err, test.want)
		}
	}
	// Nor does the error of an edit confirm a guess.
	guess := func(text string) string {
		_, err := s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", Edits: edits(t, `{"op":"set","part":"header","name":"cookie","find":"`+text+`","value":"x"}`)})
		return strings.ReplaceAll(fmt.Sprint(err), text, "")
	}
	if right, wrong := guess("0123456"), guess("0123457"); right != wrong || !strings.Contains(right, "is not in") {
		t.Errorf("got %q and %q", right, wrong)
	}
	if l.count() != 1 {
		t.Errorf("%d requests were sent", l.count())
	}
	// Nothing keeps the owner from it, nor an agent once the secrets are out.
	if _, err := s.Replay(t.Context(), Owner, ReplayRequest{ID: "e1", Target: other}); err != nil {
		t.Error(err)
	}
	if _, err := s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", Target: other, Edits: edits(t, `{"op":"remove","part":"header","name":"cookie"}`)}); err != nil {
		t.Error(err)
	}
}

// The value takes the place of its name, and the name stays in the record.
func TestPlaceholders(t *testing.T) {
	s := newTest(t)
	l := newScript(t, func(request string) string {
		return response("Set-Cookie: session=new-session-value; Path=/\r\nSet-Cookie: other=1\r\n", "ok")
	})
	const login = "GET /login HTTP/1.1\r\nHost: a\r\nCookie: session=0123456789abcdef; b=1\r\nAuthorization: Bearer the-long-token\r\n\r\n"
	mustSend(t, s, rawRequest(l.Target, login))
	for name, want := range map[string]string{
		"{{e1.cookie}}": "session=0123456789abcdef; b=1", "{{e1.cookie.session}}": "0123456789abcdef", "{{e1.cookie.b}}": "1",
		"{{e1.set-cookie}}": "session=new-session-value; other=1", "{{e1.set-cookie.session}}": "new-session-value",
		"{{e1.authorization}}": "Bearer the-long-token",
		// The rest goes as it is.
		"{{7*7}} {{user.name}} {{ e1.cookie }} {{e1.cookies}} ${{e1}}": "{{7*7}} {{user.name}} {{ e1.cookie }} {{e1.cookies}} ${{e1}}",
	} {
		request := "GET / HTTP/1.1\r\nHost: a\r\nX: " + name + "\r\n\r\n"
		answer, err := s.Send(t.Context(), agent, rawRequest(l.Target, request))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Replace(request, name, want, 1); l.last() != got {
			t.Errorf("%s: sent %q, want %q", name, l.last(), got)
		}
		id := answer.Exchanges[0].ID
		if names := read(t, s, id).Secrets; name != want && (len(names) != 1 || names[0] != name) || name == want && names != nil {
			t.Errorf("%s: got %q", name, names)
		}
	}

	// A raw length counts the name, and the answer says so. A written one follows.
	body := NewBytes([]byte("t={{e1.cookie.session}}"))
	raw, err := s.Send(t.Context(), agent, rawRequest(l.Target, "POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 23\r\n\r\nt={{e1.cookie.session}}"))
	if err != nil {
		t.Fatal(err)
	}
	if a := raw.Exchanges[0]; !strings.HasSuffix(l.last(), "Length: 23\r\n\r\nt=0123456789abcdef") || a.RequestBodySize != 18 || len(a.RequestNotices) != 1 || a.RequestNotices[0].Kind != "length-mismatch" {
		t.Errorf("got %+v, sent %q", a, l.last())
	}
	if _, err := s.Send(t.Context(), agent, SendRequest{URL: fmt.Sprintf("http://127.0.0.1:%d/", l.Port), Body: &body}); err != nil || !strings.HasSuffix(l.last(), "Content-Length: 18\r\n\r\nt=0123456789abcdef") {
		t.Errorf("sent %q, %v", l.last(), err)
	}
	sent := raw.Exchanges[0].ID
	if _, err := s.Replay(t.Context(), agent, ReplayRequest{ID: sent, Edits: edits(t, `{"op":"set","part":"header","name":"Content-Length","value":"18"},{"op":"set","part":"form","name":"t","value":"{{e1.authorization}}&"}`)}); err != nil || !strings.HasSuffix(l.last(), "Content-Length: 18\r\n\r\nt=Bearer%20the-long-token%26") {
		t.Errorf("sent %q, %v", l.last(), err)
	}
	if _, err := s.Replay(t.Context(), agent, ReplayRequest{ID: "e1", Edits: edits(t, `{"op":"set","part":"method","value":"PUT"},{"op":"set","part":"body","value":"{{e1.set-cookie.session}}"}`)}); err != nil || !strings.HasSuffix(l.last(), "Content-Length: 17\r\n\r\nnew-session-value") {
		t.Errorf("sent %q, %v", l.last(), err)
	}
	// Literal sends the braces.
	literal := rawRequest(l.Target, "GET /{{e9.cookie}}[secret:cookie.a] HTTP/1.1\r\nHost: a\r\n\r\n")
	literal.Literal = true
	if _, err := s.Send(t.Context(), agent, literal); err != nil || !strings.HasPrefix(l.last(), "GET /{{e9.cookie}}[secret:cookie.a] ") {
		t.Errorf("sent %q, %v", l.last(), err)
	}

	// The places where a send is cut follow.
	text := "GET / HTTP/1.1\r\nCookie: {{e1.cookie}}\r\n\r\n"
	sequence := func(split ...int) SequenceRequest {
		return SequenceRequest{Target: l.Target, Connections: []ConnectionRequest{{ID: "a", Steps: []StepRequest{
			{Send: &SendStep{Text: &text, Split: split}}, {Read: &ReadStep{Responses: 1}},
		}}}}
	}
	if _, err := s.Sequence(t.Context(), agent, sequence(30)); kindOf(err) != KindInvalid {
		t.Errorf("got %v", err)
	}
	answer, err := s.Sequence(t.Context(), agent, sequence(16, len(text)-2))
	if err != nil || answer.Connections[0].Steps[0].Writes != 3 {
		t.Errorf("got %+v, %v", answer, err)
	}
	if v := read(t, s, answer.Exchanges[0].ID); v.Request.Size != int64(len(text)-len("{{e1.cookie}}")+len("session=0123456789abcdef; b=1")) {
		t.Errorf("got %+v", v.Request)
	}
}

// The bytes recorded were sent once as they are: only what the caller gives has
// names of secrets.
func TestReplayOfNames(t *testing.T) {
	s, l := newTest(t), newLab(t, response("", "ok"))
	const payload = "{{e1.cookie}}[secret:cookie.a]"
	const request = "POST /" + payload + " HTTP/1.1\r\nHost: a\r\nCookie: session=0123456789abcdef\r\nContent-Length: 38\r\n\r\na=" + payload + "&b=1&c"
	literal := rawRequest(l.Target, request)
	literal.Literal = true
	mustSend(t, s, literal)
	replay := func(r ReplayRequest, want string) {
		t.Helper()
		r.ID = "e1"
		before := len(l.bytes())
		answer, err := s.Replay(t.Context(), agent, r)
		if err != nil {
			t.Fatal(err)
		}
		if got := l.bytes()[before:]; got != want {
			t.Errorf("sent %q, want %q", got, want)
		}
		if n := answer.Exchanges[0].RequestNotices; n != nil {
			t.Errorf("got %+v", n)
		}
	}
	replay(ReplayRequest{}, request)
	replay(ReplayRequest{Edits: edits(t, `{"op":"set","part":"form","name":"b","value":"2"}`)}, strings.Replace(request, "b=1", "b=2", 1))
	replay(ReplayRequest{Edits: edits(t, `{"op":"set","part":"form","name":"b","value":"{{e1.cookie.session}}"}`)},
		strings.NewReplacer("b=1", "b=0123456789abcdef", "38", "53").Replace(request))
	// The second send of the original has none either.
	replay(ReplayRequest{Noise: true}, request+request)
	// A name given is one, in raw bytes too.
	raw := NewBytes([]byte("GET /{{e1.cookie.session}} HTTP/1.1\r\nHost: a\r\n\r\n"))
	replay(ReplayRequest{Raw: &raw}, "GET /0123456789abcdef HTTP/1.1\r\nHost: a\r\n\r\n")
}

// What was not kept whole cannot be sent again: half of it would be another test.
func TestReplayOfWhatIsMissing(t *testing.T) {
	s, l := newTest(t), newLab(t, response("", "ok"))
	mustSend(t, s, rawRequest(l.Target, "POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 11534336\r\n\r\n"+strings.Repeat("x", 11<<20)))
	banner := server(t, func(c net.Conn) {
		io.WriteString(c, "HTTP/1.1 408 Late\r\nContent-Length: 0\r\n\r\n")
		io.Copy(io.Discard, c)
	})
	if _, err := s.Sequence(t.Context(), Owner, SequenceRequest{Target: banner, Connections: []ConnectionRequest{{ID: "a", Steps: []StepRequest{{Read: &ReadStep{Responses: 1, TimeoutMS: 5000}}}}}}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"e1": "of the request were kept: send raw bytes", "e2": "e2 has no request to replay"} {
		for _, noise := range []bool{false, true} {
			if _, err := s.Replay(t.Context(), Owner, ReplayRequest{ID: id, Noise: noise}); kindOf(err) != KindInvalid || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: got %v, want %q", id, err, want)
			}
		}
	}
	if got := search(t, s, SearchRequest{}); got != "e2 e1" {
		t.Errorf("something was sent: %s", got)
	}
}

// Noise explains a value that changes, not one that is gone, and the answer says when it
// explains nothing.
func TestNoiseExplainsNothing(t *testing.T) {
	s := newTest(t)
	answers := []string{
		response("X-Token: 1\r\nContent-Type: application/json\r\n", `{"a":1}`),
		response("X-Token: 2\r\nContent-Type: application/json\r\n", `{"a":1}`),
		response("Content-Type: application/json\r\n", `{"a":2}`),
		"", // the second send of the original gets no answer
		response("Content-Type: text/plain\r\n", "try again later"),
	}
	at := 0
	l := newScript(t, func(string) string { at++; return answers[at-1] })
	for range 3 {
		mustSend(t, s, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	}
	for range 2 {
		r := rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n")
		r.TimeoutMS = 50
		mustSend(t, s, r)
	}
	for from, want := range map[string]struct{ differences, why string }{
		"e2": {"x-token -1|a -1 +2", ""},
		"e4": {"x-token -1|a -1 +2", "the second send of the original has no response"},
		"e5": {"a -1 +2", "the body of the second send is not of the same kind"},
	} {
		c, err := s.Compare(t.Context(), Owner, CompareRequest{ID: "e1", With: "e3", NoiseFrom: from})
		if err != nil {
			t.Fatal(err)
		}
		if got := differences(append(c.Headers, c.Body...)); got != want.differences || !strings.HasPrefix(c.NoNoise, want.why) || (c.NoNoise == "") != (want.why == "") {
			t.Errorf("%s: got %s, %q, noise %q", from, got, c.NoNoise, c.Noise)
		}
	}
	// Without an answer, there is nothing to compare.
	for _, r := range []CompareRequest{{ID: "e1", With: "e4"}, {ID: "e4", With: "e1"}, {ID: "e1", With: "e3", From: -1}} {
		if c, err := s.Compare(t.Context(), Owner, r); kindOf(err) != KindInvalid {
			t.Errorf("%+v: got %+v, %v", r, c, err)
		}
	}
	if _, err := s.Compare(t.Context(), Owner, CompareRequest{ID: "e1", With: "e9"}); kindOf(err) != KindNotFound {
		t.Errorf("got %v", err)
	}
}

// A secret has one label, wherever it was seen, and another one has another.
func TestLabelsOfRules(t *testing.T) {
	s, l := newTest(t), newLab(t, response("", "ok"))
	if _, err := s.Configure(t.Context(), Owner, ConfigureRequest{AddRules: []proxy.Rule{
		{On: "request", Part: "header", Action: "add", Name: "Authorization", With: "Bearer first-long-token"},
		{On: "request", Part: "header", Action: "replace", Name: "Authorization", Find: "second-long-token", With: "x"},
	}}); err != nil {
		t.Fatal(err)
	}
	mustSend(t, s, rawRequest(l.Target, "GET / HTTP/1.1\r\nAuthorization: Bearer second-long-token\r\nX: first-long-token\r\n\r\n"))
	r, err := s.Configure(t.Context(), agent, ConfigureRequest{})
	if err != nil || r.Rules[0].With != "Bearer [secret:authorization]" || r.Rules[1].Find != "[secret:authorization#2]" {
		t.Errorf("got %+v, %v", r, err)
	}
	data, err := s.Raw(t.Context(), agent, "e1", "request", 0)
	if err != nil || string(data.Data) != "GET / HTTP/1.1\r\nAuthorization: Bearer [secret:authorization#2]\r\nX: [secret:authorization]\r\n\r\n" {
		t.Errorf("got %q, %v", data.Data, err)
	}
}

// A redirection is shown, and not followed.
func TestRedirection(t *testing.T) {
	s := newTest(t)
	l := newLab(t, "HTTP/1.1 302 Found\r\nLocation: /next?sid=0123456789abcdef\r\nSet-Cookie: sid=0123456789abcdef; Path=/\r\nSet-Cookie: lang=fr\r\nContent-Length: 0\r\n\r\n")
	for actor, want := range map[string]string{Owner: "/next?sid=0123456789abcdef", agent: "/next?sid=[secret:cookie.sid]"} {
		r, err := s.Send(t.Context(), actor, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
		if err != nil {
			t.Fatal(err)
		}
		if a := r.Exchanges[0]; a.Location != want || strings.Join(a.SetCookies, " ") != "sid lang" || a.Status != 302 {
			t.Errorf("%s: got %q, %q", actor, a.Location, a.SetCookies)
		}
	}
	if got := strings.Count(l.bytes(), "GET "); got != 2 {
		t.Errorf("%d requests", got)
	}
}
