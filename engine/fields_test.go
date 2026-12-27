package engine_test

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/JoshuaMart/voight/engine"
)

func TestListing(t *testing.T) {
	for name, fields := range map[string][]engine.Field{
		"plain":       {{":method", "GET"}, {":path", "/a?b=c:d"}, {"accept", "*/*"}},
		"injected":    {{":method", "GET / HTTP/1.1\r\nHost: evil"}, {"x", "a\r\n\r\nGET /b"}},
		"odd names":   {{"", "no name"}, {":", "a colon"}, {"a:b", "c"}, {" lead", "x"}, {"\tlead", ""}, {"Upper", "Case"}, {`\e`, ": x"}},
		"odd values":  {{"a", " b "}, {"c", ""}, {"d", "\x00\xff\t"}, {"e", `C:\new\x41\`}, {"f", ": g"}},
		"like a line": {{"HTTP/2 trailers", "x"}, {"HTTP/2", ""}},
		"none":        nil,
	} {
		t.Run(name, func(t *testing.T) {
			for _, trailers := range [][]engine.Field{nil, {{"grpc-status", "0"}, {"", "\n"}}} {
				for _, body := range []string{"", "\n\nbody\r\n"} {
					raw := engine.List(fields, trailers, []byte(body))
					gotFields, gotTrailers, gotBody, err := engine.ReadListing(raw)
					if err != nil || !slices.Equal(gotFields, fields) || !slices.Equal(gotTrailers, trailers) || string(gotBody) != body {
						t.Errorf("%q reads as %q, %q, %q: %v", raw, gotFields, gotTrailers, gotBody, err)
					}
					r := engine.ParseListedRequest(raw, true)
					sameBytes(t, r.Listing(), raw)
					for i, h := range r.Headers {
						if h.Name.String() != fields[i].Name || h.Value.String() != fields[i].Value {
							t.Errorf("header %d is %q: %q, want %q", i, h.Name, h.Value, fields[i])
						}
					}
				}
			}
		})
	}
}

func TestListingByHand(t *testing.T) {
	fields, _, body, err := engine.ReadListing([]byte("HTTP/2\r\n:method:POST\r\n:path: /\\x41\\u00e9\\t\r\n\r\n\r\nbody"))
	if err != nil || fmt.Sprintf("%q", fields) != `[{":method" "POST"} {":path" "/Aé\t"}]` || string(body) != "\r\nbody" {
		t.Errorf("got %q and %q: %v", fields, body, err)
	}
	for raw, want := range map[string]string{
		"":                        "empty",
		"GET / HTTP/1.1\r\n\r\n":  "starts with the line",
		"HTTP/2\nGET /\n\n":       "line 2",
		"HTTP/2\n:method\n\n":     "name: value",
		"HTTP/2\na: b\\q\n\n":     "backslash",
		"HTTP/2\na: b\\x4\n\n":    "hexadecimal",
		"HTTP/2\na: b\nc: \\u12":  "line 3",
		"HTTP/2\na: b\n\x00\n\nx": "line 3",
	} {
		if _, _, _, err := engine.ReadListing([]byte(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got the error %v, want %q", raw, err, want)
		}
	}
}

func TestStreamNotices(t *testing.T) {
	base := []engine.Field{{":method", "POST"}, {":scheme", "https"}, {":authority", "lab.test"}, {":path", "/"}}
	with := func(more ...engine.Field) []engine.Field { return append(slices.Clone(base), more...) }
	for name, test := range map[string]struct {
		fields []engine.Field
		want   []engine.NoticeKind
	}{
		"well formed":    {with(engine.Field{"content-length", "4"}), nil},
		"H2.CL":          {with(engine.Field{"content-length", "0"}), []engine.NoticeKind{engine.NoticeLengthMismatch}},
		"H2.TE":          {with(engine.Field{"transfer-encoding", "chunked"}), []engine.NoticeKind{engine.NoticeConnectionField}},
		"upper case":     {with(engine.Field{"X-Role", "a"}), []engine.NoticeKind{engine.NoticeInvalidName}},
		"injection":      {with(engine.Field{"x", "a\r\nb: c"}), []engine.NoticeKind{engine.NoticeLineBreak}},
		"repeated":       {with(engine.Field{":path", "/b"}), []engine.NoticeKind{engine.NoticePseudoHeader}},
		"unknown":        {with(engine.Field{":x", "/b"}), []engine.NoticeKind{engine.NoticePseudoHeader}},
		"no name":        {with(engine.Field{"", "\x00"}), []engine.NoticeKind{engine.NoticeEmptyName, engine.NoticeNUL}},
		"no authority":   {[]engine.Field{base[0], base[1], base[3]}, []engine.NoticeKind{engine.NoticeNoHost}},
		"nothing at all": {nil, []engine.NoticeKind{engine.NoticePseudoHeader, engine.NoticeNoHost}},
		"late":           {append([]engine.Field{{"a", "b"}}, base...), []engine.NoticeKind{engine.NoticePseudoHeader}},
		"host":           {[]engine.Field{base[0], base[1], base[3], {"host", "lab.test"}}, nil},
		"CONNECT":        {[]engine.Field{{":method", "CONNECT"}, {":authority", "lab.test:443"}}, nil},
		"te":             {with(engine.Field{"te", "gzip"}), []engine.NoticeKind{engine.NoticeConnectionField}},
		"te, allowed":    {with(engine.Field{"te", "trailers"}), nil},
	} {
		t.Run(name, func(t *testing.T) {
			raw := engine.List(test.fields, nil, []byte("body"))
			r := engine.ParseListedRequest(raw, true)
			var got []engine.NoticeKind
			for _, n := range r.Notices {
				got = append(got, n.Kind)
				if n.Offset > len(raw) {
					t.Errorf("%s is out of the listing", n)
				}
			}
			if !slices.Equal(got, test.want) {
				t.Errorf("got %v, want %v", got, test.want)
			}
			if r.AmbiguousFraming() {
				t.Error("the end of a stream is never in doubt")
			}
		})
	}
	r := engine.ParseListedRequest(engine.List(with(engine.Field{"x", "\r"}), nil, nil), true)
	if at := r.Notices[0].Offset; !bytes.HasPrefix(r.Listing()[at:], []byte(`x: \r`)) {
		t.Errorf("the notice is at %d of %q", at, r.Listing())
	}
}

func TestStreamResponseNotices(t *testing.T) {
	const cut = false
	for name, test := range map[string]struct {
		method   string
		raw      string
		complete bool
		want     string // sorted kinds
	}{
		"well formed":         {"GET", "HTTP/2\n:status: 200\ncontent-length: 4\n\nbody", true, ""},
		"wrong length":        {"GET", "HTTP/2\n:status: 200\ncontent-length: 5\n\nbody", true, "length-mismatch"},
		"wrong length so far": {"GET", "HTTP/2\n:status: 200\ncontent-length: 5\n\nbody", cut, ""},
		"HEAD":                {"HEAD", "HTTP/2\n:status: 200\ncontent-length: 5\n\n", true, ""},
		"304":                 {"GET", "HTTP/2\n:status: 304\ncontent-length: 5\n\n", true, ""},
		"no status":           {"GET", "HTTP/2\na: b\n\n", true, "pseudo-header"},
		"late status":         {"GET", "HTTP/2\n:status: 200\nHTTP/2 trailers\n:status: 500\n\n", true, "pseudo-header"},
	} {
		r := engine.ParseListedResponse([]byte(test.raw), test.method, test.complete)
		equal(t, name, strings.Join(kinds(r.Notices), " "), test.want)
		equal(t, name+", listing", r.Listing(), test.raw)
	}
}

func TestRequestFields(t *testing.T) {
	got := engine.RequestFields("POST", "https", "a", "/b", []engine.Field{{"X-Role", "Admin"}}, []byte("body"))
	equal(t, "with a body", engine.List(got, nil, nil), "HTTP/2\n:method: POST\n:scheme: https\n:authority: a\n:path: /b\nx-role: Admin\ncontent-length: 4\n\n")
	got = engine.RequestFields("POST", "https", "a", "/b", []engine.Field{{"Content-Length", "9"}}, []byte("body"))
	equal(t, "with a length", engine.List(got, nil, nil), "HTTP/2\n:method: POST\n:scheme: https\n:authority: a\n:path: /b\ncontent-length: 9\n\n")
}

func TestStreamPatch(t *testing.T) {
	raw := "HTTP/2\n:method: POST\n:path: /a\\\\b?q=1\ncookie: a=1\ncookie: s=\\r2\ncontent-length: 4\nx: y\nHTTP/2 trailers\nsum: 1\n\nbody"
	for name, test := range map[string]struct {
		change func(*engine.Request, *engine.Patch)
		want   func(string) string
	}{
		"nothing":     {func(*engine.Request, *engine.Patch) {}, nil},
		"method":      {func(r *engine.Request, p *engine.Patch) { p.Replace(r.Method, []byte("PUT\n")) }, replacing("POST", `PUT\n`)},
		"end of path": {func(r *engine.Request, p *engine.Patch) { p.Replace(engine.Part{Offset: r.Target.End()}, []byte("&x")) }, replacing("q=1", "q=1&x")},
		"in a path": {func(r *engine.Request, p *engine.Patch) {
			p.Replace(engine.Part{Offset: r.Target.Offset + 2, Bytes: r.Target.Bytes[2:3]}, []byte(`\\`))
		}, replacing(`a\\b`, `a\\\\b`)},
		"remove": {func(r *engine.Request, p *engine.Patch) { p.Replace(r.Lookup("Cookie")[1].Line, nil) }, replacing("cookie: s=\\r2\n", "")},
		"add":    {func(_ *engine.Request, p *engine.Patch) { p.AddHeader("X-New", "1") }, replacing("x: y\n", "x: y\nX-New: 1\n")},
		"body": {func(_ *engine.Request, p *engine.Patch) { p.SetBody([]byte("a longer one")) }, func(s string) string {
			return replacing("length: 4", "length: 12")(replacing("body", "a longer one")(s))
		}},
		"body and its length": {func(r *engine.Request, p *engine.Patch) {
			p.SetBody([]byte("a longer one")).Replace(r.Lookup("Content-Length")[0].Value, []byte("4"))
		}, replacing("body", "a longer one")},
		"value with its separator": {func(r *engine.Request, p *engine.Patch) {
			h := r.Lookup("x")[0]
			p.Replace(engine.Part{Offset: h.Separator.Offset, Bytes: make([]byte, h.Value.End()-h.Separator.Offset)}, []byte(": z"))
		}, replacing("x: y", "x: z")},
		"value of a removed field": {func(r *engine.Request, p *engine.Patch) {
			p.Replace(r.Lookup("x")[0].Value, []byte("z")).Replace(r.Lookup("x")[0].Line, nil)
		}, replacing("x: y\n", "")},
		"in body": {func(r *engine.Request, p *engine.Patch) { p.Replace(r.Body, nil) }, replacing("\n\nbody", "\n\n")},
	} {
		t.Run(name, func(t *testing.T) {
			r := engine.ParseListedRequest([]byte(raw), true)
			p := r.Patch()
			test.change(r, p)
			got, err := p.Bytes()
			want := raw
			if test.want != nil {
				want = test.want(raw)
			}
			if err != nil || string(got) != want {
				t.Errorf("got %q, want %q: %v", got, want, err)
			}
		})
	}
	wrong := strings.Replace(raw, "length: 4", "length: 0", 1)
	got, err := engine.ParseListedRequest([]byte(wrong), true).Patch().SetBody([]byte("other")).Bytes()
	if want := strings.Replace(wrong, "body", "other", 1); err != nil || string(got) != want {
		t.Errorf("a length that was wrong moved: got %q: %v", got, err)
	}
	r := engine.ParseListedRequest([]byte(raw), true)
	if _, err := r.Patch().Replace(engine.Part{Offset: r.Method.Offset, Bytes: make([]byte, 30)}, nil).Bytes(); err == nil {
		t.Error("a change over two fields was accepted")
	}
}

func replacing(old, new string) func(string) string {
	return func(s string) string { return strings.Replace(s, old, new, 1) }
}

func TestManyFields(t *testing.T) {
	var fields []engine.Field
	for i := range engine.MaxHeaders + 500 {
		fields = append(fields, engine.Field{Name: "a", Value: fmt.Sprint(i)})
	}
	fields = append(fields, engine.Field{Name: "last", Value: "v"})
	raw := engine.List(fields, nil, []byte("body"))
	r := engine.ParseListedRequest(raw, true)
	if len(r.Headers) != engine.MaxHeaders || len(r.Lookup("last")) != 1 {
		t.Errorf("%d headers are listed, and the last one is found %d times", len(r.Headers), len(r.Lookup("last")))
	}
	got, err := r.Patch().Replace(r.Lookup("last")[0].Value, []byte("w")).Replace(r.Body, []byte("x")).Bytes()
	if want := strings.Replace(strings.Replace(string(raw), "last: v", "last: w", 1), "body", "x", 1); err != nil || string(got) != want {
		t.Errorf("a field that is not listed cannot change: %v", err)
	}
	sameBytes(t, r.Listing(), raw)
}

// FuzzListing checks that a listing gives back the fields it was made of, and that
// anything can be read.
func FuzzListing(f *testing.F) {
	f.Add("a", "b", ":x", "\r\n", []byte("body"))
	f.Add("", ":", `\e`, `\`, []byte("\n"))
	f.Add("HTTP/2 trailers", "", " ", "\\x", []byte("HTTP/2\n:method: GET\n\n"))
	f.Fuzz(func(t *testing.T, name1, value1, name2, value2 string, body []byte) {
		fields := []engine.Field{{name1, value1}, {name2, value2}}
		raw := engine.List(fields, fields[1:], body)
		got, trailers, rest, err := engine.ReadListing(raw)
		if err != nil || !slices.Equal(got, fields) || !slices.Equal(trailers, fields[1:]) || !bytes.Equal(rest, body) {
			t.Fatalf("%q reads as %q, %q, %q: %v", raw, got, trailers, rest, err)
		}
		if bytes.Count(raw[:len(raw)-len(body)], []byte("\n")) != 6 {
			t.Fatalf("%q does not have one line for each field", raw)
		}
		// Whatever is read can be written, and reads the same.
		again, _, rest, _ := engine.ReadListing(body)
		r := engine.ParseListedRequest(body, true)
		written := r.Listing()
		if third, _, last, err := engine.ReadListing(written); err != nil || !slices.Equal(third, again) || !bytes.Equal(last, rest) {
			t.Fatalf("%q was written as %q: %v", body, written, err)
		}
		if patched, err := r.Patch().Replace(r.Body, r.Body.Bytes).Bytes(); err != nil || !bytes.Equal(patched, written) {
			t.Fatalf("a patch that changes nothing gives %q, not %q: %v", patched, written, err)
		}
	})
}
