package service

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// served serves a body, and gives the request for it.
func served(t *testing.T, headers map[string]string, body []byte) SendRequest {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for name, value := range headers {
			w.Header().Set(name, value)
		}
		w.Write(body)
	}))
	t.Cleanup(server.Close)
	return SendRequest{URL: server.URL + "/"}
}

func shownMatches(v *Reading) (all []string) {
	for _, m := range v.Matches {
		around, _ := m.Around.Data()
		all = append(all, fmt.Sprintf("%d+%d %s", m.Offset, m.Same, around))
	}
	return all
}

func TestGrep(t *testing.T) {
	s := newTest(t)
	var body strings.Builder
	for i := range 30 {
		fmt.Fprintf(&body, "<a href=/API/v%d/x>", i)
	}
	body.WriteString(strings.Repeat("<i>same</i>", 40))
	mustSend(t, s, served(t, nil, []byte(body.String())))
	read := func(r ReadRequest) *Reading {
		t.Helper()
		r.ID, r.Side = "e1", "response"
		v, err := s.Read(t.Context(), Owner, r)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	// A pattern, whatever its case, with the context asked for. The next ones follow.
	first := read(ReadRequest{Grep: `/api/v\d+`, Regexp: true, Length: 2})
	if got := shownMatches(first); *first.Found != 30 || len(got) != maxMatches || got[1] != "26+0 f=/API/v1/x" || first.Next != maxMatches {
		t.Errorf("found %d, next %d, %q", *first.Found, first.Next, got)
	}
	rest := read(ReadRequest{Grep: `/api/v\d+`, Regexp: true, Length: 2, From: first.Next})
	if got := shownMatches(rest); len(got) != 10 || !strings.HasSuffix(got[0], "f=/API/v20/x") || rest.Next != 0 {
		t.Errorf("next %d, %q", rest.Next, got)
	}

	// The places alike are given once, and count.
	same := read(ReadRequest{Grep: "same", Length: 3})
	if got := shownMatches(same); *same.Found != 40 || len(got) != 1 || !strings.HasSuffix(got[0], "+39 <i>same</i") {
		t.Errorf("found %d, %q", *same.Found, got)
	}
	// Without a pattern, its characters are a text.
	if v := read(ReadRequest{Grep: `v\d`}); *v.Found != 0 {
		t.Errorf("found %d", *v.Found)
	}
	// An empty match is none, a long one is cut, and large contexts stop before the limit.
	if v := read(ReadRequest{Grep: "z*", Regexp: true}); *v.Found != 0 {
		t.Errorf("found %d", *v.Found)
	}
	if v := read(ReadRequest{Grep: "<.*>", Regexp: true, Length: 1}); *v.Found != 1 || len(shownMatches(v)[0]) > maxMatched+10 {
		t.Errorf("found %d, %q", *v.Found, shownMatches(v))
	}
	if v := read(ReadRequest{Grep: "/api/", Length: 700}); len(v.Matches) != 1 || v.Matches[0].Here+v.Matches[0].Same != 29 || v.Next != 0 {
		t.Errorf("%d shown, next %d", len(v.Matches), v.Next)
	}
	mustSend(t, s, served(t, nil, []byte(strings.Repeat("/api/"+strings.Repeat("0123456789", 200), 30))))
	if v, err := s.Read(t.Context(), Owner, ReadRequest{ID: "e2", Side: "response", Grep: "/api/0", Length: 900}); err != nil || *v.Found != 30 || len(v.Matches) != 2 || v.Matches[1].Same != 28 {
		t.Errorf("got %+v, %v", v, err)
	}
	if v, err := s.Read(t.Context(), Owner, ReadRequest{ID: "e2", Side: "response", Grep: "0123456789012", Length: 1500}); err != nil || len(v.Matches) >= maxMatches || v.Next == 0 {
		t.Errorf("got %d, %v", len(v.Matches), err)
	}
}

// A pattern reads what the agent sees: it cannot guess a secret.
func TestGrepPatternOnSecrets(t *testing.T) {
	s := newTest(t)
	mustSend(t, s, served(t, map[string]string{"Set-Cookie": "session=s3cr3t-value-123"}, []byte("you are s3cr3t-value-123")))
	for actor, want := range map[string]int{Owner: 2, agent: 0} {
		v, err := s.Read(t.Context(), actor, ReadRequest{ID: "e1", Grep: "s3cr3t-[a-z]+", Regexp: true})
		if err != nil || *v.Found != want {
			t.Errorf("%s: got %+v, %v", actor, v, err)
		}
	}
}

// The body to save is whole, without its compression, and without the secrets for an agent.
func TestBody(t *testing.T) {
	s := newTest(t)
	text := strings.Repeat("0123456789", 5000) + " s3cr3t-value-123"
	var packed bytes.Buffer
	w := gzip.NewWriter(&packed)
	w.Write([]byte(text))
	w.Close()
	mustSend(t, s, served(t, map[string]string{"Content-Encoding": "gzip", "Set-Cookie": "session=s3cr3t-value-123"}, packed.Bytes()))
	got, err := s.Body(t.Context(), Owner, "e1", "")
	if err != nil || string(got.Data) != text || got.Note != "" || got.Cut {
		t.Errorf("got %d bytes, %q, %v", len(got.Data), got.Note, err)
	}
	got, err = s.Body(t.Context(), agent, "e1", "response")
	if err != nil || bytes.Contains(got.Data, []byte("s3cr3t")) || !bytes.HasPrefix(got.Data, []byte(text[:50000])) || got.Note == "" {
		t.Errorf("got %d bytes, %q, %v", len(got.Data), got.Note, err)
	}
	if got, err = s.Body(t.Context(), Owner, "e1", "request"); err != nil || len(got.Data) != 0 {
		t.Errorf("got %q, %v", got.Data, err)
	}
	if _, err = s.Body(t.Context(), Owner, "e1", "leftover"); kindOf(err) != KindInvalid {
		t.Errorf("got %v", err)
	}
	if _, err = s.Body(t.Context(), Owner, "e9", ""); kindOf(err) != KindNotFound {
		t.Errorf("got %v", err)
	}
}

// A send says what serves the target. A replay leaves that to its comparison.
func TestTellingHeaders(t *testing.T) {
	s := newTest(t)
	sent := mustSend(t, s, served(t, map[string]string{
		"Server": "nginx/1.2", "X-Powered-By": "PHP/8.2", "X-Other": "a", "Content-Security-Policy": strings.Repeat("a", 500),
	}, []byte("ok")))
	want := []string{"Server: nginx/1.2", "X-Powered-By: PHP/8.2", "Content-Security-Policy: (500 bytes)"}
	if got := sent.Exchanges[0].Headers; !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
	if got := mustReplay(t, s, ReplayRequest{ID: "e1"}).Exchanges[0].Headers; got != nil {
		t.Errorf("got %q", got)
	}
}

// A target that takes the connection and says nothing holds a send for its timeout, and not
// for the time that a write may take.
func TestTimeoutBoundsTheOpening(t *testing.T) {
	s := newTest(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	start := time.Now()
	_, err = s.Send(t.Context(), Owner, SendRequest{URL: "https://" + listener.Addr().String() + "/", TimeoutMS: 50})
	if took := time.Since(start); kindOf(err) != KindNotSent || took < minOpening || took > 10*time.Second {
		t.Errorf("got %v after %s", err, took)
	}
}

func TestAlsoTried(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv6loopback, Port: 1}, Err: errors.New("refused")}
	for _, test := range []struct {
		tried []string
		want  string
	}{
		{nil, "dial tcp [::1]:1: refused"},
		{[]string{"[::1]:1"}, "dial tcp [::1]:1: refused"},
		{[]string{"[::1]:1", "127.0.0.1:1"}, "dial tcp [::1]:1: refused (also tried 127.0.0.1:1)"},
		{[]string{"[::1]:1", "a", "b", "c", "d", "e", "f"}, "dial tcp [::1]:1: refused (also tried a, b, c, d, 2 more)"},
	} {
		err := alsoTried(refused, test.tried)
		if err.Error() != test.want || !errors.Is(err, refused) {
			t.Errorf("got %q", err)
		}
	}
}
