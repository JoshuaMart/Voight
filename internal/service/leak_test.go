package service

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/internal/store"
)

// packed repeats a line, so that the packed bytes do not have it as it is.
func packed(t *testing.T, line string) string {
	t.Helper()
	out := string(zipped(t, strings.Repeat(line, 40)))
	if strings.Contains(out, line[len(line)-8:]) {
		t.Fatal("the line is there")
	}
	return out
}

// exported returns the file that an actor gets.
func exported(t *testing.T, s *Service, actor string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "copy.db")
	if _, err := s.Export(t.Context(), actor, path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// pushing is a server that sends pieces, each one when the test says so, and
// keeps the connection open.
func pushing(t *testing.T) (Target, chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	pieces := make(chan string, 10)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.Read(make([]byte, 1<<16))
		for piece := range pieces {
			io.WriteString(conn, piece)
		}
	}()
	return Target{Scheme: "http", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port}, pieces
}

// The credentials that a page shows are secrets, even if nobody read the page
// before the export.
func TestExportLearnsFromBodies(t *testing.T) {
	const credentials, late = "YWRtaW46aHVudGVyMjIyMg==", "the-token-in-a-zipped-page"
	for name, answer := range map[string]string{
		"plain":  response("", "X-A: b\nAuthorization: Basic "+credentials+"\n"),
		"zipped": response("Content-Encoding: gzip\r\n", packed(t, "Authorization: Bearer "+late+"\n")),
	} {
		s := newTest(t)
		// What repeats the credentials comes before the page that says what they are.
		first, page := newLab(t, response("", "seen: "+credentials+" "+late)), newLab(t, answer)
		mustSend(t, s, rawRequest(first.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
		mustSend(t, s, rawRequest(page.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
		file := exported(t, s, agent)
		secret := credentials
		if name == "zipped" {
			secret = late
			if strings.Contains(file, packed(t, "Authorization: Bearer "+late+"\n")) {
				t.Errorf("%s: the file has the page", name)
			}
		}
		if strings.Contains(file, secret) {
			t.Errorf("%s: the file has %q", name, secret)
		}
	}
}

// The secrets of a request that waits for its answer are in no exchange yet.
func TestSecretsOfARunningSend(t *testing.T) {
	s := newTest(t)
	const token = "token-of-a-running-send"
	target, pieces := pushing(t)
	done := make(chan error, 1)
	go func() {
		// The header is cut between two sends.
		one, two := "GET / HTTP/1.1\r\nHost: a\r\nAuthorization: Bearer token-of-", "a-running-send\r\n\r\n"
		_, err := s.Sequence(t.Context(), Owner, SequenceRequest{Target: target, Connections: []ConnectionRequest{{ID: "a", Steps: []StepRequest{
			{Send: &SendStep{Text: &one}}, {Send: &SendStep{Text: &two}}, {Read: &ReadStep{Responses: 1}},
		}}}})
		done <- err
	}()
	pieces <- "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nabc"
	waitRecorded(t, s, "abc")
	// Another answer comes first: the export learns from all that it copies.
	page := newLab(t, response("", "last visitor: "+token))
	mustSend(t, s, rawRequest(page.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	v, err := s.Read(t.Context(), agent, ReadRequest{ID: "e1", View: "body"})
	if err != nil || strings.Contains(shown(v.Response.Body), token) {
		t.Errorf("got %+v, %v", v, err)
	}
	file := exported(t, s, agent)
	for _, part := range []string{token, "Bearer token-of-", "a-running-send"} {
		if strings.Contains(file, part) {
			t.Errorf("the file has %q", part)
		}
	}
	pieces <- "defghij"
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// What came after the last response is responses too.
func TestExportOfALeftover(t *testing.T) {
	s := newTest(t)
	const session = "0123456789abcdef"
	page := packed(t, "you are "+session+"\n")
	second := response("Content-Encoding: gzip\r\n", page)
	l := newLab(t, response("", "ok")+response("", "nothing")+second+"HTTP/1.1 200 OK\r\nContent-Length: 99\r\n\r\nyou are 0123456789")
	mustSend(t, s, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\nCookie: session="+session+"\r\n\r\n"))
	if data, _, err := raw(t, s, "e1", "leftover", 0); err != nil || !strings.Contains(string(data), page) {
		t.Fatalf("got %q, %v", data, err)
	}
	if one, err := s.Raw(t.Context(), agent, "e1", "leftover", 0); err != nil || bytes.Contains(one.Data, []byte(page)) || !bytes.Contains(one.Data, []byte("you are [secret:cookie.session]\n")) || !strings.HasSuffix(string(one.Data), "you are [secret:cut]") || one.Note == "" {
		t.Errorf("an agent gets %q, %q, %v", one.Data, one.Note, err)
	}
	file := exported(t, s, agent)
	if strings.Contains(file, page) || strings.Contains(file, "you are 0123") {
		t.Error("the file has the session")
	}
	if !strings.Contains(file, "nothing") || !strings.Contains(file, "Content-Encoding: gzip") {
		t.Error("the file lost more than the session")
	}
}

// The network cuts anywhere, and each piece has its row until the answer ends.
func TestExportWhileAnAnswerArrives(t *testing.T) {
	const session = "0123456789abcdefghij"
	page := packed(t, "you are "+session+"\n")
	for name, test := range map[string]struct{ pieces, gone []string }{
		"cut in the secret": {
			[]string{"HTTP/1.1 200 OK\r\nContent-Length: 999\r\n\r\nstart 0123456789", "abcdefghij end"}, []string{"0123456789", "abcdefghij"},
		},
		"not all there yet": {[]string{"HTTP/1.1 200 OK\r\nContent-Length: 999\r\n\r\nstart ", "end 0123456789"}, []string{"0123456789"}},
		"zipped": {
			[]string{"HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\nContent-Length: 999\r\n\r\n" + page[:12], page[12:]}, []string{page[12:]},
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, address := withProxy(t)
			target, pieces := pushing(t)
			defer close(pieces)
			v := visitThrough(t, address)
			for i, piece := range test.pieces {
				if i == 0 {
					go fmt.Fprintf(v, "GET http://127.0.0.1:%d/ HTTP/1.1\r\nHost: a\r\nCookie: session=%s\r\n\r\n", target.Port, session)
				}
				pieces <- piece
				waitRecorded(t, s, piece[max(0, len(piece)-8):])
			}
			file := exported(t, s, agent)
			whole := exported(t, s, Owner)
			for _, part := range test.gone {
				if strings.Contains(file, part) {
					t.Errorf("the file has %q", part)
				}
				if !strings.Contains(whole, part) {
					t.Errorf("that of the owner has not %q: the test proves nothing", part)
				}
			}
			if !strings.Contains(file, "HTTP/1.1 200 OK") {
				t.Error("the file lost more than the secret")
			}
		})
	}
}

// A cookie that is a JSON document covers several values: none of them is shown
// alone.
func TestCompareInsideASecret(t *testing.T) {
	s := newTest(t)
	document := func(id int, token string) string { return fmt.Sprintf(`{"id":%d,"token":%q}`, id, token) }
	one, two := document(7, "abcdef123456"), document(8, "ghijkl789012")
	for i, prefs := range []string{one, two} {
		l := newLab(t, response("Content-Type: application/json\r\n", fmt.Sprintf(`{"page":%d,"prefs":%s}`, i, prefs)))
		mustSend(t, s, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\nCookie: prefs="+url.QueryEscape(prefs)+"\r\n\r\n"))
	}
	c, err := s.Compare(t.Context(), agent, CompareRequest{ID: "e1", With: "e2"})
	if err != nil {
		t.Fatal(err)
	}
	if got := differences(c.Body); got != "page -0 +1|prefs -[secret:cookie.prefs] +[secret:cookie.prefs#2]" {
		t.Errorf("got %s", got)
	}
	c, err = s.Compare(t.Context(), Owner, CompareRequest{ID: "e1", With: "e2"})
	if err != nil {
		t.Fatal(err)
	}
	if got := differences(c.Body); got != `page -0 +1|prefs.id -7 +8|prefs.token -"abcdef123456" +"ghijkl789012"` {
		t.Errorf("got %s", got)
	}
}

// The start of a secret at the end of a cut body is hidden by a read: neither a
// search nor a comparison may show it.
func TestSecretAtACut(t *testing.T) {
	s := newTest(t)
	const session = "0123456789abcdefghij"
	target, pieces := pushing(t)
	pieces <- "HTTP/1.1 200 OK\r\nContent-Length: 999\r\n\r\nyou are 0123456789"
	close(pieces)
	mustSend(t, s, rawRequest(target, "GET / HTTP/1.1\r\nHost: a\r\nCookie: session="+session+"\r\n\r\n"))
	mustSend(t, s, rawRequest(newLab(t, response("", "you are nobody")).Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	for text, want := range map[string]string{"are 0123456": "", "are 0123457": "", "[secret:cut]": "e1", "you are": "e2 e1"} {
		found, err := s.Search(t.Context(), agent, SearchRequest{Text: text})
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, e := range found.Exchanges {
			ids = append(ids, e.ID)
		}
		if got := strings.Join(ids, " "); got != want {
			t.Errorf("%q: found %q, want %q", text, got, want)
		}
	}
	c, err := s.Compare(t.Context(), agent, CompareRequest{ID: "e1", With: "e2"})
	if err != nil || strings.Contains(differences(c.Body), "0123") {
		t.Errorf("got %+v, %v", c, err)
	}
}

// A secret does not leave for another host because its bytes are compressed, or cut
// between two chunks: that host reads it all the same.
func TestHiddenSecretStaysOnItsHost(t *testing.T) {
	const session = "Zk3v9QpL7xW2mT8r-and-the-rest"
	s, l := newTest(t), newLab(t, response("", "ok"))
	mustSend(t, s, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\nCookie: session="+session+"\r\n\r\n"))
	packed := packed(t, session+"\n")
	mustSend(t, s, rawRequest(l.Target, fmt.Sprintf("POST / HTTP/1.1\r\nHost: a\r\nContent-Encoding: gzip\r\nContent-Length: %d\r\n\r\n%s", len(packed), packed)))
	mustSend(t, s, rawRequest(l.Target, fmt.Sprintf("POST / HTTP/1.1\r\nHost: a\r\nTransfer-Encoding: chunked\r\n\r\n8\r\n%s\r\n%x\r\n%s\r\n0\r\n\r\n", session[:8], len(session)-8, session[8:])))
	mustSend(t, s, rawRequest(l.Target, "POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 4\r\n\r\nnone"))
	other := Target{Scheme: "http", Host: "localhost", Port: l.Port}
	for _, id := range []string{"e2", "e3"} {
		before := l.connections.Load()
		_, err := s.Replay(t.Context(), agent, ReplayRequest{ID: id, Target: &other})
		if err == nil || !strings.Contains(err.Error(), "has secrets of 127.0.0.1") || l.connections.Load() != before {
			t.Errorf("%s: got %v", id, err)
		}
	}
	for id, actor := range map[string]string{"e2": Owner, "e4": agent} {
		if _, err := s.Replay(t.Context(), actor, ReplayRequest{ID: id, Target: &other}); err != nil {
			t.Errorf("%s by %s: got %v", id, actor, err)
		}
	}
}

// An answer that comes while the file is written may bring a new session.
func TestExportHARLearnsMeanwhile(t *testing.T) {
	const session = "Zk3v9QpL7xW2mT8r"
	s := newTest(t)
	var answer *HARExport
	var failure error
	ctx, v, done, err := enter(t.Context(), s, agent, &answer, &failure)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	l := newLab(t, response("Set-Cookie: session="+session+"; Path=/\r\n", "you are "+session))
	mustSend(t, s, rawRequest(l.Target, "POST /login HTTP/1.1\r\nHost: a\r\nX-Key: 1\r\nCookie: before="+session+"-old\r\n\r\n"))
	found, err := v.store.Search(ctx, store.Filter{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	var file strings.Builder
	if err := v.writeHAR(ctx, &file, found, &HARExport{}); err != nil {
		t.Fatal(err)
	}
	if got := file.String(); strings.Contains(got, session) || !strings.Contains(got, "[secret:cookie.session]") {
		t.Errorf("got %s", got)
	}
}

// A connection may close anywhere, in a head or in a packed body too. What is left of a
// secret there is hidden, in the parts of a read, in the raw bytes, and in a copy.
func TestAnswerCutInASecret(t *testing.T) {
	const session = "Zk3v9QpL7xW2mT8r-and-the-rest"
	const half = "Zk3v9QpL7x"
	var zip bytes.Buffer
	w := gzip.NewWriter(&zip)
	io.WriteString(w, "you are "+half)
	w.Flush() // all of it can be read, without the end
	for name, answer := range map[string]string{
		"head":   "HTTP/1.1 200 OK\r\nX-You: " + half,
		"body":   "HTTP/1.1 200 OK\r\nContent-Length: 999\r\n\r\nyou are " + half,
		"chunk":  "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n8\r\nyou are \r\n1d\r\n" + half,
		"packed": "HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\nContent-Length: 999\r\n\r\n" + zip.String(),
	} {
		s := newTest(t)
		target, pieces := pushing(t)
		pieces <- answer
		close(pieces)
		mustSend(t, s, rawRequest(target, "GET / HTTP/1.1\r\nHost: a\r\nCookie: session="+session+"\r\n\r\n"))
		shows := func(data string) bool { return strings.Contains(data, half) || strings.Contains(data, zip.String()) }
		for actor, clear := range map[string]bool{Owner: true, agent: false} {
			v, err := s.Read(t.Context(), actor, ReadRequest{ID: "e1", Side: "response"})
			if err != nil {
				t.Fatal(err)
			}
			read := shown(v.Response.Head)
			if v.Response.Body != nil {
				read += shown(v.Response.Body)
			}
			raw, err := s.Raw(t.Context(), actor, "e1", "response", 0)
			if err != nil {
				t.Fatal(err)
			}
			if shows(read) != clear || strings.Contains(read, "[secret:cut]") == clear {
				t.Errorf("%s: %s reads %q", name, actor, read)
			}
			if shows(string(raw.Data)) != clear || bytes.Contains(raw.Data, []byte("[secret:cut]")) == clear {
				t.Errorf("%s: %s has the bytes %q", name, actor, raw.Data)
			}
			if shows(exported(t, s, actor)) != clear {
				t.Errorf("%s: in the copy of %s: %t, want %t", name, actor, !clear, clear)
			}
		}
	}
}

// The end of a cookie is often an escape, which the cut may split.
func TestAnswerCutInAnEscape(t *testing.T) {
	const session, half = "Zk3v9QpL7xW2mT8=", "Zk3v9QpL7xW2mT8"
	for _, end := range []string{"%", "%3", `\u00`, "&#6"} {
		s := newTest(t)
		target, pieces := pushing(t)
		pieces <- "HTTP/1.1 200 OK\r\nContent-Length: 999\r\n\r\nyou are " + half + end
		close(pieces)
		mustSend(t, s, rawRequest(target, "GET / HTTP/1.1\r\nHost: a\r\nCookie: session="+session+"\r\n\r\n"))
		v, err := s.Read(t.Context(), agent, ReadRequest{ID: "e1", Side: "response"})
		if err != nil {
			t.Fatal(err)
		}
		if got := shown(v.Response.Body); got != "you are [secret:cut]" {
			t.Errorf("%s: got %q", end, got)
		}
		if strings.Contains(exported(t, s, agent), half) {
			t.Errorf("%s: the copy has the session", end)
		}
	}
}

// The offset of a notice is one of the bytes that its reader gets.
func TestNoticesFollowTheMask(t *testing.T) {
	s, l := newTest(t), newLab(t, response("", "ok"))
	mustSend(t, s, rawRequest(l.Target, "GET / HTTP/1.1\r\nCookie: session=0123456789abcdef0123456789abcdef\r\nHost : a\r\n\r\n"))
	for _, actor := range []string{Owner, agent} {
		v, err := s.Read(t.Context(), actor, ReadRequest{ID: "e1", Side: "request"})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := s.Raw(t.Context(), actor, "e1", "request", 0)
		if err != nil {
			t.Fatal(err)
		}
		if n := v.Request.Notices; len(n) == 0 || int(n[0].Offset) > len(raw.Data) || !bytes.HasPrefix(raw.Data[n[0].Offset:], []byte(" : a")) && !bytes.HasPrefix(raw.Data[n[0].Offset:], []byte("Host : a")) {
			t.Errorf("%s: got %+v in %q", actor, n, raw.Data)
		}
	}
}

// Once an identity declares a header, its values are secrets for anybody, in what was
// read before too.
func TestDeclaredHeaderHidesWhatWasRead(t *testing.T) {
	s := newTest(t)
	const of, other = "Zk3v9QpL7xW2mT8r", "Pq8sD4fG1hJ6kL0z"
	l := newLab(t, response("", "the key of the other one is "+other))
	mustSend(t, s, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\nX-Key: "+other+"\r\n\r\n"))
	mustSend(t, s, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\nX-Key: "+of+"\r\n\r\n"))
	page := func() string {
		t.Helper()
		v, err := s.Read(t.Context(), agent, ReadRequest{ID: "e1", View: "body"})
		if err != nil {
			t.Fatal(err)
		}
		return shown(v.Response.Body)
	}
	if got := page(); !strings.Contains(got, other) {
		t.Fatalf("got %q", got)
	}
	mustConfigure(t, s, ConfigureRequest{Identities: []IdentityRequest{{Name: "bob", From: "e2", Take: []string{"header.X-Key"}}}})
	if got := page(); got != "the key of the other one is [secret:header.x-key]" {
		t.Errorf("got %q", got)
	}
}

// An agent may read an exchange before its answer: the session that comes with it is one
// all the same.
func TestSessionOfALateAnswer(t *testing.T) {
	const session = "Zk3v9QpL7xW2mT8r"
	s, address := withProxy(t)
	target, pieces := pushing(t)
	v := visitThrough(t, address)
	fmt.Fprintf(v, "GET http://127.0.0.1:%d/login HTTP/1.1\r\nHost: a\r\n\r\n", target.Port)
	for start := time.Now(); ; time.Sleep(time.Millisecond) {
		found, err := s.Search(t.Context(), agent, SearchRequest{})
		if err != nil || time.Since(start) > 20*time.Second {
			t.Fatalf("the request is not there: %v", err)
		}
		if len(found.Exchanges) == 1 {
			break
		}
	}
	answer := response("Set-Cookie: session="+session+"\r\n", "ok")
	pieces <- answer
	v.ask("", answer)
	mustSend(t, s, rawRequest(newLab(t, response("", "you are "+session)).Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	page, err := s.Read(t.Context(), agent, ReadRequest{ID: "e2", View: "body"})
	if err != nil {
		t.Fatal(err)
	}
	if got := shown(page.Response.Body); got != "you are [secret:cookie.session]" {
		t.Errorf("got %q", got)
	}
}

// A long redirection is cut in an answer, and a secret there is hidden before.
func TestRedirectionCutInASecret(t *testing.T) {
	const session = "Zk3v9QpL7xW2mT8r-and-the-rest"
	s, l := newTest(t), newLab(t, response("Location: /"+strings.Repeat("a", maxLocation-11)+session+"\r\n", "ok"))
	for actor, clear := range map[string]bool{Owner: true, agent: false} {
		sent, err := s.Send(t.Context(), actor, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\nCookie: session="+session+"\r\n\r\n"))
		if err != nil {
			t.Fatal(err)
		}
		if got := sent.Exchanges[0].Location; strings.Contains(got, session[:10]) != clear || !strings.Contains(got, "more bytes") {
			t.Errorf("%s: got %q", actor, got)
		}
	}
}
