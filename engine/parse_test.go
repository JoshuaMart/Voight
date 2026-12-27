package engine_test

import (
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/JoshuaMart/voight/engine"
)

func kinds(notices []engine.Notice) []string {
	var all []string
	for _, n := range notices {
		all = append(all, string(n.Kind))
	}
	slices.Sort(all)
	return all
}

func TestRequestNotices(t *testing.T) {
	const host = "Host: a\r\n"
	tests := []struct {
		name, raw string
		want      string // sorted kinds
		framing   engine.Framing
		body      string
	}{
		{"clean", "GET / HTTP/1.1\r\n" + host + "\r\n", "", engine.FramingNone, ""},
		{"clean body", "POST / HTTP/1.1\r\n" + host + "Content-Length: 3\r\n\r\nabc", "", engine.FramingLength, "abc"},
		{"clean chunks", "POST / HTTP/1.1\r\n" + host + "transfer-encoding: Chunked\r\n\r\n3;x=y\r\nabc\r\n0\r\nA: b\r\n\r\n", "", engine.FramingChunked, "abc"},
		{"compressed chunks", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: gzip, chunked\r\n\r\n0\r\n\r\n", "", engine.FramingChunked, ""},
		{"bare LF", "GET / HTTP/1.1\nHost: a\n\n", "bare-lf", engine.FramingNone, ""},
		{"bare LF at the end of the head", "GET / HTTP/1.1\r\n" + host + "\n", "ambiguous-framing bare-lf", engine.FramingNone, ""},
		{"bare CR", "GET / HTTP/1.1\r\n" + host + "A: b\rc\r\n\r\n", "bare-cr", engine.FramingNone, ""},
		{"NUL", "GET / HTTP/1.1\r\n" + host + "A: b\x00c\r\n\r\n", "nul", engine.FramingNone, ""},
		{"blank line first", "\r\nGET / HTTP/1.1\r\n" + host + "\r\n", "leading-blank-line", engine.FramingNone, ""},
		{"no host", "GET / HTTP/1.1\r\n\r\n", "no-host", engine.FramingNone, ""},
		{"no host in 1.0", "GET / HTTP/1.0\r\n\r\n", "", engine.FramingNone, ""},
		{"two hosts", "GET / HTTP/1.1\r\n" + host + "HOST: b\r\n\r\n", "several-hosts", engine.FramingNone, ""},
		{"no colon", "GET / HTTP/1.1\r\n" + host + "abc\r\n\r\n", "header-without-colon", engine.FramingNone, ""},
		{"empty name", "GET / HTTP/1.1\r\n" + host + ": x\r\n\r\n", "empty-header-name", engine.FramingNone, ""},
		{"invalid name", "GET / HTTP/1.1\r\n" + host + "a b: x\r\n\r\n", "invalid-header-name", engine.FramingNone, ""},
		{"space before colon", "GET / HTTP/1.1\r\n" + host + "A : x\r\n\r\n", "space-before-colon", engine.FramingNone, ""},
		{"folded", "GET / HTTP/1.1\r\n" + host + "A: x\r\n y\r\n\r\n", "folded-header", engine.FramingNone, ""},
		{"space in target", "GET /a b HTTP/1.1\r\n" + host + "\r\n", "malformed-start-line", engine.FramingNone, ""},
		{"no version", "GET /\r\n\r\n", "malformed-start-line", engine.FramingNone, ""},
		{"one word", "GET\r\n\r\n", "malformed-start-line", engine.FramingNone, ""},
		{"odd version", "GET / HTTP/1.x\r\n" + host + "\r\n", "malformed-start-line", engine.FramingNone, ""},
		{"odd method", "GE(T / HTTP/1.1\r\n" + host + "\r\n", "malformed-start-line", engine.FramingNone, ""},
		{"no end", "GET / HTTP/1.1\r\nHost: a\r\n", "incomplete", engine.FramingNone, ""},
		{"empty", "", "incomplete malformed-start-line", engine.FramingNone, ""},

		{"length too long", "POST / HTTP/1.1\r\n" + host + "Content-Length: 10\r\n\r\n1234567", "length-mismatch", engine.FramingLength, "1234567"},
		{"length and chunks", "POST / HTTP/1.1\r\n" + host + "Content-Length: 3\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n", "ambiguous-framing", engine.FramingChunked, ""},
		{"two lengths", "POST / HTTP/1.1\r\n" + host + "Content-Length: 3\r\nContent-Length: 0\r\n\r\nabc", "ambiguous-framing", engine.FramingLength, "abc"},
		{"length list", "POST / HTTP/1.1\r\n" + host + "Content-Length: 3, 3\r\n\r\nabc", "ambiguous-framing", engine.FramingLength, "abc"},
		{"signed length", "POST / HTTP/1.1\r\n" + host + "Content-Length: +3\r\n\r\n", "invalid-content-length", engine.FramingNone, ""},
		{"huge length", "POST / HTTP/1.1\r\n" + host + "Content-Length: 99999999999999999999\r\n\r\n", "invalid-content-length", engine.FramingNone, ""},
		{"chunkedx", "POST / HTTP/1.1\r\n" + host + "Content-Length: 3\r\nTransfer-Encoding: chunkedx\r\n\r\nabc", "ambiguous-framing", engine.FramingLength, "abc"},
		{"chunked then identity", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked, identity\r\n\r\n", "ambiguous-framing", engine.FramingNone, ""},
		{"chunked twice", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked, chunked\r\n\r\n0\r\n\r\n", "ambiguous-framing", engine.FramingChunked, ""},
		{"unknown coding, then chunked", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: x, chunked\r\n\r\n0\r\n\r\n", "ambiguous-framing", engine.FramingChunked, ""},
		{"chunked, then nothing", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked,\r\n\r\n0\r\n\r\n", "ambiguous-framing", engine.FramingChunked, ""},
		{"two TE", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: gzip\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n", "ambiguous-framing", engine.FramingChunked, ""},
		{"empty length", "POST / HTTP/1.1\r\n" + host + "Content-Length: \r\n\r\n", "invalid-content-length", engine.FramingNone, ""},
		{"vertical tab", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: \x0bchunked\r\n\r\n", "ambiguous-framing", engine.FramingNone, ""},
		{"space before the colon of TE", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding : chunked\r\n\r\n0\r\n\r\n", "ambiguous-framing space-before-colon", engine.FramingChunked, ""},
		{"folded TE", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding:\r\n chunked\r\n\r\n0\r\n\r\n", "ambiguous-framing folded-header", engine.FramingChunked, ""},
		{"TE after a bare LF", "POST / HTTP/1.1\r\n" + host + "A: b\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n", "ambiguous-framing bare-lf", engine.FramingChunked, ""},
		{"TE before a bare LF", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\nA: b\r\n\r\n0\r\n\r\n", "ambiguous-framing bare-lf", engine.FramingChunked, ""},
		{"length after a NUL", "POST / HTTP/1.1\r\n" + host + "A: b\x00Content-Length: 3\r\n\r\n", "ambiguous-framing nul", engine.FramingNone, ""},
		{"underscore in a length", "POST / HTTP/1.1\r\n" + host + "Content_Length: 3\r\n\r\n", "ambiguous-framing", engine.FramingNone, ""},
		{"TE after a bare CR", "POST / HTTP/1.1\r\n" + host + "A: b\rTransfer-Encoding: chunked\r\n\r\n", "ambiguous-framing bare-cr", engine.FramingNone, ""},
		{"underscore", "POST / HTTP/1.1\r\n" + host + "Transfer_Encoding: chunked\r\n\r\n", "ambiguous-framing", engine.FramingNone, ""},
		{"TE in 1.0", "POST / HTTP/1.0\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n", "ambiguous-framing", engine.FramingChunked, ""},

		{"unfinished chunks", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n3\r\nab", "incomplete", engine.FramingChunked, "ab"},
		{"bad chunk size", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\nxyz", "invalid-chunk", engine.FramingChunked, "xyz"},
		{"huge chunk size", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\nffffffffffffffff1\r\n", "invalid-chunk", engine.FramingChunked, "ff1\r\n"},
		{"chunk too long", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n2\r\nabc\r\n0\r\n\r\n", "invalid-chunk", engine.FramingChunked, "abc\r\n0\r\n\r\n"},
		{"chunk line with bare LF", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n2\nab\r\n0\r\n\r\n", "ambiguous-framing bare-lf", engine.FramingChunked, "ab"},
		{"junk after a chunk size", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n2x\r\nab\r\n0\r\n\r\n", "invalid-chunk", engine.FramingChunked, "x\r\nab\r\n0\r\n\r\n"},
		{"control character as a digit", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n\x12\r\nab\r\n0\r\n\r\n", "invalid-chunk", engine.FramingChunked, "\x12\r\nab\r\n0\r\n\r\n"},
		{"chunk data with bare LF", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n2\r\nab\n0\r\n\r\n", "ambiguous-framing bare-lf", engine.FramingChunked, "ab"},
		{"chunk data with bare CR", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n2\r\nab\r0\r\n\r\n", "invalid-chunk", engine.FramingChunked, "ab0\r\n\r\n"},
		{"last chunk with bare LF", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n0\r\n\n", "ambiguous-framing bare-lf", engine.FramingChunked, ""},
		{"blank after chunk size", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n2 \r\nab\r\n0\r\n\r\n", "ambiguous-framing", engine.FramingChunked, "ab"},
		{"bare CR in extension", "POST / HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n2;a\rb\r\nab\r\n0\r\n\r\n", "ambiguous-framing bare-cr", engine.FramingChunked, "ab"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req, rest := engine.ParseRequest([]byte(test.raw))
			if got := strings.Join(kinds(req.Notices), " "); got != test.want {
				t.Errorf("notices: got %q, want %q\n%v", got, test.want, req.Notices)
			}
			equal(t, "framing", req.Framing, test.framing)
			equal(t, "content", req.Content(), test.body)
			equal(t, "bytes", string(req.Raw)+string(rest), test.raw)
			checkOverlay(t, &req.Message)
		})
	}
}

func TestRequestOverlay(t *testing.T) {
	raw := "PoST http://a//b/../%zz?x=\xff HTTP/1.1\r\nhOST : a \r\nX: 1\r\nx:\t2\t\r\nEmpty:  \r\n\r\nrest"
	req, rest := engine.ParseRequest([]byte(raw))
	equal(t, "method", req.Method, "PoST")
	equal(t, "target", req.Target, "http://a//b/../%zz?x=\xff")
	equal(t, "version", req.Version, "HTTP/1.1")
	equal(t, "rest", rest, "rest")
	host := req.Lookup("Host")
	if len(host) != 1 {
		t.Fatalf("got %d Host headers", len(host))
	}
	equal(t, "name", host[0].Name, "hOST")
	equal(t, "separator", host[0].Separator, " : ")
	equal(t, "value", host[0].Value, "a")
	equal(t, "ending", host[0].Ending, " \r\n")
	if x := req.Lookup("x"); len(x) != 2 || x[0].Value.String() != "1" || x[1].Value.String() != "2" {
		t.Errorf("got %v, want both X headers in their order", x)
	}
	checkOverlay(t, &req.Message)
}

func TestTrailers(t *testing.T) {
	raw := "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n2\r\nde\r\n0\r\nA: 1\r\nB: 2\r\n\r\nnext"
	resp, rest := engine.ParseResponse([]byte(raw), "GET")
	equal(t, "content", resp.Content(), "abcde")
	equal(t, "rest", rest, "next")
	if len(resp.Trailers) != 2 || resp.Trailers[1].Name.String() != "B" {
		t.Errorf("got trailers %v", resp.Trailers)
	}
	equal(t, "complete", resp.Complete, true)
}

func TestParseRequests(t *testing.T) {
	const post = "POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 3\r\n\r\nabc"
	requests, rest := engine.ParseRequests([]byte(get + post + get))
	if len(requests) != 3 || len(rest) != 0 {
		t.Fatalf("got %d requests and %q left", len(requests), rest)
	}
	equal(t, "offset", requests[2].Offset, int64(len(get+post)))
	for _, req := range requests {
		if len(req.Notices) > 0 {
			t.Errorf("unexpected notices %v", req.Notices)
		}
	}

	// A length shorter than the body shows as bytes that start no request.
	requests, _ = engine.ParseRequests([]byte(post + "def"))
	if len(requests) != 2 || !requests[0].AmbiguousFraming() {
		t.Errorf("the length mismatch was not reported: %v", requests[0].Notices)
	}
	requests, rest = engine.ParseRequests([]byte(post + "\r\n"))
	equal(t, "rest", rest, "\r\n")
	if len(requests) != 1 || !requests[0].AmbiguousFraming() {
		t.Errorf("the blank line after the body was not reported")
	}
}

func TestResponseFraming(t *testing.T) {
	tests := []struct {
		name, method, head string
		want               engine.Framing
		status             int
	}{
		{"length", "GET", "HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\n", engine.FramingLength, 200},
		{"HEAD", "HEAD", "HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\n", engine.FramingNone, 200},
		{"204", "GET", "HTTP/1.1 204 No\r\nContent-Length: 4\r\n\r\n", engine.FramingNone, 204},
		{"304", "GET", "HTTP/1.1 304 No\r\nTransfer-Encoding: chunked\r\n\r\n", engine.FramingNone, 304},
		{"100", "GET", "HTTP/1.1 100\r\n\r\n", engine.FramingNone, 100},
		{"101", "GET", "HTTP/1.1 101 Switch\r\n\r\n", engine.FramingTunnel, 101},
		{"CONNECT", "CONNECT", "HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\n", engine.FramingTunnel, 200},
		{"CONNECT refused", "CONNECT", "HTTP/1.1 403 No\r\nContent-Length: 4\r\n\r\n", engine.FramingLength, 403},
		{"until close", "GET", "HTTP/1.1 200 OK\r\n\r\n", engine.FramingClose, 200},
		{"unknown encoding", "GET", "HTTP/1.1 200 OK\r\nTransfer-Encoding: x\r\nContent-Length: 4\r\n\r\n", engine.FramingClose, 200},
		{"no code", "GET", "HTTP/1.1 OK\r\n\r\n", engine.FramingClose, 0},
		{"not HTTP", "GET", "220 ready\n\n", engine.FramingClose, 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			resp, rest := engine.ParseResponse([]byte(test.head+"abcd"), test.method)
			equal(t, "framing", resp.Framing, test.want)
			if resp.Status != test.status {
				t.Errorf("got status %d, want %d", resp.Status, test.status)
			}
			equal(t, "bytes", string(resp.Raw)+string(rest), test.head+"abcd")
			checkOverlay(t, &resp.Message)
		})
	}
}

// A length announced by the peer costs no memory.
func TestAnnouncedLengthsAllocateNothing(t *testing.T) {
	for _, raw := range []string{
		"HTTP/1.1 200 OK\r\nContent-Length: 9000000000000000000\r\n\r\nab",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n2ffffffffffffff\r\nab",
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		resp, _ := engine.ParseResponse([]byte(raw), "GET")
		content := resp.Content()
		runtime.ReadMemStats(&after)
		equal(t, "content", content, "ab")
		if used := after.TotalAlloc - before.TotalAlloc; used > 1<<20 {
			t.Errorf("%d bytes allocated for %q", used, raw)
		}
		equal(t, "complete", resp.Complete, false)
	}
}

// checkOverlay verifies that every part is where it says it is, and that the
// parts of a header cover its line.
func checkOverlay(t *testing.T, m *engine.Message) {
	t.Helper()
	at := func(what string, p engine.Part) {
		if p.Offset < 0 || p.End() > len(m.Raw) || string(m.Raw[p.Offset:p.End()]) != string(p.Bytes) {
			t.Fatalf("%s is not at its offset %d", what, p.Offset)
		}
	}
	at("body", m.Body)
	if len(m.Body.Bytes) > 0 && m.Body.End() != len(m.Raw) {
		t.Fatalf("the body ends at %d, the message at %d", m.Body.End(), len(m.Raw))
	}
	for _, h := range slices.Concat(m.Headers, m.Trailers) {
		at("line", h.Line)
		next := h.Line.Offset
		for _, p := range []engine.Part{h.Name, h.Separator, h.Value, h.Ending} {
			at("header part", p)
			if p.Offset != next {
				t.Fatalf("a part of %q starts at %d, want %d", h.Line.Bytes, p.Offset, next)
			}
			next = p.End()
		}
		if next != h.Line.End() {
			t.Fatalf("the parts of %q stop at %d, want %d", h.Line.Bytes, next, h.Line.End())
		}
	}
	for _, n := range m.Notices {
		if n.Offset < 0 || n.Offset > len(m.Raw) || n.Count < 1 {
			t.Fatalf("notice out of the message: %+v", n)
		}
	}
}

var seeds = []string{
	"", "\n", "\r\n\r\n", get, get + get, ok, ok + ok,
	"POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 4\r\nTransfer-Encoding: chunkedx\r\n\r\n28\r\nGET / HTTP/1.1\r\n\r\n0\r\n\r\n",
	"POST / HTTP/1.1\nHost : a\n b\nTransfer-Encoding: chunked\n\n1\na\n0\nX: y\n\n",
	"HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3;a=b\r\nabc\r\n0\r\nT: 1\r\n\r\n" + ok,
	"HTTP/1.1 200\r\nContent-Length: 0\r\nContent-Length: 5\r\n\r\nabcde",
	": \x00\r\r\n\xff\xfe:\t\r\n\r\n",
}

// Whatever the input, the requests and what is left are the input.
func FuzzParseRequests(f *testing.F) {
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, stream []byte) {
		requests, rest := engine.ParseRequests(stream)
		var joined []byte
		for _, req := range requests {
			if req.Offset != int64(len(joined)) || len(req.Raw) == 0 {
				t.Fatalf("request of %d bytes at %d, want %d", len(req.Raw), req.Offset, len(joined))
			}
			joined = append(joined, req.Raw...)
			checkOverlay(t, &req.Message)
			req.Content()
			unchanged, err := req.Patch().Bytes()
			if err != nil || string(unchanged) != string(req.Raw) {
				t.Fatalf("an empty patch changed the request: %v", err)
			}
		}
		sameBytes(t, append(joined, rest...), stream)
	})
}

// A response is read the same way from bytes alone and from a connection that
// delivers them in pieces.
func FuzzStreamedResponses(f *testing.F) {
	for _, s := range seeds {
		f.Add([]byte(s), uint8(1), false)
		f.Add([]byte(s), uint8(7), true)
	}
	f.Fuzz(func(t *testing.T, stream []byte, size uint8, head bool) {
		request := get
		method := "GET"
		if head {
			request, method = strings.Replace(get, "GET", "HEAD", 1), "HEAD"
		}
		conn := openScripted(t, stream, int(size)+1)
		rest := stream
		for {
			if _, err := conn.Write([]byte(request)); err != nil {
				t.Fatal(err)
			}
			streamed, err := conn.ReadResponse()
			if err != nil {
				break
			}
			for streamed.Head.Interim() {
				var interim *engine.Response
				interim, rest = engine.ParseResponse(rest, method)
				sameBytes(t, streamed.Head.Raw, interim.Raw)
				if streamed, err = conn.ReadResponse(); err != nil {
					break
				}
			}
			if err != nil {
				break
			}
			var want *engine.Response
			want, rest = engine.ParseResponse(rest, method)
			got := append([]byte(nil), streamed.Head.Raw...)
			body, _ := readAll(streamed, 5)
			sameBytes(t, append(got, body...), want.Raw)
			if streamed.Complete() != want.Complete {
				t.Fatalf("complete: got %v, want %v", streamed.Complete(), want.Complete)
			}
			if !streamed.Complete() {
				return
			}
		}
		sameBytes(t, conn.Buffered(), rest)
	})
}
