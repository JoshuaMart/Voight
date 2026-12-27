package engine_test

import (
	"errors"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/JoshuaMart/voight/engine"
)

func TestBuildRequest(t *testing.T) {
	fields := []engine.Field{{"Host", "a"}, {"X", "1\r\nInjected: 2"}, {"x", ""}}
	equal(t, "without a body", engine.BuildRequest("GET", "/a b", fields, nil),
		"GET /a b HTTP/1.1\r\nHost: a\r\nX: 1\r\nInjected: 2\r\nx: \r\n\r\n")
	equal(t, "with a body", engine.BuildRequest("POST", "/", nil, []byte("abc")),
		"POST / HTTP/1.1\r\nContent-Length: 3\r\n\r\nabc")
	equal(t, "with a wrong length", engine.BuildRequest("POST", "/", []engine.Field{{"content-length", "9"}}, []byte("abc")),
		"POST / HTTP/1.1\r\ncontent-length: 9\r\n\r\nabc")
	equal(t, "with chunks", engine.BuildRequest("POST", "/", []engine.Field{{"transfer-encoding", "chunked"}}, []byte("0\r\n\r\n")),
		"POST / HTTP/1.1\r\ntransfer-encoding: chunked\r\n\r\n0\r\n\r\n")
}

// A patch changes the ranges it names and nothing else.
func TestPatch(t *testing.T) {
	const odd = "pOST /a?b  HTTP/1.1\r\nHOST:a\r\nX : 1\nX:\t2 \r\nContent-Length: 9\r\n\r\nabc"
	const chunked = "POST / HTTP/1.1\r\nHost: a\r\nTransfer-Encoding: chunked\r\n\r\n1;e\r\na\r\n2\r\nbc\r\n00\r\nT: 1\r\n\r\n"
	const plain = "GET / HTTP/1.1\r\nHost: a\r\n\r\n"
	tests := []struct {
		name, raw string
		change    func(*engine.Request) *engine.Patch
		want      string
	}{
		{"nothing", odd, func(r *engine.Request) *engine.Patch { return r.Patch() }, odd},
		{"one value", odd, func(r *engine.Request) *engine.Patch {
			return r.Patch().Replace(r.Lookup("x")[1].Value, []byte("\xff"))
		}, strings.Replace(odd, "\t2 ", "\t\xff ", 1)},
		{"several places", odd, func(r *engine.Request) *engine.Patch {
			return r.Patch().AddHeader("New", "1").AddHeader("New", "2").Replace(r.Lookup("X")[0].Line, nil).Replace(r.Method, []byte("PUT"))
		}, "PUT /a?b  HTTP/1.1\r\nHOST:a\r\nX:\t2 \r\nContent-Length: 9\r\nNew: 1\r\nNew: 2\r\n\r\nabc"},
		{"body with a length", odd, func(r *engine.Request) *engine.Patch { return r.Patch().SetBody([]byte("abcd")) },
			strings.Replace(odd, "9\r\n\r\nabc", "4\r\n\r\nabcd", 1)},
		{"body and its length", odd, func(r *engine.Request) *engine.Patch {
			return r.Patch().SetBody([]byte("abcd")).Replace(r.Lookup("content-length")[0].Value, []byte("0"))
		}, strings.Replace(odd, "9\r\n\r\nabc", "0\r\n\r\nabcd", 1)},
		{"first body and its length", plain, func(r *engine.Request) *engine.Patch {
			return r.Patch().SetBody([]byte("abc")).AddHeader("content-length", "9")
		}, "GET / HTTP/1.1\r\nHost: a\r\ncontent-length: 9\r\n\r\nabc"},
		{"first body", plain, func(r *engine.Request) *engine.Patch { return r.Patch().SetBody([]byte("abc")) },
			"GET / HTTP/1.1\r\nHost: a\r\nContent-Length: 3\r\n\r\nabc"},
		{"still no body", plain, func(r *engine.Request) *engine.Patch { return r.Patch().SetBody(nil) }, plain},
		{"chunks", chunked, func(r *engine.Request) *engine.Patch { return r.Patch().SetBody([]byte("0123456789abcdef")) },
			"POST / HTTP/1.1\r\nHost: a\r\nTransfer-Encoding: chunked\r\n\r\n10\r\n0123456789abcdef\r\n00\r\nT: 1\r\n\r\n"},
		{"no more chunks", chunked, func(r *engine.Request) *engine.Patch { return r.Patch().SetBody(nil) },
			"POST / HTTP/1.1\r\nHost: a\r\nTransfer-Encoding: chunked\r\n\r\n00\r\nT: 1\r\n\r\n"},
		{"no header at all", "GET / HTTP/1.1\r\n\r\n", func(r *engine.Request) *engine.Patch { return r.Patch().AddHeader("A", "b") },
			"GET / HTTP/1.1\r\nA: b\r\n\r\n"},
		{"a head left open", "GET / HTTP/1.1\r\nHost: a", func(r *engine.Request) *engine.Patch { return r.Patch().AddHeader("A", "b").AddHeader("C", "d") },
			"GET / HTTP/1.1\r\nHost: a\r\nA: b\r\nC: d\r\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req, _ := engine.ParseRequest([]byte(test.raw))
			got, err := test.change(req).Bytes()
			if err != nil {
				t.Fatal(err)
			}
			equal(t, "patched", got, test.want)
			equal(t, "original", req.Raw, test.raw)
		})
	}
	// The close ends the body of a response without a length.
	const endless = "HTTP/1.1 200 OK\r\n\r\nabc"
	resp, _ := engine.ParseResponse([]byte(endless), "GET")
	got, err := resp.Patch().SetBody([]byte("other")).Bytes()
	equal(t, "patched", got, "HTTP/1.1 200 OK\r\n\r\nother")
	equal(t, "error", err, nil)
}

func TestPatchErrors(t *testing.T) {
	req, _ := engine.ParseRequest([]byte("POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 1\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n"))
	if _, err := req.Patch().SetBody([]byte("a")).Bytes(); !errors.Is(err, engine.ErrAmbiguousBody) {
		t.Errorf("got %v, want ErrAmbiguousBody", err)
	}
	// A transfer coding without chunks: no length can stand beside it.
	coded, _ := engine.ParseRequest([]byte("POST / HTTP/1.1\r\nHost: a\r\nTransfer-Encoding: gzip\r\n\r\n"))
	if out, err := coded.Patch().SetBody([]byte("abc")).Bytes(); !errors.Is(err, engine.ErrAmbiguousBody) {
		t.Errorf("got %q, %v, want ErrAmbiguousBody", out, err)
	}
	if !coded.AmbiguousFraming() {
		t.Error("a request with a transfer coding and no chunks is not reported")
	}
	cut, _ := engine.ParseRequest([]byte("POST / HTTP/1.1\r\nHost: a"))
	if _, err := cut.Patch().SetBody([]byte("a")).Bytes(); !errors.Is(err, engine.ErrAmbiguousBody) {
		t.Errorf("got %v for a head without its end, want ErrAmbiguousBody", err)
	}
	if _, err := req.Patch().Replace(req.Headers[0].Line, nil).Replace(req.Headers[0].Value, nil).Bytes(); err == nil {
		t.Error("two changes overlap without an error")
	}
	if _, err := req.Patch().Replace(engine.Part{Offset: len(req.Raw), Bytes: []byte("a")}, nil).Bytes(); err == nil {
		t.Error("a change out of the message is accepted")
	}
}

// The engine stays importable alone: no package of this module, and no client
// that would rewrite requests.
func TestImports(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range file.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			domain, _, _ := strings.Cut(path, "/")
			allowed := !strings.Contains(domain, ".") || path == "golang.org/x/net" || strings.HasPrefix(path, "golang.org/x/net/")
			if !allowed || path == "net/http" || strings.HasPrefix(path, "net/http/") {
				t.Errorf("%s imports %s", name, path)
			}
		}
	}
}
