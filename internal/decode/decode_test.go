package decode

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

func pack(t testing.TB, data []byte, open func(io.Writer) io.WriteCloser) []byte {
	t.Helper()
	var b bytes.Buffer
	w := open(&b)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func toGzip(w io.Writer) io.WriteCloser   { return gzip.NewWriter(w) }
func toZlib(w io.Writer) io.WriteCloser   { return zlib.NewWriter(w) }
func toBrotli(w io.Writer) io.WriteCloser { return brotli.NewWriter(w) }

func toFlate(w io.Writer) io.WriteCloser {
	f, _ := flate.NewWriter(w, 6)
	return f
}

func toZstd(w io.Writer) io.WriteCloser {
	z, _ := zstd.NewWriter(w)
	return z
}

func TestBody(t *testing.T) {
	text := []byte(strings.Repeat("hello voight ", 100))
	tests := []struct {
		name, encoding string
		body           []byte
	}{
		{"none", "", text},
		{"identity", "identity", text},
		{"gzip", "GZip", pack(t, text, toGzip)},
		{"x-gzip", "x-gzip", pack(t, text, toGzip)},
		{"deflate", "deflate", pack(t, text, toZlib)},
		{"raw deflate", "deflate", pack(t, text, toFlate)},
		{"brotli", "br", pack(t, text, toBrotli)},
		{"zstd", "zstd", pack(t, text, toZstd)},
		{"two codings", "gzip, br", pack(t, pack(t, text, toGzip), toBrotli)},
	}
	for _, test := range tests {
		got, err := Body(test.body, test.encoding, 1<<20)
		if err != nil || !bytes.Equal(got, text) {
			t.Errorf("%s: got %d bytes, %v", test.name, len(got), err)
		}
	}
}

func TestBodyErrors(t *testing.T) {
	text := []byte(strings.Repeat("hello voight ", 100))
	packed := pack(t, text, toGzip)
	if got, err := Body(packed[:len(packed)-10], "gzip", 1<<20); err == nil || !bytes.HasPrefix(text, got) || len(got) == 0 {
		t.Errorf("a cut body gives %d bytes, %v", len(got), err)
	}
	for _, encoding := range []string{"gzip", "zstd", "br", "unknown", "a,b,c,d,e,f"} {
		if got, err := Body(text, encoding, 1<<20); err == nil || !bytes.Equal(got, text) {
			t.Errorf("%s: got %d bytes, %v, want the body as received", encoding, len(got), err)
		}
	}
	if got, err := Body(nil, "gzip", 10); err != nil || len(got) != 0 {
		t.Errorf("an empty body gives %q, %v", got, err)
	}
}

// A small body that expands a lot stops at the limit.
func TestBodyLimit(t *testing.T) {
	bomb := make([]byte, 8<<20)
	for _, c := range []struct {
		encoding string
		open     func(io.Writer) io.WriteCloser
	}{{"gzip", toGzip}, {"br", toBrotli}, {"zstd", toZstd}, {"deflate", toZlib}} {
		if got, err := Body(pack(t, bomb[:1000], c.open), c.encoding, 1000); err != nil || len(got) != 1000 {
			t.Errorf("%s: a body as large as the limit gives %d bytes, %v", c.encoding, len(got), err)
		}
		packed := pack(t, bomb, c.open)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		got, err := Body(packed, c.encoding, 1000)
		runtime.ReadMemStats(&after)
		if !errors.Is(err, ErrTooLarge) || len(got) != 1000 {
			t.Errorf("%s: got %d bytes, %v", c.encoding, len(got), err)
		}
		// The window of zstd takes 8 MB by itself.
		if used := (after.TotalAlloc - before.TotalAlloc) >> 20; used > 12 {
			t.Errorf("%s: %d MB for 1000 bytes", c.encoding, used)
		}
	}
}

func FuzzBody(f *testing.F) {
	for i, open := range []func(io.Writer) io.WriteCloser{toGzip, toZlib, toBrotli, toZstd} {
		f.Add(pack(f, []byte("hello"), open), uint8(i))
	}
	f.Fuzz(func(t *testing.T, body []byte, coding uint8) {
		encoding := []string{"gzip", "deflate", "br", "zstd"}[coding%4]
		if got, _ := Body(body, encoding, 1<<16); len(got) > max(len(body), 1<<16) {
			t.Fatalf("%d bytes returned", len(got))
		}
	})
}
