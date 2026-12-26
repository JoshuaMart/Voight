package service

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/decode"
	"github.com/JoshuaMart/voight/internal/store"
)

func exchangeID(id int64) string { return "e" + strconv.FormatInt(id, 10) }

func sequenceID(id int64) string { return "s" + strconv.FormatInt(id, 10) }

// parseID reads an identifier such as e412 or s7.
func parseID(id string) (kind byte, number int64, err error) {
	if len(id) > 1 && (id[0] == 'e' || id[0] == 's') {
		if number, err = strconv.ParseInt(id[1:], 10, 64); err == nil && number > 0 {
			return id[0], number, nil
		}
	}
	return 0, 0, invalid("%q is not an identifier such as e412 for an exchange or s7 for a sequence", id)
}

func parseExchangeID(id string) (int64, error) {
	kind, number, err := parseID(id)
	if err == nil && kind != 'e' {
		return 0, invalid("%s is a sequence, not an exchange", id)
	}
	return number, err
}

func toMillis(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// An Exchange is a line of the history.
type Exchange struct {
	ID       string    `json:"id" mask:"-"`
	Sequence string    `json:"sequence,omitzero" mask:"-"`
	Base     string    `json:"base,omitzero" mask:"-"` // the exchange it replays
	Actor    string    `json:"actor" mask:"-"`
	At       time.Time `json:"at"`
	Scheme   string    `json:"scheme" mask:"-"`
	Host     string    `json:"host" mask:"-"`
	Port     int       `json:"port"`
	Method   string    `json:"method"`
	Path     string    `json:"path"`
	Status   int       `json:"status,omitzero"`
	Type     string    `json:"type,omitzero"`
	// Outcome is "complete" for a whole response, else how it ended. It is
	// "client-closed" when the browser left before the end, even if the target
	// answered. Open is true while nothing ended it.
	Outcome string `json:"outcome,omitzero" mask:"-"`
	Open    bool   `json:"open,omitzero"`
	// Assumed is true when nothing proves that the response answers the request.
	Assumed bool `json:"assumed,omitzero"`
	// Protocol is "h2" for HTTP/2, and absent for HTTP/1.1. Stream is then the number
	// of the stream, and Reset why a side ended it before its end.
	Protocol string `json:"protocol,omitzero" mask:"-"`
	Stream   uint32 `json:"stream,omitzero"`
	Reset    string `json:"reset,omitzero" mask:"-"`
	// NotSent is why nothing left.
	NotSent      string `json:"not_sent,omitzero"`
	RequestSize  int64  `json:"request_size"`
	ResponseSize int64  `json:"response_size"` // of the body, as received
	// WaitMS is from the last byte sent to the first received.
	WaitMS *float64 `json:"wait_ms,omitzero"`
	Tags   []string `json:"tags,omitempty"`
	// Rules is what those of the proxy did, one sentence each.
	Rules []string `json:"rules,omitempty"`
	// Callbacks counts by type what the hooks of the request received so far.
	Callbacks map[string]int `json:"callbacks,omitempty" mask:"-"`
}

func newExchange(e store.Exchange) Exchange {
	v := Exchange{
		ID: exchangeID(e.ID), Actor: e.Actor, At: e.At, Scheme: e.Scheme, Host: e.Host, Port: e.Port,
		Method: e.Method, Path: e.Path, Status: e.Status, Type: e.Type, Outcome: e.Outcome, Assumed: e.Assumed, NotSent: e.Unsent,
		RequestSize: e.RequestSize, ResponseSize: e.ResponseSize, Tags: e.Tags,
		Open: e.Outcome == "" && e.Unsent == "", Rules: e.Rules, Stream: e.Stream, Reset: e.Reset, Callbacks: e.Callbacks,
	}
	if e.Streams() {
		v.Protocol = e.Protocol
	}
	if e.Sequence != 0 {
		v.Sequence = sequenceID(e.Sequence)
	}
	if e.Base != 0 {
		v.Base = exchangeID(e.Base)
	}
	if e.Wait >= 0 {
		wait := toMillis(e.Wait)
		v.WaitMS = &wait
	}
	return v
}

// A Notice is an anomaly in a message.
type Notice struct {
	Kind   string `json:"kind" mask:"-"`
	Offset int    `json:"offset"` // in the bytes on the wire
	Count  int    `json:"count"`
	Detail string `json:"detail"`
}

func newNotices(all []engine.Notice) []Notice {
	var views []Notice
	for _, n := range all {
		views = append(views, Notice{Kind: string(n.Kind), Offset: n.Offset, Count: n.Count, Detail: n.Detail})
	}
	return views
}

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

// An Excerpt is a part of a content, or its description when it is binary.
type Excerpt struct {
	// Content is empty for binary data, which Binary describes.
	Content Bytes  `json:"content,omitzero"`
	Binary  string `json:"binary,omitzero"`
	// From is where Content starts in the whole, which has Size bytes. A body is
	// counted without its chunks and its compression.
	From int `json:"from"`
	Size int `json:"size"`
	// Encoding is the compression undone, and Problem why the content is not whole
	// or not decoded.
	Encoding string `json:"encoding,omitzero"`
	Problem  string `json:"problem,omitzero"`
}

// Length is the number of bytes shown.
func (e *Excerpt) Length() int {
	if e.Content.Text != nil {
		return len(*e.Content.Text)
	}
	return len(e.Content.Base64)
}

// excerpt takes at most length bytes from an offset. It cuts between two
// characters when it can.
func excerpt(content []byte, from, length int) *Excerpt {
	e := &Excerpt{From: min(from, len(content)), Size: len(content)}
	part := content[e.From:]
	if len(part) > length {
		end := length
		for back := 0; back < utf8.UTFMax-1 && end > 1 && !utf8.RuneStart(part[end]); back++ {
			end--
		}
		if !utf8.RuneStart(part[end]) {
			end = length
		}
		part = part[:end]
	}
	if !isText(part) {
		e.Binary = fmt.Sprintf("binary data, starts with %x", part[:min(len(part), 16)])
		return e
	}
	e.Content = NewBytes(part)
	return e
}

// isText tells what can be read from what cannot. Old character sets are text
// although they are not valid UTF-8.
func isText(data []byte) bool {
	sample := data[:min(len(data), 4096)]
	if bytes.IndexByte(sample, 0) >= 0 {
		return false
	}
	odd := 0
	for _, c := range sample {
		if c < ' ' && !strings.ContainsRune("\t\n\r\f\x1b", rune(c)) || c == 0x7f {
			odd++
		}
	}
	return odd*50 <= len(sample)
}

// An Answer is an exchange just made, with the start of its response.
type Answer struct {
	Exchange
	Span *Span `json:"span,omitzero"`
	// RequestNotices are the anomalies of what was sent, ResponseNotices those of
	// what came back.
	RequestNotices  []Notice `json:"request_notices,omitempty"`
	ResponseNotices []Notice `json:"response_notices,omitempty"`
	Body            *Excerpt `json:"body,omitzero"`
	// Location is where a redirection leads: it is never followed. SetCookies are
	// the names of the cookies that the response sets.
	Location   string   `json:"location,omitzero"`
	SetCookies []string `json:"set_cookies,omitempty"`
	// Secrets are the names replaced by their values in what was sent, such as
	// {{e412.cookie}}. RequestBodySize is then the real one, to check a length.
	Secrets         []string `json:"secrets,omitempty"`
	RequestBodySize int64    `json:"request_body_size,omitzero"`
	// Hooks are those whose addresses are in the request, and MoreHooks how many are
	// left out.
	Hooks     []Hook `json:"hooks,omitempty"`
	MoreHooks int    `json:"more_hooks,omitzero"`
	// Reflections are the places, out of the excerpt, where a value sent comes
	// back.
	Reflections []Reflection `json:"reflections,omitempty"`
	// ReflectionsCut says what Reflections lacks, if anything.
	ReflectionsCut string `json:"reflections_cut,omitzero"`
}

// A Reflection is a value of the request found in the body of the response. The
// first ones come with what is around them.
type Reflection struct {
	Value  string `json:"value"`
	Offset int    `json:"offset"` // in the content of the body
	Around *Bytes `json:"around,omitzero"`
}

// A Sequence is a sequence with what became of it.
type Sequence struct {
	ID         string    `json:"id" mask:"-"`
	Actor      string    `json:"actor" mask:"-"`
	At         time.Time `json:"at"`
	Scheme     string    `json:"scheme" mask:"-"`
	Host       string    `json:"host" mask:"-"`
	Port       int       `json:"port"`
	Outcome    string    `json:"outcome" mask:"-"` // "running" while it runs, "unwritten" when its results wait to be recorded
	Error      string    `json:"error,omitzero"`
	DurationMS float64   `json:"duration_ms"`
	// WaitedMS is how long the rate held the sequence back.
	WaitedMS    float64      `json:"waited_ms,omitzero"`
	Connections []Connection `json:"connections"`
	Exchanges   []Answer     `json:"exchanges"`
	// NotDetailed is how many of the exchanges, the last ones, come without their
	// notices and their body.
	NotDetailed int `json:"not_detailed,omitzero"`
	// Hooks are those sent in no request that could be read, and MoreHooks how many
	// are left out.
	Hooks     []Hook `json:"hooks,omitempty"`
	MoreHooks int    `json:"more_hooks,omitzero"`
}

// A Connection is a connection with what became of its steps.
type Connection struct {
	ID       string     `json:"id"`
	Protocol string     `json:"protocol,omitzero" mask:"-"` // "h2", or absent for HTTP/1.1
	Remote   string     `json:"remote,omitzero"`
	TLS      *store.TLS `json:"tls,omitzero"`
	Outcome  string     `json:"outcome,omitzero" mask:"-"`
	Error    string     `json:"error,omitzero"`
	OpenMS   float64    `json:"open_ms,omitzero"` // to open it, TLS included
	// ReadyMS is when it was open, from the start of the sequence.
	ReadyMS *float64 `json:"ready_ms,omitzero"`
	Steps   []Step   `json:"steps"`
	// Exchanges are the identifiers of those of the connection.
	Exchanges []string `json:"exchanges,omitempty" mask:"-"`
	// Unparsed is how many bytes were sent in which no request was read, such as
	// those of a tunnel.
	Unparsed int64 `json:"unparsed,omitzero"`
	// Leftover is the start of what came after the last response asked for. The
	// whole is read with LeftoverExchange.
	Leftover         *Excerpt `json:"leftover,omitzero"`
	LeftoverExchange string   `json:"leftover_exchange,omitzero" mask:"-"`
}

// A Step is a step with what became of it.
type Step struct {
	Kind string `json:"kind" mask:"-"`
	store.StepDetail
	Outcome string `json:"outcome,omitzero" mask:"-"`
	Error   string `json:"error,omitzero"`
	// StartMS and EndMS count from the start of the sequence. They are absent for a
	// step that did not run, or that a crash hid.
	StartMS *float64 `json:"start_ms,omitzero"`
	EndMS   *float64 `json:"end_ms,omitzero"`
	Got     int      `json:"got,omitzero"`     // responses read
	Size    int64    `json:"size,omitzero"`    // bytes to send, of the listing for a request in HTTP/2
	Written *int64   `json:"written,omitzero"` // bytes sent, absent when unknown
	Writes  int      `json:"writes,omitzero"`
	// Those of HTTP/2: the stream opened, and what the step found. More than one
	// packet for the ends that a release sends is no single-packet attack.
	Stream uint32 `json:"stream,omitzero"`
	store.StepFinding
}

const (
	// answerBudget is what the bodies of an answer may take, about 500 tokens.
	answerBudget = 1600
	// minExcerpt is what each body gets however many there are.
	minExcerpt = 160
	// maxDetailed bounds the exchanges of an answer that come with their body.
	maxDetailed = 20
	// maxReflections bounds those of an answer, and maxAround those shown with
	// what is around them.
	maxReflections = 20
	maxAround      = 3
	// maxHooksShown bounds the hooks that come with an exchange.
	maxHooksShown = 10
	// maxValues bounds the values looked for in a page.
	maxValues = 200
)

// sequence loads what was recorded: the answer to a send is what a later read
// gives.
func (p *reader) sequence(ctx context.Context, id int64) (*Sequence, error) {
	stored, err := p.store.Sequence(ctx, id)
	if err != nil {
		return nil, wrap(err, sequenceID(id))
	}
	v := &Sequence{
		ID: sequenceID(id), Actor: stored.Actor, At: stored.At, Scheme: stored.Scheme, Host: stored.Host, Port: stored.Port,
		Outcome: stored.Outcome, Error: stored.Error, Connections: []Connection{}, Exchanges: []Answer{},
	}
	if stored.End.IsZero() && stored.Outcome == "" {
		v.Outcome = "running"
	} else if !stored.End.IsZero() {
		v.DurationMS = toMillis(stored.End.Sub(stored.At))
	}
	for _, c := range stored.Connections {
		connection := newConnection(c, stored)
		if c.Leftover != 0 {
			leftover, err := p.store.Leftover(ctx, c.Leftover)
			if err != nil {
				return nil, wrap(err, sequenceID(id))
			}
			if leftover != nil {
				connection.Leftover, connection.LeftoverExchange = p.leftoverExcerpt(leftover, 0, minExcerpt), exchangeID(c.Leftover)
			}
		}
		v.Connections = append(v.Connections, connection)
	}
	if v.Hooks, v.MoreHooks, err = p.hooksOf(ctx, store.HookFilter{Sequence: id, Loose: true}); err != nil {
		return nil, wrap(err, "")
	}
	spans, err := p.store.Spans(ctx, id)
	if err != nil {
		return nil, wrap(err, sequenceID(id))
	}
	v.NotDetailed = max(0, len(stored.Exchanges)-maxDetailed)
	budget := max(answerBudget/max(1, len(stored.Exchanges)), minExcerpt)
	for i, e := range stored.Exchanges {
		answer := Answer{Exchange: newExchange(e), Span: newSpan(spans[e.ID], stored.At)}
		if i < maxDetailed {
			if err := p.detail(ctx, &answer, e.ID, budget, 0); err != nil {
				return nil, wrap(err, exchangeID(e.ID))
			}
		}
		v.Exchanges = append(v.Exchanges, answer)
	}
	return v, nil
}

func newConnection(c store.Connection, s *store.Sequence) Connection {
	v := Connection{ID: c.Name, Remote: c.Remote, TLS: c.TLS, Outcome: c.Outcome, Error: c.Error, Steps: []Step{}, Unparsed: c.Unparsed}
	if c.Protocol == engine.ProtocolHTTP2 {
		v.Protocol = c.Protocol
	}
	if !c.Ready.IsZero() {
		ready := toMillis(c.Ready.Sub(s.At))
		v.OpenMS, v.ReadyMS = toMillis(c.Ready.Sub(c.Dialed)), &ready
	}
	for _, t := range c.Steps {
		step := Step{Kind: t.Kind, StepDetail: t.Detail, Outcome: t.Outcome, Error: t.Error, Got: t.Responses, Size: t.Size, Writes: t.Writes, Stream: t.Stream, StepFinding: t.Found}
		if !t.Start.IsZero() {
			start, end := toMillis(t.Start.Sub(s.At)), toMillis(t.End.Sub(s.At))
			step.StartMS, step.EndMS = &start, &end
		}
		if t.Size > 0 && t.Written >= 0 {
			step.Written = &t.Written
		}
		v.Steps = append(v.Steps, step)
	}
	for _, e := range s.Exchanges {
		if e.Connection == c.ID {
			v.Exchanges = append(v.Exchanges, exchangeID(e.ID))
		}
	}
	return v
}

func (v *reader) leftoverExcerpt(l *store.Leftover, from, length int) *Excerpt {
	data, _ := v.leftover(l)
	e := excerpt(data, from, length)
	if kept := int64(len(l.Bytes)); l.Size > kept {
		e.Problem = fmt.Sprintf("only the first %d of %d bytes were kept", kept, l.Size)
	}
	return e
}

// detail adds the notices and a part of the body: all of it when it is short, else
// from an offset.
func (p *reader) detail(ctx context.Context, a *Answer, id int64, budget, from int) error {
	a.Reflections, a.ReflectionsCut = nil, ""
	responses, err := p.store.Responses(ctx, id)
	if err != nil {
		return err
	}
	resp := final(responses)
	req, err := p.request(ctx, id, resp)
	if err == nil {
		a.RequestNotices = p.notices(req)
		var replaced bool
		if a.Secrets, replaced, err = p.named(ctx, id); err != nil {
			return err
		}
		if a.Hooks, a.MoreHooks, err = p.hooksOf(ctx, store.HookFilter{Exchange: id}); err != nil {
			return err
		}
		if replaced {
			a.RequestBodySize = req.size - int64(len(req.head()))
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if resp == nil {
		return nil
	}
	a.ResponseNotices = p.notices(resp)
	if locations := resp.Lookup("Location"); len(locations) > 0 {
		to := string(p.text(locations[0].Value.Bytes, false))
		if a.Location = to; len(to) > maxLocation {
			a.Location = fmt.Sprintf("%s...(%d more bytes)", strings.ToValidUTF8(to[:maxLocation], ""), len(to)-maxLocation)
		}
	}
	for _, h := range resp.Lookup("Set-Cookie") {
		name, _, _ := strings.Cut(h.Value.String(), "=")
		if name = strings.TrimSpace(name); len(a.SetCookies) < maxSetCookies && !slices.Contains(a.SetCookies, name) {
			a.SetCookies = append(a.SetCookies, string(p.text([]byte(name), false)))
		}
	}
	content, encoding, problem := p.body(resp)
	if len(content) == 0 {
		return nil
	}
	if from > len(content)-budget {
		from = max(0, len(content)-budget) // nothing is gained by showing less
	}
	for from > 0 && !utf8.RuneStart(content[from]) {
		from--
	}
	a.Body = excerpt(content, from, budget)
	a.Body.Encoding, a.Body.Problem = encoding, problem
	if req != nil && a.Body.Binary == "" && a.Body.Length() < len(content) {
		a.Reflections, a.ReflectionsCut = reflections(p.sentValues(req), content, from, from+a.Body.Length())
	}
	return nil
}

const (
	maxLocation   = 400
	maxSetCookies = 20
)

// reflections finds the values that the part shown does not have, once each. cut
// says what is left out.
func reflections(values []string, content []byte, start, end int) (all []Reflection, cut string) {
	const around = 40
	var problems []string
	if n := len(values) - maxValues; n > 0 {
		problems = append(problems, fmt.Sprintf("%d of the values sent were not looked for", n))
		values = values[:maxValues]
	}
	more := 0
	for _, value := range values {
		if bytes.Contains(content[start:end], []byte(value)) {
			continue
		}
		at := bytes.Index(content, []byte(value))
		if at < 0 {
			continue
		}
		if len(all) == maxReflections {
			more++
			continue
		}
		r := Reflection{Value: value, Offset: at}
		if len(all) < maxAround {
			end := min(at+len(value), at+4*around)
			part := NewBytes(content[max(at-around, 0):min(end+around, len(content))])
			r.Around = &part
		}
		all = append(all, r)
	}
	if more > 0 {
		problems = append(problems, fmt.Sprintf("%d more values are reflected", more))
	}
	return all, strings.Join(problems, "; ")
}

// minReflected is the length from which a value found in a page means something.
const minReflected = 4

// sentValues returns the values of the query, the cookies, and the form or the
// JSON object of a request, as given and decoded: a page shows one or the other.
//
// For an agent, a secret is its label, in the request as in the page.
func (v *reader) sentValues(m *message) []string {
	req := parseRequest(v.head(m), m.listed())

	var values []string
	add := func(value string) {
		if len(value) >= minReflected && !slices.Contains(values, value) {
			values = append(values, value)
		}
	}
	form := func(fields string) {
		for field := range strings.SplitSeq(fields, "&") {
			_, value, _ := strings.Cut(field, "=")
			add(value)
			add(unescape(value))
		}
	}
	path := req.Target.String()
	if line, _, _ := bytes.Cut(req.Raw, []byte("\n")); !m.listed() {
		path = ""
		if parts := strings.Fields(string(line)); len(parts) > 1 {
			path = parts[1]
		}
	}
	if _, query, found := strings.Cut(path, "?"); found {
		form(query)
	}
	for _, h := range req.Lookup("Cookie") {
		for cookie := range strings.SplitSeq(h.Value.String(), ";") {
			_, value, _ := strings.Cut(cookie, "=")
			add(value)
			add(unescape(value))
		}
	}
	body, _, _ := v.body(m)
	if len(body) > answerBudget*10 {
		return values // an upload, not parameters
	}
	var fields map[string]any
	if json.Unmarshal(body, &fields) == nil {
		names := make([]string, 0, len(fields))
		for name := range fields {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			if value, ok := fields[name].(string); ok {
				add(value)
			}
		}
	} else if isText(body) {
		form(string(body))
	}
	return values
}

// unescape decodes %41 and +, and leaves what is malformed.
func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '+':
			b.WriteByte(' ')
		case s[i] == '%' && i+2 < len(s):
			if n, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(n))
				i += 2
				continue
			}
			fallthrough
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}
