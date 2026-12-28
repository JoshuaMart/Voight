package service

import (
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newSmall is a server that answers any unknown path with one page, as many sites do.
func newSmall(t *testing.T) string {
	t.Helper()
	n := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.Header().Set("Date", fmt.Sprintf("Mon, 28 Dec 2026 10:00:%02d GMT", n))
		switch r.URL.Path {
		case "/empty":
		case "/short":
			io.WriteString(w, "[]")
		case "/lost":
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, strings.Repeat("not here ", 30))
		case "/zip":
			w.Header().Set("Content-Encoding", "gzip")
			z := gzip.NewWriter(w)
			io.WriteString(z, strings.Repeat("a", 5000))
			z.Close()
		case "/json":
			io.WriteString(w, `{"user":{"id":1,"name":"alice","name":"again"},"none":{}}`)
		default:
			io.WriteString(w, "<html>"+strings.Repeat("the application ", 20)+"</html>")
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// A page that comes for another path too is said, since a file that answers 200 looks like
// a finding. Neither an error, nor a short answer, nor the same path is.
func TestSamePage(t *testing.T) {
	s := newTest(t)
	url := newSmall(t)
	twin := func(path string) string {
		a := mustSend(t, s, SendRequest{URL: url + path}).Exchanges[0]
		if a.Twin == nil {
			return ""
		}
		return a.Twin.ID + " " + a.Twin.Path
	}
	for _, test := range []struct{ path, want string }{
		{"/a?x=1", ""}, {"/a?x=2", ""}, {"/.git/HEAD", "e1 /a?x=1"}, {"/lost", ""}, {"/short", ""}, {"/b", "e1 /a?x=1"},
	} {
		if got := twin(test.path); got != test.want {
			t.Errorf("%s: got %q, not %q", test.path, got, test.want)
		}
	}
	other := newSmall(t)
	if a := mustSend(t, s, SendRequest{URL: other + "/c"}).Exchanges[0]; a.Twin != nil {
		t.Errorf("another server: got %+v", a.Twin)
	}
	r := mustReplay(t, s, ReplayRequest{ID: "e1", Edits: edits(t, `{"op":"set","part":"path","value":"/d"}`)})
	if r.Exchanges[0].Twin == nil {
		t.Errorf("a replay to another path: got %+v", r.Exchanges[0])
	}
}

// An empty body is said, and what a body took on the network when it is not its size.
func TestSizesOfABody(t *testing.T) {
	s := newTest(t)
	url := newSmall(t)
	if a := mustSend(t, s, SendRequest{URL: url + "/empty"}).Exchanges[0]; !a.Empty || a.Body != nil {
		t.Errorf("got %+v", a)
	}
	if a := mustSend(t, s, SendRequest{URL: url + "/empty", Method: "HEAD"}).Exchanges[0]; a.Empty {
		t.Error("a HEAD has no body to be empty")
	}
	if a := mustSend(t, s, SendRequest{URL: url + "/zip"}).Exchanges[0]; a.Empty || a.Body.Size != 5000 || a.Body.Wire == 0 || a.Body.Wire != a.ResponseSize {
		t.Errorf("got %+v, %+v", a, a.Body)
	}
	if a := mustSend(t, s, SendRequest{URL: url + "/short"}).Exchanges[0]; a.Body.Wire != 0 {
		t.Errorf("got %+v", a.Body)
	}
	for _, r := range []ReadRequest{{ID: "e1"}, {ID: "e1", View: "body"}} {
		if v, err := s.Read(t.Context(), agent, r); err != nil || !v.Response.Empty {
			t.Errorf("%+v: got %+v, %v", r, v, err)
		}
	}
	if v, err := s.Read(t.Context(), agent, ReadRequest{ID: "e1", View: "head"}); err != nil || v.Response.Empty {
		t.Errorf("got %+v, %v", v, err)
	}
}

// The clock of the server is no difference between two answers, and a name that is not in
// an object comes with those that are.
func TestNoNoise(t *testing.T) {
	s := newTest(t)
	url := newSmall(t)
	mustSend(t, s, SendRequest{URL: url + "/json"})
	if r := mustReplay(t, s, ReplayRequest{ID: "e1"}); !r.Comparison.SameBody || r.Comparison.Count != 0 {
		t.Errorf("got %+v", r.Comparison)
	}
	for path, want := range map[string]string{
		"user.role": `no field named "role", after "user": there are "id", "name"`,
		"none.a":    `no field named "a", after "none": the object is empty`,
	} {
		if _, err := s.Read(t.Context(), agent, ReadRequest{ID: "e1", JSON: path}); err == nil || err.Error() != want {
			t.Errorf("%s: got %v", path, err)
		}
	}
	if isTime([]string{"yesterday"}) || isTime(nil) || !isTime([]string{"Mon, 28 Dec 2026 10:00:00 GMT"}) {
		t.Error("a date is not what HTTP writes")
	}
}

// The names that an object has are given without those of a secret.
func TestNamesWithoutSecrets(t *testing.T) {
	s := newTest(t)
	const prefs = `{"hiddenname":"abcdef123456"}`
	l := newLab(t, response("", `{"page":1,"prefs":`+prefs+`}`))
	mustSend(t, s, rawRequest(l.Target, "GET / HTTP/1.1\r\nHost: a\r\nCookie: session="+prefs+"\r\n\r\n"))
	for path, want := range map[string]string{"nope": `"page", "prefs"`, "prefs.nope": "it has 1, not shown"} {
		_, err := s.Read(t.Context(), agent, ReadRequest{ID: "e1", JSON: path})
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "hiddenname") {
			t.Errorf("%s: got %v", path, err)
		}
	}
}

// Static files are counted apart, unless a filter asks for them.
func TestStaticFilesApart(t *testing.T) {
	s := newTest(t)
	for path, kind := range map[string]string{
		"/app.js?v=3": "application/javascript", "/logo.png": "image/png", "/users/7.png": "image/png", "/image?id=3": "image/png", "/fake.css": "text/html", "/home": "text/html",
	} {
		l := newLab(t, response("Content-Type: "+kind+"\r\n", "x"))
		mustSend(t, s, rawRequest(l.Target, "GET "+path+" HTTP/1.1\r\nHost: a\r\n\r\n"))
	}
	if m := mustMap(t, s, agent, SitemapRequest{}); m.Coverage.Static != 2 || m.Coverage.Routes != 4 || m.Count != 4 {
		t.Errorf("got %+v, %d routes", m.Coverage, m.Count)
	}
	for _, r := range []SitemapRequest{{Path: "logo"}, {Type: "javascript"}} {
		if m := mustMap(t, s, agent, r); m.Coverage.Static != 0 || m.Count != 1 {
			t.Errorf("%+v: got %+v, %d routes", r, m.Coverage, m.Count)
		}
	}
}
