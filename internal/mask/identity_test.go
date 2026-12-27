package mask

import (
	"encoding/base64"
	"net/url"
	"testing"
)

func TestOwn(t *testing.T) {
	x := New()
	see := func(text, want string) {
		t.Helper()
		if got := x.String(text); got != want {
			t.Errorf("%q reads %q, want %q", text, got, want)
		}
	}
	// A value known under another name takes that of the identity.
	x.Head([]byte("Cookie: sid=session-of-bob\r\n"))
	see("session-of-bob", "[secret:cookie.sid]")
	if x.Own("bob", "cookie", "sid", "session-of-bob") {
		t.Error("a cookie is looked for already")
	}
	see("a session-of-bob b", "a [secret:bob.cookie.sid] b")
	see(base64.StdEncoding.EncodeToString([]byte("session-of-bob")), "[secret:bob.cookie.sid]=")
	// The first identity that has a value names it.
	x.Own("eve", "cookie", "sid", "session-of-bob")
	see("session-of-bob", "[secret:bob.cookie.sid]")

	// The name of a header or of a token makes the values of anybody secret.
	x.Head([]byte("X-Key: key-of-alice\r\n"))
	see("key-of-alice", "key-of-alice")
	if !x.Own("bob", "header", "X-Key", "key-of-bob") || !x.Own("bob", "token", "csrf", "token/of&bob+1") {
		t.Error("the names are new")
	}
	if x.Own("bob", "header", "x-key", "key-of-bob-2") {
		t.Error("the name is known")
	}
	see("key-of-bob key-of-bob-2", "[secret:bob.header.x-key] [secret:bob.header.x-key#2]")
	x.Head([]byte("x-key: key-of-alice\r\n"))
	see("key-of-alice", "[secret:header.x-key]")
	for _, text := range []string{
		`{"csrf":"token-1-of-alice"}`, `a=1&csrf=token-2-of-alice&b=2`, `{\"csrf\": \"token-3-of-alice\"}`,
		`<input type="hidden" name="csrf" value="token-4-of-alice">`, `<input value='token-5-of-alice' name='csrf'>`, `<meta name="csrf" content="token-6-of-alice">`,
	} {
		x.Content([]byte(text))
	}
	for _, n := range []string{"1", "2", "3", "4", "5", "6"} {
		if value := "token-" + n + "-of-alice"; x.String(value) == value {
			t.Errorf("%s is not masked", value)
		}
	}
	x.Content([]byte("csrf=letters-and-no-digit&my_csrf=other-7-name&csrf='type it once more here'<input name=\"csrf-old\" value=\"other-8-name\">"))
	see("letters-and-no-digit", "[secret:token.csrf#7]")
	see("other-7-name other-8-name type it once more here", "other-7-name other-8-name type it once more here")
	// Words that are no token, and the same value with its escapes.
	x.Content([]byte(`if (csrf == required) { csrf = getToken(a1); } csrf=` + url.QueryEscape("token/of&bob+1")))
	see("required getToken", "required getToken")
	see(url.QueryEscape("token/of&bob+1"), "[secret:bob.token.csrf]")

	// The scheme is no secret, and a password alone is one.
	x.Own("carol", "header", "Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("carol:the-password")))
	see("the-password", "[secret:carol.authorization.password]")
	x.Own("carol", "header", "X-Auth", "Token abcdef0123")
	see("Token abcdef0123", "Token [secret:carol.header.x-auth]")

	// A label that was cut is no value.
	x.Head([]byte("Cookie: sid=[secret\r\nAuthorization: Bearer [secre\r\n"))
	see("session-of-bob [secret:cookie.a]", "[secret:bob.cookie.sid] [secret:cookie.a]")
}
