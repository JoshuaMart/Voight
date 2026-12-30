package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/scope"
	"github.com/JoshuaMart/voight/internal/store"
)

// A Target is where connections go. What the bytes say does not change it.
type Target struct {
	Scheme string `json:"scheme"`
	Host   string `json:"host"`
	Port   int    `json:"port,omitzero"` // the default of the scheme when 0
}

// A Field is a header.
type Field struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// A SendRequest is one send and one read. It has two forms: Target and Raw send
// the bytes as given; Method, URL, Headers and Body write a well-formed request.
type SendRequest struct {
	Target *Target `json:"target,omitzero"`
	Raw    *Bytes  `json:"raw,omitzero"`

	Method  string  `json:"method,omitzero"`
	URL     string  `json:"url,omitzero"`
	Headers []Field `json:"headers,omitzero"`
	Body    *Bytes  `json:"body,omitzero"`

	// Base64 says that the text of Raw or Body is in base64.
	Base64 bool `json:"base64,omitzero"`

	// Protocol is "http/1.1", the default, or "h2". In HTTP/2, the headers are fields
	// with their names in lower case, and Raw is a listing: see [engine.List].
	Protocol string `json:"protocol,omitzero"`

	// Responses is how many to wait for, 1 by default.
	Responses int `json:"responses,omitzero"`
	// TimeoutMS bounds the opening of the connection, then the read, 10 seconds each by
	// default. The opening has one second at least.
	TimeoutMS int64 `json:"timeout_ms,omitzero"`
	// Literal sends the names that a value replaces, such as {{e412.cookie}},
	// {{bob.cookie}} or {{oob.http}}, as they are.
	Literal bool `json:"literal,omitzero"`
}

// Asks implements [Asker].
func (r SendRequest) Asks() (about, what string) {
	var w words
	if raw, err := r.Raw.plain(r.Base64); err == nil {
		r.Raw = raw
	}
	if r.Raw != nil {
		w.add("raw %s", requestLine(r.Raw, r.Protocol))
	} else {
		w.add("%s", strings.TrimSpace(r.Method+" "+brief(r.URL)))
	}
	if r.Target != nil {
		w.add("to %s", addressOf(r.Target))
	}
	if r.Protocol != "" {
		w.add("over %s", spoken(r.Protocol))
	}
	w.flag("base64", r.Base64)
	w.flag("literal", r.Literal)
	w.reads(r.Responses, r.TimeoutMS)
	return "", w.String()
}

// A SequenceRequest is one or several connections with their steps.
type SequenceRequest struct {
	Target      Target              `json:"target"`
	Connections []ConnectionRequest `json:"connections"`
	// TimeoutMS bounds the whole, 30 seconds by default.
	TimeoutMS int64 `json:"timeout_ms,omitzero"`
	// Literal is as in a [SendRequest].
	Literal bool `json:"literal,omitzero"`
}

// Asks implements [Asker].
func (r SequenceRequest) Asks() (about, what string) {
	var w words
	w.add("to %s", addressOf(&r.Target))
	w.add("%s", many(len(r.Connections), "connection"))
	sends := 0
	for _, c := range r.Connections {
		for _, step := range c.Steps {
			switch {
			case step.Send != nil, len(step.Frames) > 0:
				sends++
			case step.Request != nil:
				sends += max(step.Request.Times, 1)
			}
		}
	}
	w.add("%s", many(sends, "send"))
	if r.TimeoutMS > 0 {
		w.add("timeout %s", millis(r.TimeoutMS))
	}
	w.flag("literal", r.Literal)
	return "", w.String()
}

// A ConnectionRequest is the plan of one connection.
type ConnectionRequest struct {
	ID string `json:"id"`
	// Protocol is as in a [SendRequest].
	Protocol string        `json:"protocol,omitzero"`
	Steps    []StepRequest `json:"steps"`
}

// A StepRequest has exactly one field.
type StepRequest struct {
	Send    *SendStep  `json:"send,omitzero"`
	Read    *ReadStep  `json:"read,omitzero"`
	Sleep   *int64     `json:"sleep,omitzero"` // milliseconds
	Signal  *string    `json:"signal,omitzero"`
	Wait    *NamedStep `json:"wait,omitzero"`
	Barrier *NamedStep `json:"barrier,omitzero"`
	Close   *bool      `json:"close,omitzero"`
	// Those of a connection in HTTP/2.
	Request *RequestStep `json:"request,omitzero"`
	Release *ReleaseStep `json:"release,omitzero"`
	Frames  []FrameStep  `json:"frames,omitzero"`
}

// A SendStep writes bytes, cut at the offsets of Split with a pause at each.
type SendStep struct {
	Text   *string `json:"text,omitzero"`
	Base64 []byte  `json:"base64,omitzero"`
	Split  []int   `json:"split,omitzero"`
	GapMS  int64   `json:"gap_ms,omitzero"`
}

// A ReadStep waits for complete responses.
type ReadStep struct {
	Responses int   `json:"responses"`
	TimeoutMS int64 `json:"timeout_ms,omitzero"`
}

var errNoBase64 = invalid(`"base64" says how "raw" or "body" is written: give one`)

const defaultReadTimeout = 10 * time.Second

// minOpening is what the opening of a connection gets however short the timeout is: one
// of a few milliseconds is there to measure the answer.
const minOpening = time.Second

// sendMargin is what a plain send may take to write, beside its opening and its read.
const sendMargin = 30 * time.Second

// maxTimeout keeps the milliseconds far from an overflow.
const maxTimeout = int64(24 * time.Hour / time.Millisecond)

func millis(ms int64) time.Duration { return time.Duration(min(ms, maxTimeout)) * time.Millisecond }

// Send sends one request, or the bytes given for one, and reads the answer.
//
// A request made from a URL gets the headers of the project, those of a browser until the
// owner says otherwise: with a Host alone, some sites refuse what they give to anybody.
func (s *Service) Send(ctx context.Context, actor string, r SendRequest) (answer *Sequence, err error) {
	inside, p, done, err := enter(ctx, s, actor, &answer, &err)
	if err != nil {
		return nil, err
	}
	defer done()
	defaults, err := DefaultHeaders(p.currentSettings().Headers)
	if err != nil {
		return nil, err
	}
	target, step, err := r.build(defaults)
	if err != nil {
		return nil, err
	}
	if r.Responses < 0 || r.TimeoutMS < 0 {
		return nil, errPositive
	}
	// In HTTP/2, a length is written beside a Transfer-Encoding too.
	framed := named(r.Headers, "Content-Length") || r.Protocol != engine.ProtocolHTTP2 && named(r.Headers, "Transfer-Encoding")
	return s.play(inside, ctx, p, actor, plan{literal: r.Literal, fit: r.Raw == nil && !framed}, readOnce(target.engine(), r.Protocol, step, r.Responses, r.TimeoutMS))
}

func (r *SendRequest) build(defaults []Field) (Target, engine.Step, error) {
	structured := r.Method != "" || r.URL != "" || len(r.Headers) > 0 || r.Body != nil
	switch {
	case !knownProtocol(r.Protocol):
		return Target{}, nil, errProtocol
	case r.Base64 && r.Raw == nil && r.Body == nil:
		return Target{}, nil, errNoBase64
	case r.Raw != nil && structured:
		return Target{}, nil, invalid("give raw bytes with a target, or a method, a URL, headers and a body, not both")
	case r.Raw != nil && r.Target == nil:
		return Target{}, nil, invalid("raw bytes need a target: scheme, host and port")
	case r.Raw != nil:
		data, err := r.Raw.decoded(r.Base64)
		if err != nil {
			return Target{}, nil, invalid("raw: %s", err)
		}
		step, err := rawStep(data, r.Protocol)
		return *r.Target, step, err
	case r.URL == "":
		return Target{}, nil, invalid("give a URL, or raw bytes with a target")
	}
	target, authority, path, err := splitURL(r.URL)
	if err != nil {
		return Target{}, nil, err
	}
	if r.Target != nil {
		target = *r.Target // a request for a host sent to another
	}
	var body []byte
	if r.Body != nil {
		if body, err = r.Body.decoded(r.Base64); err != nil {
			return Target{}, nil, invalid("body: %s", err)
		}
	}
	method := r.Method
	if method == "" {
		method = "GET"
		if len(body) > 0 {
			method = "POST"
		}
	}
	headers := withDefaults(defaults, r.Headers)
	if r.Protocol == engine.ProtocolHTTP2 {
		return target, engine.Submit{Fields: streamFields(method, target.Scheme, authority, path, headers, body), Body: body}, nil
	}
	var fields []engine.Field
	if !named(headers, "Host") {
		fields = append(fields, engine.Field{Name: "Host", Value: authority})
	}
	for _, h := range headers {
		fields = append(fields, engine.Field(h))
	}
	return target, engine.Send{Data: engine.BuildRequest(method, path, fields, body)}, nil
}

// splitURL reads a URL without decoding nor cleaning anything: what follows the
// authority is the target of the request, byte for byte.
func splitURL(url string) (target Target, authority, path string, err error) {
	scheme, rest, found := strings.Cut(url, "://")
	scheme = strings.ToLower(scheme)
	if !found || scheme != engine.SchemeHTTP && scheme != engine.SchemeHTTPS {
		return target, "", "", invalid("%q is not a URL that starts with http:// or https://", url)
	}
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	authority, path = rest[:end], rest[end:]
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if strings.Contains(authority, "@") {
		return target, "", "", invalid("the URL holds credentials: give them in a header")
	}
	target, err = ParseTarget(scheme + "://" + authority)
	return target, authority, path, err
}

// ParseTarget reads a target written as scheme://host:port.
func ParseTarget(s string) (Target, error) {
	scheme, authority, _ := strings.Cut(s, "://")
	t := Target{Scheme: strings.ToLower(scheme), Host: strings.TrimSuffix(authority, "/")}
	port := ""
	if i := strings.LastIndexByte(t.Host, ':'); i > strings.LastIndexByte(t.Host, ']') {
		t.Host, port = t.Host[:i], t.Host[i+1:]
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return t, invalid("%q is not a port", port)
		}
		t.Port = int(n)
	}
	t.Host = strings.TrimSuffix(strings.TrimPrefix(t.Host, "["), "]")
	if t.Scheme != engine.SchemeHTTP && t.Scheme != engine.SchemeHTTPS || t.Host == "" || strings.ContainsAny(t.Host, "/?#@ []") {
		return t, invalid("%q is not a target such as https://lab.test:8443", s)
	}
	return t, nil
}

func (t Target) engine() engine.Target {
	target := engine.Target{Scheme: t.Scheme, Host: t.Host, Port: t.Port}
	if target.Port == 0 && t.Scheme == engine.SchemeHTTP {
		target.Port = 80
	} else if target.Port == 0 {
		target.Port = 443
	}
	return target
}

// Sequence plays a sequence.
func (s *Service) Sequence(ctx context.Context, actor string, r SequenceRequest) (*Sequence, error) {
	sequence := engine.Sequence{Target: r.Target.engine(), Timeout: millis(r.TimeoutMS)}
	written := map[[2]int]bool{}
	for n, c := range r.Connections {
		if !knownProtocol(c.Protocol) {
			return nil, errProtocol
		}
		connection := engine.Connection{ID: c.ID, Protocol: c.Protocol}
		for i, step := range c.Steps {
			built, err := step.build(r.Target)
			if err != nil {
				return nil, invalid("connection %q, step %d: %s", c.ID, i, err)
			}
			if step.Request != nil && step.Request.Raw == nil && !named(step.Request.Headers, "Content-Length") {
				for k := range built {
					written[[2]int{n, len(connection.Steps) + k}] = true
				}
			}
			if connection.Steps = append(connection.Steps, built...); len(built) > 1 && len(connection.Steps) > maxSteps {
				return nil, invalid("connection %q has more than %d steps", c.ID, maxSteps)
			}
		}
		sequence.Connections = append(sequence.Connections, connection)
	}
	return s.run(ctx, actor, plan{literal: r.Literal, written: written}, sequence)
}

func (r *StepRequest) build(target Target) ([]engine.Step, error) {
	var steps []engine.Step
	if r.Send != nil {
		data, err := Bytes{Text: r.Send.Text, Base64: r.Send.Base64}.Data()
		if err != nil {
			return nil, err
		}
		steps = append(steps, engine.Send{Data: data, Split: r.Send.Split, Gap: millis(r.Send.GapMS)})
	}
	if r.Read != nil {
		steps = append(steps, engine.Read{Responses: r.Read.Responses, Timeout: millis(r.Read.TimeoutMS)})
	}
	if r.Sleep != nil {
		steps = append(steps, engine.Sleep{Duration: millis(*r.Sleep)})
	}
	if r.Signal != nil {
		steps = append(steps, engine.Signal{Name: *r.Signal})
	}
	if r.Wait != nil {
		steps = append(steps, engine.Wait{Name: r.Wait.Name, Timeout: millis(r.Wait.TimeoutMS)})
	}
	if r.Barrier != nil {
		steps = append(steps, engine.Barrier{Name: r.Barrier.Name, Timeout: millis(r.Barrier.TimeoutMS)})
	}
	if r.Close != nil && *r.Close {
		steps = append(steps, engine.Close{})
	}
	if r.Release != nil {
		steps = append(steps, r.Release.build())
	}
	if len(r.Frames) > 0 {
		frames, err := buildFrames(r.Frames)
		if err != nil {
			return nil, err
		}
		steps = append(steps, frames)
	}
	if r.Request != nil {
		built, err := r.Request.build(target)
		if err != nil || len(steps) == 0 {
			return built, err
		}
		steps = append(steps, built...)
	}
	if len(steps) != 1 {
		return nil, errors.New("a step is one of send, read, sleep, signal, wait, barrier, and close: true, or in h2 one of request, release and frames")
	}
	return steps, nil
}

// A plan is what a sequence is for.
type plan struct {
	base    int64  // the exchange it replays, or 0
	as      string // the identity that the replay was asked as, or empty
	changed string // what the replay changed outside of its address
	literal bool   // the names that a value replaces go as they are
	given   given  // which ones do not
	fit     bool   // the length of its one request follows the values of secrets
	// written has the connection and the step of the requests of a sequence whose
	// length does too: Voight wrote it.
	written map[[2]int]bool
	// renew are the hooks whose addresses are in the bytes replayed: each gets a new
	// one. mark is in the names that Voight wrote there itself, for an identity.
	renew []store.Hook
	mark  string
	// placed is the value that a series tries: its names are replaced there too.
	placed *edit.Placed
	// until ends the wait for the rate with [errLate], unless it is zero.
	until time.Time
	// unsent is true when the bytes replayed have names of hooks that nothing sent, since
	// the scope refused them.
	unsent bool
}

// run checks the scope, records the sequence, plays it, and records what
// happened. Everything that Voight sends on its own goes through it.
func (s *Service) run(ctx context.Context, actor string, how plan, sequence engine.Sequence) (answer *Sequence, err error) {
	inside, p, done, err := enter(ctx, s, actor, &answer, &err)
	if err != nil {
		return nil, err
	}
	defer done()
	return s.play(inside, ctx, p, actor, how, sequence)
}

// play is run for an operation that has the project already. caller is the
// context without the end of the project.
func (s *Service) play(ctx, caller context.Context, p *reader, actor string, how plan, sequence engine.Sequence) (answer *Sequence, err error) {
	if err := sequence.Check(); err != nil {
		return nil, invalid("%s", strings.TrimPrefix(err.Error(), "engine: "))
	}
	// A send that is refused makes no hook: its record has the names of those.
	host := scope.Host(sequence.Target.Host)
	reason := p.refusal(host)
	f := p.filler(ctx, host, how)
	f.counting, f.asText = true, reason != ""
	filled, templates, err := f.fill(sequence)
	if err != nil {
		return nil, err
	}
	if len(f.places) > 0 {
		if f.hooks, err = p.register(ctx, actor, f.places); err != nil {
			return nil, err
		}
		f.counting = false
		if filled, templates, err = f.fill(sequence); err != nil {
			return nil, err
		}
	}
	f.place(how.placed)
	sequence = filled
	plan := store.Plan{
		Base: how.base, As: how.as, Changed: how.changed, Call: callOf(ctx), Templates: templates, Hooks: f.hooks,
		Actor: actor, Scheme: sequence.Target.Scheme, Host: host, Port: sequence.Target.Port,
		Connections: sequence.Connections,
	}
	if reason != "" {
		id, err := p.store.Refuse(plan, reason)
		if err != nil {
			return nil, wrap(err, "")
		}
		return nil, p.notSent(id, reason)
	}
	waiting, stopWaiting := ctx, func() {}
	if !how.until.IsZero() {
		waiting, stopWaiting = context.WithDeadlineCause(ctx, how.until, errLate)
	}
	waited, err := p.limiter.Reserve(waiting, plan.Host, countRequests(sequence.Connections))
	stopWaiting()
	if err != nil {
		return nil, stopped(err)
	}

	// The host may have failed while this one waited. Nothing is recorded, as for a caller
	// that leaves meanwhile: what is recorded has the names of its hooks, or was sent.
	if reason := p.stopReason(plan.Host); reason != "" {
		return nil, &Error{Kind: KindNotSent, Message: "not sent: " + reason, Exchanges: []string{}}
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	recording, err := p.store.Begin(plan, func(err error) {
		cancel(fmt.Errorf("the sequence was stopped, its record cannot be written: %w", err))
	})
	if err != nil {
		return nil, &Error{Kind: KindInternal, Message: "nothing was sent, the record cannot be written: " + err.Error()}
	}
	if len(plan.Hooks) > 0 {
		p.gatherer.hurry()
	}
	sequence.Observer = recording
	result, runErr := engine.Run(ctx, s.Dial, sequence)
	// A connection that was cut while it opened only says that it was: the reason is here.
	var cut *Error
	if result == nil && errors.Is(runErr, context.Canceled) && errors.As(context.Cause(ctx), &cut) {
		if failed, ok := errors.AsType[*engine.DialError](runErr); ok {
			failed.Err = cut
		}
	}
	if err := recording.Finish(result, runErr); err != nil {
		what := "ran"
		if result == nil {
			what = "sent nothing"
		}
		return nil, &Error{Kind: KindInternal, left: result != nil, Message: fmt.Sprintf(
			"%s %s, but its results cannot be written: %s. They are kept and written as soon as possible: read %[1]s later. Nothing else is sent meanwhile",
			sequenceID(recording.ID()), what, err)}
	}
	if cut != nil {
		return nil, cut
	}
	if result == nil {
		failed := p.notSent(recording.ID(), strings.TrimPrefix(runErr.Error(), "engine: "))
		if unreachable(runErr) && ctx.Err() == nil {
			p.stopper.Failed(plan.Host, failedAs(failed, "no connection"))
			if known, ok := errors.AsType[*Error](failed); ok {
				if reason := p.stopReason(plan.Host); reason != "" {
					known.Message += ". Now stopped: " + reason
				} else if warning := p.stopWarning(plan.Host); warning != "" {
					known.Message += "; " + warning
				}
			}
		}
		return nil, failed
	}
	// A project that closes, or a caller that left, does not prevent the answer.
	caller = context.WithoutCancel(caller)
	if err := p.learn(caller); err != nil { // the answer may have new secrets
		return nil, afterSend(err)
	}
	answer, err = p.sequence(caller, recording.ID())
	if err != nil {
		return nil, afterSend(err)
	}
	for i := range answer.Exchanges {
		switch e := &answer.Exchanges[i]; {
		case failure(&e.Exchange) != "":
			p.stopper.Failed(plan.Host, e.ID+": "+failure(&e.Exchange))
		case e.Status != 0 && e.Status < 500:
			p.stopper.Answered(plan.Host)
		}
	}
	answer.Stopped, answer.Warning = p.stopReason(plan.Host), p.stopWarning(plan.Host)
	answer.WaitedMS = toMillis(waited)
	return answer, nil
}

// failure says how an exchange shows that its host is in trouble, or is empty: no answer
// although the request left, a server that cannot answer, or one that asks to slow down.
// A 500 is no sign of it: a test gets one from a program that works.
func failure(e *Exchange) string {
	switch {
	case slices.Contains(troubles, e.Status):
		return strconv.Itoa(e.Status)
	case e.Status != 0 || e.NotSent != "":
		return ""
	}
	switch engine.Outcome(e.Outcome) {
	case engine.OutcomeTimeout, engine.OutcomeClosed, engine.OutcomeReset, engine.OutcomeFailed:
		return "no answer"
	}
	return "" // it was stopped, or left unread
}

var troubles = []int{http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout}

// unreachable reports whether a connection failed because of the target.
func unreachable(err error) bool {
	_, dialed := errors.AsType[*engine.DialError](err)
	return dialed && !errors.Is(err, engine.ErrNoHTTP2) && !errors.Is(err, errOwnAddress) && !errors.Is(err, context.Canceled)
}

// failedAs names what was recorded of a failure.
func failedAs(err error, what string) string {
	if known, ok := errors.AsType[*Error](err); ok && len(known.Exchanges) > 0 {
		return known.Exchanges[0] + ": " + what
	}
	return what
}

// stopReason is why nothing goes to a host that failed too many times in a row, or empty.
func (p *project) stopReason(host string) string {
	failures := p.stopper.Stopped(host)
	if failures == nil {
		return ""
	}
	times := "once"
	if n := len(failures); n > 1 {
		times = fmt.Sprintf("%d times in a row", n)
	}
	return fmt.Sprintf("%s failed %s (%s), and the project stops a host there. Only the owner says when to go on. Then set the number again: configure --stop-after %d",
		host, times, strings.Join(failures, ", "), len(failures))
}

// stopWarning says that one more failure stops a host, or is empty.
func (p *project) stopWarning(host string) string {
	failures := p.stopper.Near(host)
	if failures == nil {
		return ""
	}
	next := "send a request that worked before anything new"
	if worked, err := p.store.Search(context.Background(), store.Filter{Host: scope.Host(host), Status: []store.Range{{Min: 1, Max: 499}}}, 1); err == nil && len(worked) == 0 {
		next = "nothing has ever worked there, so any other request may be that one"
	}
	return fmt.Sprintf("one more failure in a row stops %s (so far %s): %s", host, strings.Join(failures, ", "), next)
}

// outside reports whether the scope refuses a host. One that is stopped is still in scope.
func (p *project) outside(host string) bool { return !p.currentSettings().scope().Contains(host) }

// refusal is why nothing goes to a host, or empty: the scope, or its failures.
func (p *project) refusal(host string) string {
	if hosts := p.currentSettings().scope(); !hosts.Contains(host) {
		return hosts.Refusal(host)
	}
	return p.stopReason(host)
}

// notSent is the error for a sequence that sent nothing, with the exchanges
// recorded for it.
func (p *project) notSent(sequence int64, reason string) error {
	e := &Error{Kind: KindNotSent, Message: "not sent: " + reason, Exchanges: []string{}}
	recorded, err := p.store.Sequence(context.Background(), sequence)
	if err != nil {
		return wrap(err, "")
	}
	for _, exchange := range recorded.Exchanges {
		e.Exchanges = append(e.Exchanges, exchangeID(exchange.ID))
	}
	return e
}

// errLate is a wait for the rate that goes past the end of its call.
var errLate = &Error{Kind: KindStopped, Message: "nothing was sent: the call has no time left for the rate"}

func stopped(err error) error {
	var known *Error
	if errors.As(err, &known) {
		return known
	}
	return &Error{Kind: KindStopped, Message: "nothing was sent: " + err.Error()}
}

// countRequests is what a sequence costs to the rate.
func countRequests(connections []engine.Connection) int {
	count := 0
	for _, c := range connections {
		var data []byte
		for _, step := range c.Steps {
			switch step := step.(type) {
			case engine.Send:
				data = append(data, step.Data...)
			case engine.Submit:
				count++
			case engine.Frames:
				for _, f := range step.Frames {
					data = f.Append(data)
				}
			}
		}
		if c.Protocol == engine.ProtocolHTTP2 {
			parts, _ := engine.ReadStreams(data)
			count += len((&engine.StreamTranscript{Sent: parts}).Read().Exchanges)
			continue
		}
		requests, _ := engine.ParseRequests(data)
		count += len(requests)
	}
	return count
}
