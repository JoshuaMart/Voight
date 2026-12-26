package service

import (
	"bytes"
	"testing"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/store"
)

// Whatever the text, the values go where the names were, and nowhere else.
func FuzzFill(f *testing.F) {
	const old = "00112233445566aa"
	for _, seed := range []string{"{{oob}}", "a{{oob.http}}b http://" + old + ".oob.test/", "%2F" + old + ".oob.test@" + old + "@oob.test", "{{oob." + old + ".oob.test}}", old + "%40oob.test{{oob.smtp.2d}}"} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, text []byte) {
		if bytes.Contains(text, []byte("cookie")) || bytes.Contains(text, []byte("authorization")) || bytes.Contains(text, []byte("header")) || bytes.Contains(text, []byte("token")) {
			return // these need a project
		}
		fill := &filler{reader: &reader{}, ctx: t.Context(), counting: true, how: plan{renew: []store.Hook{{Name: old, Domain: "oob.test", Form: "http"}}}}
		before := bytes.Clone(text)
		if _, _, _, err := fill.text(text); err != nil {
			t.Fatal(err)
		}
		for range fill.places {
			fill.hooks = append(fill.hooks, store.PlannedHook{Hook: store.Hook{Name: "ffeeddccbbaa9988", Domain: "oob.test"}})
		}
		fill.counting = false
		out, template, moved, err := fill.text(text)
		if err != nil || !bytes.Equal(before, text) {
			t.Fatalf("%v, or %q changed", err, before)
		}
		if moved == nil {
			if !bytes.Equal(out, text) || !bytes.Equal(template, text) {
				t.Fatalf("%q became %q", text, out)
			}
			return
		}
		at, gap := 0, 0
		for _, m := range moved {
			if !bytes.Equal(out[at+gap:m.start+gap], text[at:m.start]) {
				t.Fatalf("%q became %q", text, out)
			}
			gap += m.size - (m.end - m.start)
			at = m.end
		}
		if !bytes.Equal(out[at+gap:], text[at:]) || len(store.Places(out, "oob.test", 16)) < len(moved)-1 {
			t.Fatalf("%q became %q", text, out)
		}
	})
}

// A new server may give longer addresses than the ones a request was recorded with. The
// length follows when there is one to follow, and else nothing leaves.
func TestRenewedHooksOfAnotherSize(t *testing.T) {
	const old, address = "00112233445566aa.oob.test", "ffeeddccbbaa9988.longer.oob.test"
	fill := func(request string) (string, error) {
		f := &filler{reader: &reader{}, ctx: t.Context(), how: plan{literal: true, fit: true, renew: []store.Hook{{Name: old[:16], Domain: "oob.test"}}}}
		for range 3 {
			f.hooks = append(f.hooks, store.PlannedHook{Hook: store.Hook{Name: address[:16], Domain: "longer.oob.test"}})
		}
		sequence, _, err := f.fill(engine.Sequence{Connections: []engine.Connection{{Steps: []engine.Step{engine.Send{Data: []byte(request)}}}}})
		if err != nil {
			return "", err
		}
		return string(sequence.Connections[0].Steps[0].(engine.Send).Data), nil
	}
	for name, test := range map[string]struct{ request, want string }{
		"head":   {"GET /" + old + " HTTP/1.1\r\nHost: a\r\n\r\n", "GET /" + address + " HTTP/1.1\r\nHost: a\r\n\r\n"},
		"length": {"POST /" + old + " HTTP/1.1\r\nContent-Length: 27\r\n\r\na=" + old, "POST /" + address + " HTTP/1.1\r\nContent-Length: 34\r\n\r\na=" + address},
		"chunk":  {"POST / HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n19\r\n" + old + "\r\n0\r\n\r\n", "POST / HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n20\r\n" + address + "\r\n0\r\n\r\n"},
	} {
		if got, err := fill(test.request); err != nil || got != test.want {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
	for name, request := range map[string]string{
		"both lengths": "POST / HTTP/1.1\r\nContent-Length: 4\r\nTransfer-Encoding: chunked\r\n\r\n19\r\n" + old + "\r\n0\r\n\r\n",
		"smuggled":     "POST / HTTP/1.1\r\nContent-Length: 1\r\n\r\naGET /" + old + " HTTP/1.1\r\n\r\n",
	} {
		if got, err := fill(request); kindOf(err) != KindInvalid {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
}
