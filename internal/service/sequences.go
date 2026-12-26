package service

import (
	"context"
	"time"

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
	ctx, v, release, err := s.useFor(ctx, actor)
	if err != nil {
		return nil, err
	}
	defer release()
	defer show(v, &answer, &err)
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
