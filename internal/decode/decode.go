// Package decode undoes the compression of bodies, for display and search. The
// bytes received stay the reference.
package decode

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

// ErrTooLarge means that the decoded body was cut at the limit.
var ErrTooLarge = errors.New("the decoded body is larger than the limit")

// maxCodings bounds the codings applied to one body: each may multiply the work.
const maxCodings = 5

// Body undoes the codings of a Content-Encoding value, the last one first. It
// returns at most limit bytes.
//
// With an error, the body returned is what could be decoded, or the body as
// received when nothing could. A body without a coding is returned as it is,
// whatever its size.
func Body(body []byte, encoding string, limit int64) ([]byte, error) {
	var codings []string
	for coding := range strings.SplitSeq(encoding, ",") {
		if coding = strings.ToLower(strings.TrimSpace(coding)); coding != "" && coding != "identity" {
			codings = append(codings, coding)
		}
	}
	if len(codings) > maxCodings {
		return body, fmt.Errorf("%d content codings, more than %d", len(codings), maxCodings)
	}
	if len(body) == 0 {
		return body, nil
	}
	for _, coding := range slices.Backward(codings) {
		decoded, err := undo(body, coding, limit)
		if err != nil {
			if len(decoded) > 0 {
				body = decoded
			}
			return body, fmt.Errorf("%s: %w", coding, err)
		}
		body = decoded
	}
	return body, nil
}

func undo(body []byte, coding string, limit int64) ([]byte, error) {
	source := bytes.NewReader(body)
	var reader io.Reader
	switch coding {
	case "gzip", "x-gzip":
		r, err := gzip.NewReader(source)
		if err != nil {
			return nil, err
		}
		reader = r
	case "deflate":
		reader = inflate(source)
	case "br":
		reader = brotli.NewReader(source)
	case "zstd":
		r, err := zstd.NewReader(source, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(8<<20))
		if err != nil {
			return nil, err
		}
		defer r.Close()
		reader = r
	default:
		return nil, errors.New("unknown content coding")
	}
	decoded, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if int64(len(decoded)) > limit {
		return decoded[:limit], ErrTooLarge
	}
	return decoded, err
}

// inflate reads "deflate", which is zlib in the standard and often a raw stream
// in practice.
func inflate(source io.Reader) io.Reader {
	buffered := bufio.NewReader(source)
	head, _ := buffered.Peek(2)
	if len(head) == 2 && head[0]&0x0f == 8 && (uint(head[0])<<8|uint(head[1]))%31 == 0 {
		if r, err := zlib.NewReader(buffered); err == nil {
			return r
		}
	}
	return flate.NewReader(buffered)
}
