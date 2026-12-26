package service

import (
	"strings"
	"testing"
)

func TestSequences(t *testing.T) {
	s := newTest(t)
	l := newScript(t, func(string) string { return response("", "hello") })
	const text = "GET /race HTTP/1.1\r\nHost: x\r\n\r\n"
	first, last, pause := text[:len(text)-1], text[len(text)-1:], int64(20)
	race := func(id string) ConnectionRequest {
		return ConnectionRequest{ID: id, Steps: []StepRequest{
			{Send: &SendStep{Text: &first}}, {Sleep: &pause}, {Barrier: &NamedStep{Name: "all"}}, {Send: &SendStep{Text: &last}}, {Read: &ReadStep{Responses: 1, TimeoutMS: 5000}},
		}}
	}
	list := func(r SequencesRequest) (ids []string, answer *Sequences) {
		t.Helper()
		answer, err := s.Sequences(t.Context(), Owner, r)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range answer.Sequences {
			ids = append(ids, p.ID)
		}
		return ids, answer
	}
	mustSend(t, s, rawRequest(l.Target, text)) // s1, a line of the history
	if ids, _ := list(SequencesRequest{}); len(ids) > 0 {
		t.Errorf("got %q", ids)
	}
	var played *Sequence
	for _, actor := range []string{Owner, "agent:a", Owner} {
		var err error
		if played, err = s.Sequence(t.Context(), actor, SequenceRequest{Target: l.Target, Connections: []ConnectionRequest{race("a"), race("b")}}); err != nil {
			t.Fatal(err)
		}
	}
	ids, answer := list(SequencesRequest{Limit: 2})
	if strings.Join(ids, " ") != "s4 s3" || answer.Before != "s3" {
		t.Errorf("got %q before %s", ids, answer.Before)
	}
	if p := answer.Sequences[0]; p.Outcome != "complete" || p.Connections != 2 || p.Exchanges != 2 || p.Statuses[200] != 2 || p.DurationMS < 20 || p.Actor != Owner {
		t.Errorf("got %+v", p)
	}
	if ids, answer = list(SequencesRequest{Before: "s3"}); strings.Join(ids, " ") != "s2" || answer.Before != "" {
		t.Errorf("got %q", ids)
	}
	if ids, _ = list(SequencesRequest{Actor: "agent:a"}); strings.Join(ids, " ") != "s3" {
		t.Errorf("got %q", ids)
	}
	for _, r := range []SequencesRequest{{Before: "e3"}, {Limit: -1}, {Limit: 501}} {
		if _, err := s.Sequences(t.Context(), Owner, r); kindOf(err) != KindInvalid {
			t.Errorf("%+v: %v", r, err)
		}
	}

	// The requests end after the pause, and their answers come after them.
	for _, e := range played.Exchanges {
		x := e.Span
		if x == nil || x.SentMS == nil || x.AnsweredMS == nil || *x.SendingMS < 0 || *x.SentMS < *x.SendingMS+20 || *x.AnsweringMS < *x.SentMS || *x.AnsweredMS < *x.AnsweringMS || *x.AnsweredMS > played.DurationMS {
			t.Errorf("%s: got %+v", e.ID, x)
		}
	}
	if c := played.Connections[0]; c.ReadyMS == nil || *c.ReadyMS < c.OpenMS || *c.ReadyMS > *c.Steps[0].StartMS {
		t.Errorf("got %+v", c)
	}
}
