package store

import (
	"testing"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// A reading of the server is recorded once: a crash before the server is told makes the
// same one come again. What was erased unread, or had no room, is counted once too.
func TestCollect(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	now := time.Now()
	collector, secret, err := s.Collector("server", "secret")
	if err != nil || secret != "secret" {
		t.Fatalf("got %q, %v", secret, err)
	}
	hook := func(name string, expires time.Time) Hook {
		return Hook{Collector: collector, Name: name, Domain: "oob.test", Actor: "owner", At: now, Expires: expires}
	}
	const request = "GET /?u=live.oob.test HTTP/1.1\r\n\r\n"
	p := plan(target, send(request), engine.Read{Responses: 1})
	p.Hooks = []PlannedHook{{Hook: hook("live", now.Add(time.Hour))}}
	r := begin(t, s, p)
	transcript := engine.Transcript{Sent: []byte(request), Received: []byte(ok), Expected: 1}
	if err := r.Finish(&engine.Result{Connections: []engine.ConnectionResult{{Reading: transcript.Read(), Outcome: "complete", Steps: make([]engine.StepResult, 2)}}}, nil); err != nil {
		t.Fatal(err)
	}
	must[[]int64](t)(s.AddHooks([]Hook{hook("over", now.Add(-time.Hour))}))
	reading := []Collection{
		{Hook: 1, Dropped: 3, Last: 6, Skipped: 2, Interactions: []Interaction{
			{Number: 6, Type: "http", At: now, Data: []byte("{}")}, {Number: 3, Type: "dns", At: now.Add(-time.Minute), Data: []byte("{}")},
		}},
		{Hook: 2},
	}
	for range 2 {
		if err := s.Collect(reading, nil, now); err != nil {
			t.Fatal(err)
		}
		all := must[[]Hook](t)(s.Hooks(ctx, HookFilter{}, -1))
		if h := all[1]; h.Interactions != 2 || h.Lost != 2 || h.Skipped != 2 || h.Last != 6 || h.Ended != "" {
			t.Errorf("got %+v", h)
		}
		if all[0].Ended != EndedExpired {
			t.Errorf("a hook past its life is still read: %+v", all[0])
		}
	}
	// The one that is over is not asked for any more.
	if read := must[[]Hook](t)(s.Hooks(ctx, HookFilter{Server: "server"}, -1)); len(read) != 1 || read[0].Name != "live" {
		t.Errorf("got %+v", read)
	}
	// They came in the order of the server, whatever that of the answer.
	if since := must[[]Interaction](t)(s.Interactions(ctx, InteractionFilter{Since: now}, -1)); len(since) != 1 || since[0].Number != 6 || since[0].ID != 2 {
		t.Errorf("got %+v", since)
	}
	must[int64](t)(s.Refuse(plan(target, send(get)), "no"))
	for wanted, id := range map[bool]int64{true: 1, false: 2} {
		if found := must[[]Exchange](t)(s.Search(ctx, Filter{Callback: &wanted}, 10)); len(found) != 1 || found[0].ID != id {
			t.Errorf("with a callback %v: got %+v", wanted, found)
		}
	}
}
