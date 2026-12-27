package web

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestHandler(t *testing.T) {
	built := fstest.MapFS{
		"index.html":                {Data: []byte("the page")},
		"_app/immutable/entry/a.js": {Data: []byte("the script")},
	}
	for _, test := range []struct {
		site         fstest.MapFS
		method, path string
		status       int
		kind, body   string
		kept         bool // by the browser, for good
	}{
		{built, "GET", "/", 200, "text/html", "the page", false},
		{built, "GET", "/index.html", 200, "text/html", "the page", false},
		{built, "GET", "/repeater/e12", 200, "text/html", "the page", false},
		{built, "GET", "/_app/immutable/entry/a.js", 200, "text/javascript", "the script", true},
		{built, "GET", "/_app/immutable/entry/old.js", 404, "text/plain", "not found", false},
		{built, "GET", "/_app/../../embed.go", 200, "text/html", "the page", false},
		{built, "GET", "/_app", 200, "text/html", "the page", false}, // a folder lists nothing
		{built, "HEAD", "/repeater", 200, "text/html", "", false},
		{built, "POST", "/", 405, "text/plain", "only read", false},
		{fstest.MapFS{}, "GET", "/", 404, "text/plain", "without its interface", false},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(test.method, "/", nil)
		r.URL.Path = test.path
		handler(test.site).ServeHTTP(w, r)
		if w.Code != test.status || !strings.HasPrefix(w.Header().Get("Content-Type"), test.kind) || !strings.Contains(w.Body.String(), test.body) {
			t.Errorf("%s %s: got %d, %s, %q", test.method, test.path, w.Code, w.Header().Get("Content-Type"), w.Body)
		}
		if kept := strings.Contains(w.Header().Get("Cache-Control"), "immutable"); kept != test.kept {
			t.Errorf("%s: got %q", test.path, w.Header().Get("Cache-Control"))
		}
		if test.method != "GET" {
			continue
		}
		for name, want := range map[string]string{"Content-Security-Policy": "frame-ancestors 'none'", "Cross-Origin-Resource-Policy": "same-origin", "Referrer-Policy": "no-referrer"} {
			if got := w.Header().Get(name); got != want {
				t.Errorf("%s: %s is %q", test.path, name, got)
			}
		}
	}
}
