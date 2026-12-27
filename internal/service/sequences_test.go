package service

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// The example of docs/agents/sequences.md, then the forms it does not show.
func TestSequenceJSON(t *testing.T) {
	const document = `{
	  "target": { "scheme": "https", "host": "lab.test", "port": 443 },
	  "connections": [
	    { "id": "attack", "steps": [
	      { "send": { "text": "POST / HTTP/1.1\r\n\r\n", "split": [12], "gap_ms": 50 } },
	      { "read": { "responses": 1, "timeout_ms": 5000 } },
	      { "signal": "poisoned" }
	    ] },
	    { "id": "victim", "steps": [
	      { "wait": "poisoned" },
	      { "wait": { "name": "poisoned", "timeout_ms": 10 } },
	      { "barrier": { "name": "b", "timeout_ms": 20 } },
	      { "send": { "base64": "/w==" } },
	      { "sleep": 5, "close": false },
	      { "close": true }
	    ] }
	  ]
	}`
	var r SequenceRequest
	if err := json.Unmarshal([]byte(document), &r, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	const ms = time.Millisecond
	for i, want := range [][]engine.Step{
		{engine.Send{Data: []byte("POST / HTTP/1.1\r\n\r\n"), Split: []int{12}, Gap: 50 * ms}, engine.Read{Responses: 1, Timeout: 5000 * ms}, engine.Signal{Name: "poisoned"}},
		{engine.Wait{Name: "poisoned"}, engine.Wait{Name: "poisoned", Timeout: 10 * ms}, engine.Barrier{Name: "b", Timeout: 20 * ms}, engine.Send{Data: []byte{0xff}}, engine.Sleep{Duration: 5 * ms}, engine.Close{}},
	} {
		var got []engine.Step
		for _, step := range r.Connections[i].Steps {
			built, err := step.build(r.Target)
			if err != nil {
				t.Errorf("%+v: %v", step, err)
			}
			got = append(got, built...)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got  %+v\nwant %+v", got, want)
		}
	}
	for _, wrong := range []string{`{"steps":[{"wait":{"nam":"a"}}]}`, `{"steps":[{"send":{"text":"a","gap":1}}]}`, `{"steps":[{"send":{"text":"\ud800"}}]}`} {
		if err := json.Unmarshal([]byte(wrong), new(ConnectionRequest), json.RejectUnknownMembers(true)); err == nil {
			t.Errorf("%s is accepted", wrong)
		}
	}
	s, one := newTest(t), int64(1)
	for _, step := range []StepRequest{{}, {Sleep: &one, Signal: new("a")}, {Close: new(bool)}, {Send: &SendStep{}}, {Read: &ReadStep{}}, {Wait: &NamedStep{Name: "x"}}} {
		r := SequenceRequest{Target: Target{Scheme: "http", Host: "a"}, Connections: []ConnectionRequest{{ID: "a", Steps: []StepRequest{step}}}}
		if _, err := s.Sequence(t.Context(), "owner", r); kindOf(err) != KindInvalid {
			t.Errorf("%+v: got %v", step, err)
		}
	}
}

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

	// The requests end after the pause, and their answers start after it too. One may start
	// before the write of its last byte returns: it then took no time.
	for _, e := range played.Exchanges {
		x := e.Span
		if x == nil || x.SentMS == nil || x.AnsweredMS == nil || *x.SendingMS < 0 || *x.SentMS < *x.SendingMS+20 || *x.AnsweringMS < *x.SendingMS+20 || *x.AnsweredMS < *x.AnsweringMS || *x.AnsweredMS > played.DurationMS {
			t.Errorf("%s: got %+v", e.ID, x)
			continue
		}
		if want := max(0, *x.AnsweringMS-*x.SentMS); e.WaitMS == nil || math.Abs(want-*e.WaitMS) > 0.01 {
			t.Errorf("%s: it took %v ms, not %v", e.ID, e.WaitMS, want)
		}
	}
	if c := played.Connections[0]; c.ReadyMS == nil || *c.ReadyMS < c.OpenMS || *c.ReadyMS > *c.Steps[0].StartMS {
		t.Errorf("got %+v", c)
	}
}

// A sequence in progress is recorded when Voight stops, the project changes, or
// the caller leaves.
func TestInterruptedSequences(t *testing.T) {
	for name, interrupt := range map[string]func(*Service, context.CancelFunc){
		"stop": func(s *Service, _ context.CancelFunc) { s.Stop() },
		"project": func(s *Service, _ context.CancelFunc) {
			if _, err := s.Open("other", MayCreate); err != nil {
				t.Error(err)
			}
		},
		"caller": func(_ *Service, leave context.CancelFunc) { leave() },
	} {
		t.Run(name, func(t *testing.T) {
			s, l := newTest(t), newLab(t, "HTTP/1.1 200 OK\r\nContent-Length: 9\r\n\r\nhalf")
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			done := make(chan *Sequence, 1)
			go func() {
				answer, err := s.Send(ctx, "owner", rawRequest(l.Target, "GET / HTTP/1.1\r\n\r\n"))
				if err != nil {
					t.Error(err)
				}
				done <- answer
			}()
			for deadline := time.Now().Add(20 * time.Second); l.bytes() == ""; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("nothing was sent")
				}
			}
			// The record was there before the first byte left.
			if v, err := s.Read(t.Context(), Owner, ReadRequest{ID: "s1"}); err != nil || v.Sequence.Outcome != "running" || v.Sequence.Connections[0].Steps[0].Size == 0 {
				t.Errorf("the target has a request that is not recorded: %+v, %v", v, err)
			}
			waitRecorded(t, s, "half")
			interrupt(s, leave)
			answer := <-done
			if answer == nil || answer.Outcome != "cancelled" || len(answer.Exchanges) != 1 || answer.Exchanges[0].Status != 200 || answer.Exchanges[0].Outcome != "cancelled" {
				t.Errorf("got %+v", answer)
			}
		})
	}
}

// What comes back cannot be written: the rest of the sequence does not leave.
func TestFullDiskStopsASequence(t *testing.T) {
	s := newTest(t)
	noise := make([]byte, 1<<20)
	rand.Read(noise)
	l := newLab(t, response("", string(noise)))
	s.project.store.LimitSize(60 * 4096)
	first, second, pause := "GET /first HTTP/1.1\r\nHost: a\r\n\r\n", "GET /second HTTP/1.1\r\nHost: a\r\n\r\n", int64(10_000)
	_, err := s.Sequence(t.Context(), Owner, SequenceRequest{Target: l.Target, Connections: []ConnectionRequest{{ID: "a", Steps: []StepRequest{
		{Send: &SendStep{Text: &first}}, {Read: &ReadStep{Responses: 1}}, {Sleep: &pause}, {Send: &SendStep{Text: &second}},
	}}}})
	if kindOf(err) != KindInternal || !strings.Contains(err.Error(), "s1 ran") {
		t.Errorf("got %v", err)
	}
	if got := l.bytes(); got != first {
		t.Errorf("the target received %q", got)
	}
	s.project.store.LimitSize(0)
}
