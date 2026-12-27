package edit

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const testMark = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"

// shown writes the names that Voight put in a request without their mark.
func shown(request []byte) string {
	return strings.NewReplacer("{{~"+testMark+"u:", "{{u ", "{{~"+testMark+"j:", "{{j ", "{{~"+testMark+":", "{{").Replace(string(request))
}

func TestAuthenticate(t *testing.T) {
	session, second := Credential{Cookie, "sid"}, Credential{Cookie, "csrf"}
	key, bearer, token := Credential{Header, "X-Key"}, Credential{Header, "authorization"}, Credential{Token, "tok"}
	head := func(lines string) string { return "GET /a HTTP/1.1\r\nHost: a\r\n" + lines + "\r\n" }
	for name, test := range map[string]struct {
		request, want string
		known, own    []Credential
		removed       []string
	}{
		"in place":            {head("Cookie: a=1; sid=x; b=2\r\nX: 1\r\n"), head("Cookie: a=1; sid={{bob.cookie.sid}}; b=2\r\nX: 1\r\n"), nil, []Credential{session}, []string{"cookie sid"}},
		"twice":               {head("Cookie: sid=x; a=1; sid=y\r\n"), head("Cookie: sid={{bob.cookie.sid}}; a=1\r\n"), nil, []Credential{session}, []string{"cookie sid"}},
		"two headers":         {head("Cookie: sid=x\r\nCookie: a=1\r\n"), head("Cookie: a=1\r\n"), []Credential{session}, nil, []string{"cookie sid"}},
		"another name":        {head("Cookie: old=x; a=1\r\n"), head("Cookie: sid={{bob.cookie.sid}}; csrf={{bob.cookie.csrf}}; a=1\r\n"), []Credential{{Cookie, "old"}}, []Credential{session, second}, []string{"cookie old"}},
		"none before":         {head("X: 1\r\n"), head("X: 1\r\nCookie: sid={{bob.cookie.sid}}\r\n"), nil, []Credential{session}, []string{}},
		"beside another":      {head("Cookie: a=1\r\n"), head("Cookie: a=1; sid={{bob.cookie.sid}}\r\n"), nil, []Credential{session}, []string{}},
		"anonymous":           {head("Cookie: sid=x\r\nAuthorization: Basic eA==\r\nX-Key: 1\r\nX: 1\r\n"), head("X: 1\r\n"), []Credential{session, key}, nil, []string{"cookie sid", "header Authorization", "header X-Key"}},
		"header in its place": {head("authorization: Basic eA==\r\nX: 1\r\n"), head("X-Key: {{bob.header.X-Key}}\r\nX: 1\r\n"), nil, []Credential{key}, []string{"header authorization"}},
		"case of a header":    {head("x-key: 1\r\nAUTHORIZATION: Basic eA==\r\n"), head("x-key: {{bob.header.X-Key}}\r\nAUTHORIZATION: {{bob.authorization}}\r\n"), nil, []Credential{bearer, key}, []string{"header x-key", "header AUTHORIZATION"}},
		"bare lines":          {"GET / HTTP/1.1\nCookie:sid=x;a=1\n\n", "GET / HTTP/1.1\nCookie:sid={{bob.cookie.sid}};a=1\n\n", nil, []Credential{session}, []string{"cookie sid"}},
	} {
		out, report, err := Authenticate([]byte(test.request), false, test.known, test.own, testMark, "bob")
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := shown(out); got != test.want || !slices.Equal(report.Removed, test.removed) {
			t.Errorf("%s: got %q, want %q\nremoved %q, want %q", name, got, test.want, report.Removed, test.removed)
		}
	}

	const body = `{"tok":"1","l":[{"tok":2},{"a":3}]}`
	request := "POST /?tok=1&x=2 HTTP/1.1\r\nContent-Type: application/json\r\nContent-Length: 35\r\n\r\n" + body
	out, _, err := Authenticate([]byte(request), false, nil, []Credential{token}, testMark, "bob")
	if got := shown(out); err != nil || !strings.Contains(got, "/?tok={{u bob.token.tok}}&x=2 ") || !strings.HasSuffix(got, `{"tok":"{{j bob.token.tok}}","l":[{"tok":"{{j bob.token.tok}}"},{"a":3}]}`) {
		t.Errorf("got %q, %v", got, err)
	}
	out, _, err = Authenticate([]byte(request), false, []Credential{token}, nil, testMark, "")
	if got := shown(out); err != nil || !strings.Contains(got, "POST /?x=2 ") || !strings.HasSuffix(got, `{"l":[{},{"a":3}]}`) {
		t.Errorf("got %q, %v", got, err)
	}
}

// The value of a token is written as its place asks, and the rest of the body stays.
func TestTokenInABody(t *testing.T) {
	const part = "--b\r\nContent-Disposition: form-data; name=\"tok\"\r\n\r\n%s\r\n--b--"
	for _, test := range []struct{ contentType, body, want string }{
		{"application/x-www-form-urlencoded", "a=1&tok=x&b=%zz", "a=1&tok={{u bob.token.tok}}&b=%zz"},
		{"multipart/form-data; boundary=b", fmt.Sprintf(part, "x"), fmt.Sprintf(part, "{{bob.token.tok}}")},
		{"application/json", `{"a.b":{"tok":"x"},"token":"y"}`, `{"a.b":{"tok":"{{j bob.token.tok}}"},"token":"y"}`},
	} {
		out, report, err := Authenticate([]byte(post(test.contentType, test.body)), false, nil, []Credential{{Token, "tok"}}, testMark, "bob")
		if got := shown(out); err != nil || !strings.HasSuffix(got, "\r\n\r\n"+test.want) || len(report.Removed) != 1 || !slices.Equal(report.Removed, report.Added) {
			t.Errorf("got %q, %+v, %v, want %q", got, report, err, test.want)
		}
	}
}

// What stays in the request, and may tie it to the first account, is named.
func TestAuthenticationReport(t *testing.T) {
	const request = "GET /?api_key=1&page=2 HTTP/1.1\r\nHost: a\r\nCookie: sid=x; PHPSESSID=y; lang=fr\r\nX-CSRF-Token: z\r\nContent-Encoding: gzip\r\nContent-Length: 3\r\n\r\nabc"
	_, got, err := Authenticate([]byte(request), false, []Credential{{Cookie, "old"}}, []Credential{{Cookie, "sid"}, {Token, "tok"}}, testMark, "bob")
	want := &Authentication{
		Removed: []string{"cookie sid"}, Added: []string{"cookie sid"}, Cookies: []string{"PHPSESSID", "lang"},
		Suspects: []string{"query api_key", "cookie PHPSESSID"}, CSRF: []string{"header X-CSRF-Token"},
		Unread: "the body is compressed with gzip: it is only changed as a whole, with raw bytes",
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v\nwant %+v", got, err, want)
	}
	// A token against forged requests that left with the account is said too.
	_, got, err = Authenticate([]byte("GET / HTTP/1.1\r\nCookie: csrf=x; sid=y\r\n\r\n"), false, []Credential{{Cookie, "csrf"}, {Cookie, "sid"}}, nil, testMark, "")
	if err != nil || !slices.Equal(got.CSRF, []string{"cookie csrf"}) {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestPlaceholders(t *testing.T) {
	names := func(text string) (all []string) {
		for _, p := range Placeholders([]byte(text)) {
			all = append(all, strings.Join([]string{p.Text, p.Mark, p.Encoding, p.Form, p.TTL, p.Owner, p.Kind, p.Name}, "|"))
		}
		return all
	}
	for text, want := range map[string]string{
		"a{{oob}}b":                                  "{{oob}}|||||||",
		"{{oob.http.7d}}{{oob.12h}}":                 "{{oob.http.7d}}|||http|7d||| {{oob.12h}}||||12h|||",
		"{{bob.cookie}}":                             "{{bob.cookie}}|||||bob|cookie|",
		"{{e4.header.X-Key}}":                        "{{e4.header.X-Key}}|||||e4|header|X-Key",
		"{{~" + testMark + "u:bob.token.a.b}}":       "{{bob.token.a.b}}|" + testMark + "|u|||bob|token|a.b",
		"{{oob.ftp}}{{oob.}}{{ oob }}{{bob.header}}": "", "{{7*7}}{{bob}}{{bob.cookies}}{{~A:bob.cookie}}": "",
	} {
		if got := strings.Join(names(text), " "); got != want {
			t.Errorf("%s: got %q, want %q", text, got, want)
		}
	}
}

// The value of a name is encoded like what is around it, whatever converts it.
func TestMarkedNames(t *testing.T) {
	const form = "POST /?q=1 HTTP/1.1\r\nHost: a\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 3\r\n\r\na=1"
	set := func(part, name string) Edit {
		return Edit{Op: "set", Part: part, Name: name, Value: []byte(`"<{{oob.http}}>"`), Mark: testMark}
	}
	raw := set("form", "a")
	raw.Raw = true
	for name, test := range map[string]struct {
		edits []Edit
		want  string
	}{
		"form":           {[]Edit{set("form", "a")}, "a=%3C{{u oob.http}}%3E"},
		"query":          {[]Edit{set("query", "q")}, "/?q=%3C{{u oob.http}}%3E "},
		"raw":            {[]Edit{raw}, "a=<{{oob.http}}>"},
		"json":           {[]Edit{set("form", "a"), {Op: "convert", To: "json", Mark: testMark}}, `{"a":"<{{j oob.http}}>"}`},
		"GET":            {[]Edit{set("form", "a"), {Op: "convert", To: "GET", Mark: testMark}}, "/?q=1&a=%3C{{u oob.http}}%3E "},
		"JSON, then GET": {[]Edit{set("form", "a"), {Op: "convert", To: "json", Mark: testMark}, {Op: "convert", To: "GET", Mark: testMark}}, "/?q=1&a=%3C{{u oob.http}}%3E "},
	} {
		out, _, err := Apply([]byte(form), false, test.edits, nil)
		if got := shown(out); err != nil || !strings.Contains(got, test.want) {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
	// The same text in a recorded body is no name: no value takes its place.
	recorded := post("application/x-www-form-urlencoded", "a={{bob.cookie}}")
	out, _, err := Apply([]byte(recorded), false, []Edit{{Op: "convert", To: "json", Mark: testMark}}, nil)
	if err != nil || !strings.HasSuffix(string(out), `{"a":"{{bob.cookie}}"}`) {
		t.Errorf("got %q, %v", out, err)
	}
}

func FuzzAuthenticate(f *testing.F) {
	for _, seed := range []string{
		"GET /?tok=1 HTTP/1.1\r\nCookie: sid=1; a=2\r\nAuthorization: x\r\n\r\n",
		"POST / HTTP/1.1\nContent-Type: application/json\nContent-Length: 9\n\n{\"tok\":1}",
		"POST / HTTP/1.1\r\nContent-Type: multipart/form-data; boundary=b\r\nContent-Length: 64\r\n\r\n--b\r\nContent-Disposition: form-data; name=\"tok\"\r\n\r\nv\r\n--b--\r\n",
		"HTTP/2\n:method: GET\n:path: /?tok=2\ncookie: sid=1\ncookie: b\n\ntok=3",
	} {
		f.Add([]byte(seed), strings.HasPrefix(seed, "HTTP/2"))
	}
	all := []Credential{{Cookie, "sid"}, {Header, "X-Key"}, {Token, "tok"}}
	f.Fuzz(func(t *testing.T, request []byte, listing bool) {
		if bytes.Contains(request, []byte("{{~")) {
			return
		}
		before := bytes.Clone(request)
		Fields(request, listing)
		for _, own := range [][]Credential{nil, all} {
			out, report, err := Authenticate(request, listing, all, own, testMark, "bob")
			if !bytes.Equal(before, request) {
				t.Fatal("the request was changed in place")
			}
			if err != nil {
				continue
			}
			for _, f := range Fields(out, listing) {
				if f.Part == partCookie && f.Name == "sid" && !bytes.Contains(f.Value, []byte("{{~")) {
					t.Fatalf("a cookie of the account stays in %q, report %+v", out, report)
				}
			}
			// A second time changes nothing, when the first line is one.
			if line, _, _ := bytes.Cut(request, []byte("\n")); own != nil && len(bytes.Fields(line)) > 2 {
				again, _, err := Authenticate(out, listing, all, own, testMark, "bob")
				if err == nil && !bytes.Equal(again, out) {
					t.Fatalf("got %q then %q", out, again)
				}
			}
		}
	})
}

// The interface knows the names too: its tests read the same cases.
func TestSharedNames(t *testing.T) {
	var shared struct {
		Names map[string]bool `json:"names"`
	}
	content, err := os.ReadFile("../../testdata/shared.json")
	if err == nil {
		err = json.Unmarshal(content, &shared)
	}
	if err != nil || len(shared.Names) == 0 {
		t.Fatal(err)
	}
	for text, known := range shared.Names {
		if got := len(Placeholders([]byte(text))) == 1; got != known {
			t.Errorf("%s: got %v", text, got)
		}
	}
}
