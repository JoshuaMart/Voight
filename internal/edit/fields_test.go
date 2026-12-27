package edit

import (
	"fmt"
	"strings"
	"testing"
)

// The fields are the values as they are written, whatever the body. One that is not made
// of fields, or that has too many, is one.
func TestFields(t *testing.T) {
	const form, js, multi = "application/x-www-form-urlencoded", "application/json", "multipart/form-data; boundary=b"
	list := func(request string) string {
		var all []string
		for _, f := range Fields([]byte(request), false) {
			all = append(all, fmt.Sprintf("%s=%s", f.String(), f.Value))
		}
		return strings.Join(all, "|")
	}
	got := list("GET /a%20b?x%4=1&&y=%41&z HTTP/1.1\r\nHost: h\r\nCookie: a=1; ;b\r\nX: 1; 2\r\n\r\n")
	if want := "path=/a%20b|query x%4=1|query y=%41|query z=|header Host=h|cookie a=1|cookie b=|header X=1; 2"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	deep := strings.Repeat("[", 40) + "1" + strings.Repeat("]", 40)
	many := strings.Repeat("a&", 5001)
	long := "[" + strings.Repeat("1,", 5001) + "1]"
	for _, test := range []struct{ contentType, body, want string }{
		{form, "a=1&b=%zz&a=", "form a=1|form b=%zz|form a="},
		{multi, "--b\r\nContent-Disposition: form-data; name=\"a%22\"; filename=x\r\n\r\n1\r\n--b--", `form a"=1`},
		{multi, "a=1", "body=a=1"},
		{js, `{"a":[1,{"b c":"x"},{}],"a":null}`, `json a[0]=1|json a[1]["b c"]="x"|json a[2]={}|json a=null`},
		{js, "1", "json $=1"},
		{js, `{"a":`, `body={"a":`},
		{js, deep, "body=" + deep},
		{js, long, "body=" + long},
		{form, many, "body=" + many},
		{"image/png", "a=1", "body=a=1"},
		{form, "", ""},
	} {
		got := list(post(test.contentType, test.body))
		if _, got, _ = strings.Cut(got, "|header X=y"); strings.TrimPrefix(got, "|") != test.want {
			t.Errorf("%.40s: got %.200s, want %.200s", test.body, got, test.want)
		}
	}
	// What follows the body for its length is looked at too, and a compressed one is whole.
	base := post(form, "a=1")
	if got := list(base + "&b=2"); !strings.HasSuffix(got, "|form a=1|form b=2") {
		t.Errorf("got %s", got)
	}
	if got := list(strings.Replace(base, "X: y", "Content-Encoding: br", 1)); !strings.HasSuffix(got, "|body=a=1") {
		t.Errorf("got %s", got)
	}
}

func TestLocate(t *testing.T) {
	fields := Fields([]byte(post("text/xml", "<a>needle</a>")), false)
	fields = append(fields, Field{partJSON, "user.thread", []byte("cotton")}, Field{Part: partQuery, Name: "wool"})
	for text, want := range map[string]string{
		"needle": "body at offset 3", "cotton": "json user.thread", "wool": "the name of a query field", "/x": "path", "silk": "",
	} {
		if got := Locate(fields, text); got != want {
			t.Errorf("%s: got %q, want %q", text, got, want)
		}
	}
}
