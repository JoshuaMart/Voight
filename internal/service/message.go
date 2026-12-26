package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/decode"
	"github.com/JoshuaMart/voight/internal/store"
)

// maxDecoded bounds a decompressed body.
const maxDecoded = 32 << 20

// A message is a recorded request or response, parsed. One of HTTP/2 is recorded as
// a listing, and its offsets are in it.
type message struct {
	engine.Message
	record []byte // as recorded
	kept   int64  // bytes recorded
	size   int64  // bytes on the wire, more than kept when the end was cut
	start  time.Time
	end    time.Time
}

// listed tells whether the message is of HTTP/2.
func (m *message) listed() bool { return m.Framing == engine.FramingStream }

// parseRequest reads a request in the form of its protocol.
func parseRequest(data []byte, listed bool) *engine.Request {
	if listed {
		return engine.ParseListedRequest(data, true)
	}
	r, _ := engine.ParseRequest(data)
	return r
}

func parseResponse(data []byte, listed bool, method string) *engine.Response {
	if listed {
		return engine.ParseListedResponse(data, method, true)
	}
	r, _ := engine.ParseResponse(data, method)
	return r
}

// content returns the body as a reader sees it: without chunks nor compression.
// problem says why some of it is missing or still compressed.
func (m *message) content() (body []byte, encoding, problem string) {
	var codings []string
	for _, h := range m.Lookup("Content-Encoding") {
		codings = append(codings, h.Value.String())
	}
	encoding = strings.Join(codings, ", ")
	body, err := decode.Body(m.Content(), encoding, maxDecoded)
	var problems []string
	if m.size > m.kept {
		problems = append(problems, fmt.Sprintf("only the first %d of %d bytes were kept", m.kept, m.size))
	}
	if err != nil {
		problems = append(problems, err.Error())
	}
	return body, encoding, strings.Join(problems, "; ")
}

func (m *message) head() []byte { return m.record[:len(m.record)-len(m.Body.Bytes)] }

// request reads the request that resp answers, if any, and judges it on what was
// sent after it.
func (p *project) request(ctx context.Context, exchange int64, resp *message) (*message, error) {
	stored, err := p.store.Request(ctx, exchange)
	if err != nil {
		return nil, err
	}
	parsed := parseRequest(stored.Bytes, stored.Listing)
	if stored.Listing {
		return newRequest(parsed, stored), nil // the stream says where it ends
	}
	if resp == nil || resp.Framing != engine.FramingTunnel {
		next, size, err := p.store.Next(ctx, exchange)
		if err != nil {
			return nil, err
		}
		parsed.CheckNext(next, size)
	}
	return newRequest(parsed, stored), nil
}

func newRequest(parsed *engine.Request, stored *store.Request) *message {
	m := &message{Message: parsed.Message, record: stored.Bytes, kept: int64(len(stored.Bytes)), size: stored.Size, start: stored.Start, end: stored.End}
	if !stored.Listing {
		m.record = parsed.Raw
	}
	m.finish(stored.Complete)
	return m
}

// finish corrects what the parser concluded from bytes that were not all kept.
func (m *message) finish(complete bool) {
	m.Complete = complete
	if m.size > m.kept || !complete && m.listed() {
		m.Notices = slices.DeleteFunc(m.Notices, func(n engine.Notice) bool {
			return n.Kind == engine.NoticeIncomplete || n.Kind == engine.NoticeLengthMismatch
		})
	}
}

func newResponse(r *store.Response) *message {
	parsed := parseResponse(r.Raw(), r.Listing, r.Method)
	m := &message{Message: parsed.Message, record: parsed.Raw, start: r.Start, end: r.End}
	if r.Listing {
		m.record = r.Raw()
	}
	m.kept, m.size = int64(len(r.Head)+len(r.Body)), int64(len(r.Head))+r.BodySize
	m.finish(r.Complete)
	return m
}

// final returns the response that answers the request, or nil.
func final(responses []store.Response) *message {
	if r := finalResponse(responses); r != nil {
		return newResponse(r)
	}
	return nil
}

func finalResponse(responses []store.Response) *store.Response {
	if n := len(responses); n > 0 && !responses[n-1].Interim {
		return &responses[n-1]
	}
	return nil
}
