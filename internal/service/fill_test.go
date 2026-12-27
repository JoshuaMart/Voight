package service

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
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

// Each part of a send has its own values, whatever the version, and the places where one is
// cut follow them.
func TestNamesInEachPart(t *testing.T) {
	const size = len("0123456789abcde0.oob.test")
	fill := func() *filler {
		f := &filler{reader: &reader{}, ctx: t.Context()}
		for i := range 5 {
			f.hooks = append(f.hooks, store.PlannedHook{Hook: store.Hook{Name: fmt.Sprintf("0123456789abcde%d", i), Domain: "oob.test"}})
		}
		return f
	}
	const named, body = "x{{oob}}", "a={{oob}}&b={{oob}}"
	field := func(name, value string) []engine.Field { return []engine.Field{{Name: name, Value: value}} }
	submit := engine.Submit{Fields: append(field("a", named), field("content-length", fmt.Sprint(len(body)))...), Trailers: field("b", named), Body: []byte(body)}
	filled, template, err := fill().request(submit, true)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprintf("%v %v %s", filled.Fields, filled.Trailers, filled.Body), fmt.Sprintf("[{a x0123456789abcde0.oob.test} {content-length %d}] [{b x0123456789abcde1.oob.test}] a=0123456789abcde2.oob.test&b=0123456789abcde3.oob.test", 2*size+5); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if want := engine.List(submit.Fields, submit.Trailers, submit.Body); !bytes.Equal(template, want) {
		t.Errorf("the template is %q, not %q", template, want)
	}
	frames, err := fill().frames(engine.Frames{Frames: []engine.Frame{{Fields: field("a", named)}, {Payload: []byte(named)}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%v %s", frames.Frames[0].Fields, frames.Frames[1].Payload); got != "[{a x0123456789abcde0.oob.test}] x0123456789abcde1.oob.test" {
		t.Errorf("got %s", got)
	}

	const text = "GET /{{oob}}/{{oob}} HTTP/1.1\r\n\r\n"
	first, second := strings.Index(text, "{{"), strings.LastIndex(text, "{{")
	send, _, err := fill().send(engine.Send{Data: []byte(text), Split: []int{first, second - 1, second + len("{{oob}}")}})
	if want := []int{first, first + size, first + 2*size + 1}; err != nil || !slices.Equal(send.Split, want) {
		t.Errorf("cut at %v, not %v: %v", send.Split, want, err)
	}
	if _, _, err := fill().send(engine.Send{Data: []byte(text), Split: []int{second + 1}}); kindOf(err) != KindInvalid {
		t.Errorf("got %v", err)
	}
}
