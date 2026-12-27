package service

import (
	"slices"
	"strings"
	"testing"
)

func TestDraft(t *testing.T) {
	s, l := newTest(t), accounts(t)
	const request = "POST /doc?id=1&id=%32 HTTP/1.1\r\nhOsT: a\r\nCookie: session=0123456789abcdef; b=1\r\nContent-Type: application/json\r\nContent-Length: 34\r\n\r\n" +
		`{"n":12345678901234567890, "n":""}`
	text := func(b Bytes) string { data, _ := b.Data(); return string(data) }
	mustSend(t, s, rawRequest(l.Target, request))
	draft := func(actor string, r DraftRequest) *Draft {
		t.Helper()
		d, err := s.Draft(t.Context(), actor, r)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	fields := func(d *Draft) (all []string) {
		for _, f := range d.Fields {
			all = append(all, f.Part+" "+f.Name+"="+text(f.Value))
		}
		return all
	}

	// As it was, byte for byte, with each value as it is written.
	d := draft(Owner, DraftRequest{ID: "e1"})
	want := []string{"path =/doc", "query id=1", "query id=%32", "header hOsT=a", "cookie session=0123456789abcdef", "cookie b=1",
		"header Content-Type=application/json", "header Content-Length=34", "json n=12345678901234567890", `json n=""`}
	if text(d.Request) != request || d.Method != "POST" || d.Path != "/doc?id=1&id=%32" || d.Protocol != "http/1.1" || !slices.Equal(fields(d), want) {
		t.Errorf("got %q %s %s %s\n%q", text(d.Request), d.Method, d.Path, d.Protocol, fields(d))
	}

	// What a replay with the same edits sends.
	all := edits(t, `{"op":"set","part":"json","name":"n","index":0,"value":"98765432109876543210","raw":true},{"op":"set","part":"query","name":"id","index":1,"value":"a b"}`)
	d = draft(Owner, DraftRequest{ID: "e1", Edits: all})
	if l.count() != 1 {
		t.Fatalf("a draft was sent: %q", l.received)
	}
	if _, err := s.Replay(t.Context(), Owner, ReplayRequest{ID: "e1", Edits: all}); err != nil || text(d.Request) != l.last() {
		t.Errorf("the draft is %q, and %q was sent, %v", text(d.Request), l.last(), err)
	}

	// Bytes that no exchange has, in one version and the other.
	raw := NewBytes([]byte(request))
	d = draft(Owner, DraftRequest{Raw: &raw, Protocol: "h2"})
	if got := text(d.Request); !strings.HasPrefix(got, "HTTP/2\n:method: POST\n:scheme: https\n:authority: a\n") || len(d.Lost) == 0 {
		t.Errorf("got %q, %v", got, d.Lost)
	}
	for scheme, target := range map[string]*Target{"http": nil, "https": {Scheme: "https", Host: "elsewhere.test"}} {
		if got := text(draft(Owner, DraftRequest{ID: "e1", Protocol: "h2", Target: target}).Request); !strings.Contains(got, "\n:scheme: "+scheme+"\n") {
			t.Errorf("not in %s: %q", scheme, got)
		}
	}
	back := draft(Owner, DraftRequest{Raw: &d.Request, From: "h2", Protocol: "http/1.1"})
	if got := text(back.Request); !strings.HasPrefix(got, "POST /doc?id=1&id=%32 HTTP/1.1\r\n") {
		t.Errorf("got %q", got)
	}

	// An agent does not see the secrets, not even one that an ampersand cuts in two fields.
	mustSend(t, s, rawRequest(l.Target, "GET /doc?id=3&t=first-half&second-half HTTP/1.1\r\nHost: a\r\nCookie: cut=first-half&second-half\r\n\r\n"))
	for id, secrets := range map[string][]string{"e1": {"0123456789abcdef"}, "e3": {"first-half", "second-half"}} {
		d = draft(agent, DraftRequest{ID: id})
		for _, secret := range secrets {
			if got := text(d.Request) + strings.Join(fields(d), "\n"); strings.Contains(got, secret) || d.Note == "" {
				t.Errorf("an agent sees %q, %q", got, d.Note)
			}
		}
	}

	for _, r := range []DraftRequest{
		{}, {ID: "e1", Raw: &raw}, {ID: "e1", From: "h2"}, {ID: "e9"}, {ID: "e1", Protocol: "h3"},
		{ID: "e1", Edits: edits(t, `{"op":"set","part":"query","name":"id","value":"2"}`)},
	} {
		if d, err := s.Draft(t.Context(), Owner, r); err == nil {
			t.Errorf("%+v gave %+v", r, d)
		}
	}
	if found, err := s.Search(t.Context(), Owner, SearchRequest{}); err != nil || len(found.Exchanges) != 3 {
		t.Errorf("a draft was recorded: %+v, %v", found, err)
	}
}
