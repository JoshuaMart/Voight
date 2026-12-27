package mask

import (
	"encoding/json/v2"
	"os"
	"testing"
)

func TestCommonWords(t *testing.T) {
	x := New()
	see := func(text, want string) {
		t.Helper()
		if got := x.String(text); got != want {
			t.Errorf("%q reads %q, want %q", text, got, want)
		}
	}
	x.Head([]byte("GET / HTTP/1.1\r\nCookie: theme=default; uid=100002; mixed=abc123; long=abcdefghijkl; session=sunflower; api_key=483920\r\n\r\n"))
	see("the default page of /users/100002", "the default page of /users/100002")
	see("dXNlcj1kZWZhdWx0", "dXNlcj1kZWZhdWx0")
	see("abc123 abcdefghijkl sunflower 483920", "[secret:cookie.mixed] [secret:cookie.long] [secret:cookie.session] [secret:cookie.api_key]")

	// They stay hidden where the cookies are.
	see("GET /default HTTP/1.1\r\ncookie : a=1; theme=default;uid=100002\r\nX: default\r\n\r\ndefault",
		"GET /default HTTP/1.1\r\ncookie : a=1; theme=[secret:cookie.theme];uid=[secret:cookie.uid]\r\nX: default\r\n\r\ndefault")
	see("HTTP/2\n:path: /default\ncookie: theme=default\nx: default", "HTTP/2\n:path: /default\ncookie: theme=[secret:cookie.theme]\nx: default")
	see("Set-Cookie: theme=default; Path=/default", "Set-Cookie: theme=[secret:cookie.theme]; Path=/default")
	see("Cookie: a=1;\r\n theme=default\r\nX: default", "Cookie: a=1;\r\n theme=[secret:cookie.theme]\r\nX: default")
	see("  Cookie: theme=default;\r\n\tuid=100002", "  Cookie: theme=[secret:cookie.theme];\r\n\tuid=[secret:cookie.uid]")
	if got := x.Field("Cookie", "theme=default") + " " + x.Field("set-cookie", "theme=default") + " " + x.Field("X", "default"); got != "theme=[secret:cookie.theme] theme=[secret:cookie.theme] default" {
		t.Errorf("got %q", got)
	}
	if got := string(x.Blank([]byte("Cookie: theme=default\r\n\r\ndefault"), false)); got != "Cookie: theme=*******\r\n\r\ndefault" {
		t.Errorf("got %q", got)
	}
	x.Head([]byte("Cookie: theme=contrast\r\n"))
	see("Cookie: theme=contrast; theme=default", "Cookie: theme=[secret:cookie.theme#2]; theme=[secret:cookie.theme]")

	// The same value under the name of a secret is one, and keeps its label.
	x.Head([]byte("Cookie: token=contrast\r\n"))
	see("contrast", "[secret:cookie.theme#2]")

	// What an identity declares is a secret, and so are the values that others have for it.
	if !x.Own("bob", "cookie", "uid", "100003") {
		t.Error("the values of uid were common words")
	}
	x.Head([]byte("Cookie: uid=100002; theme=default\r\n"))
	see("100003 100002 default", "[secret:bob.cookie.uid] [secret:cookie.uid] default")
	x.Own("bob", "cookie", "theme", "default")
	see("default", "[secret:bob.cookie.theme]")
}

// The interface sorts the cookies by their names too: its tests read the same cases.
func TestSharedSessions(t *testing.T) {
	var shared struct {
		Sessions map[string]bool `json:"sessions"`
	}
	content, err := os.ReadFile("../../testdata/shared.json")
	if err == nil {
		err = json.Unmarshal(content, &shared)
	}
	if err != nil || len(shared.Sessions) == 0 {
		t.Fatal(err)
	}
	for name, likely := range shared.Sessions {
		if got := secretName.MatchString(name); got != likely {
			t.Errorf("%s: got %v", name, got)
		}
	}
}
