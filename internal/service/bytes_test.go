package service

import (
	"strings"
	"testing"
)

// A text in base64 gives its bytes, in a body and in a raw request.
func TestBase64Text(t *testing.T) {
	s := newTest(t)
	_, request := newShop(t)
	text := func(v string) *Bytes { return &Bytes{Text: &v} }

	r := request("/echo", "Content-Type: application/octet-stream")
	r.Method, r.Body, r.Base64 = "POST", text("/wBoaQ=="), true // ff 00 h i
	mustSend(t, s, r)
	stored, err := s.Raw(t.Context(), Owner, "e1", "request", 0)
	if err != nil || !strings.HasSuffix(string(stored.Data), "\r\n\r\n\xff\x00hi") {
		t.Errorf("got %q, %v", stored.Data, err)
	}
	mustReplay(t, s, ReplayRequest{ID: "e1", Raw: text("R0VUIC8gSFRUUC8xLjENCkhvc3Q6IGENCg0K"), Base64: true})
	if stored, err = s.Raw(t.Context(), Owner, "e2", "request", 0); err != nil || string(stored.Data) != "GET / HTTP/1.1\r\nHost: a\r\n\r\n" {
		t.Errorf("got %q, %v", stored.Data, err)
	}

	r.Body = text("not base64!")
	if _, err := s.Send(t.Context(), Owner, r); err == nil || !strings.Contains(err.Error(), "body: not valid base64") {
		t.Errorf("got %v", err)
	}
	r.Body = nil
	if _, err := s.Send(t.Context(), Owner, r); err == nil || !strings.Contains(err.Error(), `"base64" says how`) {
		t.Errorf("got %v", err)
	}
	if _, err := s.Replay(t.Context(), Owner, ReplayRequest{ID: "e1", Base64: true}); err == nil || !strings.Contains(err.Error(), `"base64" says how`) {
		t.Errorf("got %v", err)
	}
}
