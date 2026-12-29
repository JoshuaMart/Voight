package service

import (
	"context"
	"time"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/store"
)

// A SequencesRequest asks for the sequences that do more than one request and one read.
// The others are lines of the history.
type SequencesRequest struct {
	Actor string `json:"actor,omitzero"`
	// Before keeps the sequences older than this one, to read on.
	Before string `json:"before,omitzero"`
	Limit  int    `json:"limit,omitzero"` // 30 by default
}

// maxSequences bounds the sequences of an answer.
const maxSequences = 500

// Asks implements [Asker].
func (r SequencesRequest) Asks() (about, what string) {
	var w words
	w.value("actor", r.Actor)
	w.value("before", r.Before)
	w.number("limit", int64(r.Limit))
	return "", w.String()
}

// Sequences are those found, the last ones first.
type Sequences struct {
	Sequences []Played `json:"sequences"`
	// Before is what to give to read on, when there are more.
	Before string `json:"before,omitzero" mask:"-"`
}

// A Played is a sequence without its steps and its exchanges. A read of its identifier
// has them.
type Played struct {
	ID          string    `json:"id" mask:"-"`
	Actor       string    `json:"actor" mask:"-"`
	At          time.Time `json:"at"`
	Scheme      string    `json:"scheme" mask:"-"`
	Host        string    `json:"host" mask:"-"`
	Port        int       `json:"port"`
	Outcome     string    `json:"outcome" mask:"-"` // as in a [Sequence]
	DurationMS  float64   `json:"duration_ms"`
	Connections int       `json:"connections"`
	Exchanges   int       `json:"exchanges"`
	// Statuses counts the exchanges by status. 0 stands for no response.
	Statuses map[int]int `json:"statuses,omitempty"`
}

// Sequences finds sequences.
func (s *Service) Sequences(ctx context.Context, actor string, r SequencesRequest) (answer *Sequences, err error) {
	if r.Limit < 0 || r.Limit > maxSequences {
		return nil, invalid("the limit is from 1 to %d", maxSequences)
	}
	f := store.PlayedFilter{Actor: r.Actor}
	if r.Before != "" {
		kind, id, err := parseID(r.Before)
		if err != nil || kind != 's' {
			return nil, invalid("%q is not a sequence such as s7", r.Before)
		}
		f.Before = id
	}
	limit := r.Limit
	if limit == 0 {
		limit = defaultLimit
	}
	ctx, v, done, err := enter(ctx, s, actor, &answer, &err)
	if err != nil {
		return nil, err
	}
	defer done()
	found, err := v.store.Played(ctx, f, limit+1)
	if err != nil {
		return nil, wrap(err, "")
	}
	answer = &Sequences{Sequences: []Played{}}
	if len(found) > limit {
		found = found[:limit]
		answer.Before = sequenceID(found[limit-1].ID)
	}
	for _, p := range found {
		line := Played{
			ID: sequenceID(p.ID), Actor: p.Actor, At: p.At, Scheme: p.Scheme, Host: p.Host, Port: p.Port,
			Outcome: p.Outcome, Connections: p.Connections, Exchanges: p.Exchanges, Statuses: p.Statuses,
		}
		if !p.End.IsZero() {
			line.DurationMS = toMillis(p.End.Sub(p.At))
		} else if line.Outcome == "" {
			line.Outcome = "running"
		}
		answer.Sequences = append(answer.Sequences, line)
	}
	return answer, nil
}

// A Span places an exchange in its sequence, in milliseconds from the start. A time
// that is unknown is absent.
type Span struct {
	SendingMS   *float64 `json:"sending_ms,omitzero"`
	SentMS      *float64 `json:"sent_ms,omitzero"` // the last byte of the request
	AnsweringMS *float64 `json:"answering_ms,omitzero"`
	AnsweredMS  *float64 `json:"answered_ms,omitzero"` // the last byte of the response
}

func newSpan(s store.Span, start time.Time) *Span {
	since := func(at time.Time) *float64 {
		if at.IsZero() {
			return nil
		}
		ms := toMillis(at.Sub(start))
		return &ms
	}
	v := Span{since(s.RequestStart), since(s.RequestEnd), since(s.ResponseStart), since(s.ResponseEnd)}
	if v == (Span{}) {
		return nil
	}
	return &v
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
	WaitedMS float64 `json:"waited_ms,omitzero"`
	// Stopped is why nothing more goes to the host, once the sequence or one beside it
	// was a failure too many. Only the answer to a send has it.
	Stopped string `json:"stopped,omitzero" mask:"-"`
	// Warning says that one more failure in a row stops the host. Only the answer to a send
	// has it.
	Warning     string       `json:"warning,omitzero" mask:"-"`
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
