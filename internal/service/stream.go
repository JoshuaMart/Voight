package service

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/edit"
)

func knownProtocol(name string) bool {
	return name == "" || name == engine.ProtocolHTTP1 || name == engine.ProtocolHTTP2
}

var errProtocol = invalid(`the protocol is "h2" or "http/1.1"`)

// maxSteps bounds those of a connection, and the requests that a step repeats.
const maxSteps = 5000

// A RequestStep opens a stream of HTTP/2 with a request. It has two forms: Raw is a
// listing, whose fields leave as given; the others write a well-formed request to
// the target.
type RequestStep struct {
	Raw *Bytes `json:"raw,omitzero"`

	Method  string  `json:"method,omitzero"`
	Path    string  `json:"path,omitzero"` // with its query, / by default
	Headers []Field `json:"headers,omitzero"`
	Body    *Bytes  `json:"body,omitzero"`

	// Times makes that many of the step: each request has its own stream.
	Times int `json:"times,omitzero"`
	// Hold keeps back the end of the request, for a release.
	Hold bool `json:"hold,omitzero"`
	// IgnoreWindow sends the body whatever the target lets come.
	IgnoreWindow bool `json:"ignore_window,omitzero"`
}

func (r *RequestStep) build(target Target) ([]engine.Step, error) {
	submit := engine.Submit{Hold: r.Hold, IgnoreWindow: r.IgnoreWindow}
	switch {
	case r.Times < 0 || r.Times > maxSteps:
		return nil, fmt.Errorf("times is between 1 and %d", maxSteps)
	case r.Raw != nil && (r.Method != "" || r.Path != "" || len(r.Headers) > 0 || r.Body != nil):
		return nil, errors.New("give a request as raw, or as a method, a path, headers and a body, not both")
	case r.Raw != nil:
		data, err := r.Raw.Data()
		if err != nil {
			return nil, err
		}
		if submit.Fields, submit.Trailers, submit.Body, err = engine.ReadListing(data); err != nil {
			return nil, err
		}
	default:
		if r.Body != nil {
			body, err := r.Body.Data()
			if err != nil {
				return nil, err
			}
			submit.Body = body
		}
		method, path := r.Method, r.Path
		if method == "" {
			method = "GET"
			if len(submit.Body) > 0 {
				method = "POST"
			}
		}
		if path == "" {
			path = "/"
		}
		submit.Fields = streamFields(method, target.Scheme, target.authority(), path, r.Headers, submit.Body)
	}
	return slices.Repeat([]engine.Step{submit}, max(r.Times, 1)), nil
}

// authority is how a URL names the target.
func (t Target) authority() string {
	host := t.Host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if t.Port == 0 || t.Port == (Target{Scheme: t.Scheme}).engine().Port {
		return host
	}
	return net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
}

// streamFields builds the fields of a request. A pseudo-header among the headers
// takes the place of the one made from the URL, and so does a Host when no
// :authority is given. One that is repeated, or a Host beside an :authority, leaves
// as another field: the difference is a test.
func streamFields(method, scheme, authority, path string, headers []Field, body []byte) []engine.Field {
	places := map[string]*string{":method": &method, ":scheme": &scheme, ":authority": &authority, ":path": &path}
	if !named(headers, ":authority") {
		places["host"] = &authority
	}
	var others []engine.Field
	for _, h := range headers {
		name := strings.ToLower(h.Name)
		if place := places[name]; place != nil {
			*place = h.Value
			delete(places, name)
			continue
		}
		others = append(others, engine.Field(h))
	}
	return engine.RequestFields(method, scheme, authority, path, others, body)
}

// named tells whether a header is there.
func named(headers []Field, name string) bool {
	return slices.ContainsFunc(headers, func(h Field) bool { return strings.EqualFold(h.Name, name) })
}

// A ReleaseStep ends the requests held, in one packet. In JSON, true is enough.
type ReleaseStep struct {
	// SettleMS is how long to wait first, 100 by default.
	SettleMS *int64 `json:"settle_ms,omitzero"`
}

// UnmarshalJSONFrom accepts true or an object.
func (r *ReleaseStep) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	if kind := decoder.PeekKind(); kind == 't' || kind == 'f' {
		token, err := decoder.ReadToken()
		if err == nil && !token.Bool() {
			err = errors.New("a release is true, or has settle_ms")
		}
		return err
	}
	type object ReleaseStep
	return json.UnmarshalDecode(decoder, (*object)(r))
}

func (r *ReleaseStep) build() engine.Release {
	if r.SettleMS == nil {
		return engine.Release{}
	}
	if *r.SettleMS <= 0 {
		return engine.Release{Settle: -1}
	}
	return engine.Release{Settle: millis(*r.SettleMS)}
}

// A FrameStep is a frame of HTTP/2 to write as given.
type FrameStep struct {
	// Type is a name such as HEADERS, or a number.
	Type string `json:"type"`
	// Flags are names such as END_STREAM, or numbers.
	Flags  []string `json:"flags,omitzero"`
	Stream uint32   `json:"stream,omitzero"`
	// Payload is the content of the frame. Headers follow it, as a block.
	Payload *Bytes  `json:"payload,omitzero"`
	Headers []Field `json:"headers,omitzero"`
	// Length is what the frame announces, when it is not its size.
	Length *uint32 `json:"length,omitzero"`
}

var frameFlags = map[string]uint8{
	"END_STREAM": engine.FlagEndStream, "ACK": engine.FlagAck, "END_HEADERS": engine.FlagEndHeaders,
	"PADDED": engine.FlagPadded, "PRIORITY": engine.FlagPriority,
}

func buildFrames(steps []FrameStep) (engine.Frames, error) {
	var all engine.Frames
	for i, s := range steps {
		f := engine.Frame{Stream: s.Stream, Length: s.Length}
		kind, known := engine.FrameType(s.Type)
		if !known {
			n, err := strconv.ParseUint(s.Type, 0, 8)
			if err != nil {
				return all, fmt.Errorf("frame %d: %q is not a type such as HEADERS or 0x42", i+1, s.Type)
			}
			kind = uint8(n)
		}
		f.Type = kind
		for _, name := range s.Flags {
			flag, known := frameFlags[strings.ToUpper(name)]
			if !known {
				n, err := strconv.ParseUint(name, 0, 8)
				if err != nil {
					return all, fmt.Errorf("frame %d: %q is not a flag: END_STREAM, END_HEADERS, ACK, PADDED, PRIORITY or 0x1", i+1, name)
				}
				flag = uint8(n)
			}
			f.Flags |= flag
		}
		if s.Length != nil && *s.Length >= 1<<24 {
			return all, fmt.Errorf("frame %d: a length has 24 bits", i+1)
		}
		if s.Payload != nil {
			data, err := s.Payload.Data()
			if err != nil {
				return all, fmt.Errorf("frame %d: %w", i+1, err)
			}
			f.Payload = data
		}
		for _, h := range s.Headers {
			f.Fields = append(f.Fields, engine.Field(h))
		}
		all.Frames = append(all.Frames, f)
	}
	return all, nil
}

// rawStep sends a request given in the form of its protocol.
func rawStep(data []byte, protocol string) (engine.Step, error) {
	if protocol == engine.ProtocolHTTP2 {
		fields, trailers, body, err := engine.ReadListing(data)
		if err != nil {
			return nil, invalid("not sent: %s", err)
		}
		return engine.Submit{Fields: fields, Trailers: trailers, Body: body}, nil
	}
	if line, _, _ := bytes.Cut(data, []byte("\n")); protocol == "" && string(bytes.TrimRight(line, "\r")) == "HTTP/2" {
		return nil, invalid(`not sent: this is a request of HTTP/2: add the protocol "h2", or "http/1.1" to send this text as it is`)
	}
	return engine.Send{Data: data}, nil
}

// converted writes a request in the form of another protocol.
func converted(request []byte, protocol string, target Target) ([]byte, []edit.Loss, error) {
	if protocol == engine.ProtocolHTTP2 {
		return edit.ToHTTP2(request, target.Scheme, target.authority())
	}
	return edit.ToHTTP1(request, target.Scheme)
}

// fillRequest puts the values of secrets in place of their names in each part of a
// request of HTTP/2. With fit, a content-length that counted the body follows it.
func (p *reader) fillRequest(ctx context.Context, host string, step engine.Submit, from given, fit bool) (filled engine.Submit, changed bool, err error) {
	filled = step
	fill := func(text []byte) []byte {
		if err != nil {
			return nil
		}
		out, moved, failed := p.fillText(ctx, host, text, from)
		err, changed = failed, changed || moved != nil
		return out
	}
	fields := func(all []engine.Field) []engine.Field {
		all = slices.Clone(all)
		for i, f := range all {
			all[i] = engine.Field{Name: string(fill([]byte(f.Name))), Value: string(fill([]byte(f.Value)))}
		}
		return all
	}
	filled.Fields, filled.Trailers, filled.Body = fields(step.Fields), fields(step.Trailers), fill(step.Body)
	if fit && len(filled.Body) != len(step.Body) {
		for i, f := range filled.Fields {
			if strings.EqualFold(f.Name, "content-length") && f.Value == strconv.Itoa(len(step.Body)) {
				filled.Fields[i].Value = strconv.Itoa(len(filled.Body))
			}
		}
	}
	return filled, changed, err
}

// fillFrames does the same for frames.
func (p *reader) fillFrames(ctx context.Context, host string, step engine.Frames, how plan) (engine.Frames, error) {
	step.Frames = slices.Clone(step.Frames)
	for i, f := range step.Frames {
		filled, _, err := p.fillRequest(ctx, host, engine.Submit{Fields: f.Fields, Body: f.Payload}, how.given, false)
		if err != nil {
			return step, err
		}
		step.Frames[i].Fields, step.Frames[i].Payload = filled.Fields, filled.Body
	}
	return step, nil
}
