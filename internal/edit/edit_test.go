package edit

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/jsonpath"
)

// apply reads edits as an agent writes them.
func apply(t testing.TB, request, edits string) (string, []Loss, error) {
	t.Helper()
	var list []Edit
	if err := json.Unmarshal([]byte("["+edits+"]"), &list, json.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("%s: %v", edits, err)
	}
	before := []byte(request)
	out, losses, err := Apply(before, false, list, nil)
	if string(before) != request {
		t.Error("the original changed")
	}
	return string(out), losses, err
}

// The head has what a parser would tidy up.
const odd = "GET /a//b/../%7euser?id=1&id=2&&q=a+b%20c&flag&\xff=\xfe HTTP/1.1\r\n" +
	"hOsT:lab.test\r\nX-Dup: 1\r\nCookie: a=1; b=\"2\";c=3;  a=4\r\nx-dup:   2  \r\nX-Bad\xe9 : v\r\nCookie:\r\n\r\n"

func post(contentType, body string) string {
	return fmt.Sprintf("POST /x HTTP/1.1\r\nHost: a\r\ncontent-LENGTH:  %d\r\nContent-Type: %s\r\nX: y\r\n\r\n%s", len(body), contentType, body)
}

// Each edit changes the bytes it names: the test replaces them in the request, and
// all the others are the same.
func TestEditsOnTheHead(t *testing.T) {
	for _, test := range []struct{ edit, from, to string }{
		{`{"op":"set","part":"method","value":"PROPFIND"}`, "GET ", "PROPFIND "},
		{`{"op":"set","part":"path","value":"/é x#/%2e%2e;a=b"}`, "/a//b/../%7euser", "/%C3%A9%20x%23/%2e%2e;a=b"},
		{`{"op":"set","part":"path","find":"b/..","value":"c"}`, "b/..", "c"},
		{`{"op":"set","part":"path","value":"/x?y z","raw":true}`, "/a//b/../%7euser", "/x?y z"},
		{`{"op":"set","part":"query","name":"q","value":"' or 1=1&"}`, "a+b%20c", "%27%20or%201%3D1%26"},
		{`{"op":"set","part":"query","name":"q","value":"'%00","raw":true}`, "a+b%20c", "'%00"},
		{`{"op":"set","part":"query","name":"id","index":1,"value":12345678901234567890}`, "id=2", "id=12345678901234567890"},
		{`{"op":"set","part":"query","name":"flag","value":"x"}`, "flag&", "flag=x&"},
		{`{"op":"set","part":"query","name":"id","all":true,"value":"9"}`, "id=1&id=2", "id=9&id=9"},
		{`{"op":"set","part":"query","name":"q","base64":"/w=="}`, "a+b%20c", "%FF"},
		{`{"op":"set","part":"query","name":"q","value":"{{e4.cookie.a}} {{7*7}}"}`, "a+b%20c", "{{e4.cookie.a}}%20%7B%7B7%2A7%7D%7D"},
		{`{"op":"remove","part":"query","name":"id","index":0}`, "id=1&", ""},
		{`{"op":"remove","part":"query","name":"id","all":true}`, "id=1&id=2&", ""},
		{`{"op":"add","part":"query","name":"id","value":"3"}`, "\xfe HTTP", "\xfe&id=3 HTTP"},
		{`{"op":"remove","part":"query"}`, "?id=1&id=2&&q=a+b%20c&flag&\xff=\xfe", ""},
		{`{"op":"set","part":"query","value":"x[]=1"}`, "id=1&id=2&&q=a+b%20c&flag&\xff=\xfe", "x[]=1"},
		{`{"op":"set","part":"header","name":"HOST","value":"evil.test"}`, "hOsT:lab.test", "hOsT:evil.test"},
		{`{"op":"set","part":"header","name":"X-Dup","index":1,"value":"9"}`, "x-dup:   2  ", "x-dup:   9  "},
		{`{"op":"set","part":"header","name":"host","find":"lab","value":"x"}`, "lab.test", "x.test"},
		{`{"op":"add","part":"header","name":"X-New","value":"é"}`, "Cookie:\r\n", "Cookie:\r\nX-New: é\r\n"},
		{`{"op":"add","part":"header","name":"X","value":"a\r\nY: b","raw":true}`, "Cookie:\r\n", "Cookie:\r\nX: a\r\nY: b\r\n"},
		{`{"op":"set","part":"cookie","name":"b","value":"x; y\r\nX: z"}`, `"2"`, "x%3B y%0D%0AX: z"},
		{`{"op":"set","part":"cookie","name":"a","index":1,"value":"9"}`, "a=4", "a=9"},
		{`{"op":"remove","part":"cookie","name":"a","index":0}`, "a=1; ", ""},
		{`{"op":"remove","part":"cookie","name":"c"}`, "c=3;  ", ""},
		{`{"op":"remove","part":"cookie","name":"a","index":1}`, ";  a=4", ""},
		{`{"op":"add","part":"cookie","name":"n","value":"1"}`, "Cookie:\r\n", "Cookie:n=1\r\n"},
	} {
		want := strings.Replace(odd, test.from, test.to, 1)
		got, losses, err := apply(t, odd, test.edit)
		if got != want || err != nil || len(losses) > 0 {
			t.Errorf("%s: %v\ngot  %q\nwant %q", test.edit, err, got, want)
		}
	}
	// Two that are not side by side.
	want := strings.NewReplacer("X-Dup: 1\r\n", "", "x-dup:   2  \r\n", "").Replace(odd)
	if got, _, err := apply(t, odd, `{"op":"remove","part":"header","name":"x-dup","all":true}`); got != want || err != nil {
		t.Errorf("got %q, %v", got, err)
	}
	// The last cookies of a header leave no separator after those that stay.
	last := "GET / HTTP/1.1\r\nCookie: b=1; a=1; a=2\r\n\r\n"
	if got, _, err := apply(t, last, `{"op":"remove","part":"cookie","name":"a","all":true}`); got != strings.Replace(last, "; a=1; a=2", "", 1) || err != nil {
		t.Errorf("got %q, %v", got, err)
	}
	// A request with little.
	for edit, want := range map[string]string{
		`{"op":"add","part":"query","name":"a b","value":"1"}`: "GET /?a%20b=1 HTTP/1.1\r\n\r\n",
		`{"op":"add","part":"cookie","name":"a","value":"1"}`:  "GET / HTTP/1.1\r\nCookie: a=1\r\n\r\n",
		`{"op":"add","part":"form","name":"a","value":"1"}`:    "GET / HTTP/1.1\r\nContent-Length: 3\r\n\r\na=1",
		`{"op":"set","part":"body","value":"abc"}`:             "GET / HTTP/1.1\r\nContent-Length: 3\r\n\r\nabc",
		`{"op":"convert","to":"POST"}`:                         "POST / HTTP/1.1\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 0\r\n\r\n",
	} {
		if got, _, err := apply(t, "GET / HTTP/1.1\r\n\r\n", edit); got != want || err != nil {
			t.Errorf("%s: got %q, %v", edit, got, err)
		}
	}
	if got, _, err := apply(t, "GET /?a=1 HTTP/1.1\r\nCookie: a=1\r\n\r\n", `{"op":"remove","part":"query","name":"a"},{"op":"remove","part":"cookie","name":"a"}`); got != "GET / HTTP/1.1\r\n\r\n" {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestEditsOnBodies(t *testing.T) {
	document := `{ "a" : 1e400, "id":9007199254740993,"id":2, "n":{"é\/":[true , null,"\ud800"],"":""},"last":"x"}`
	multipart := "preamble\r\n--b\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\n1\r\n--b\r\nContent-Disposition: form-data; name=\"f\"; filename=\"x.png\"\r\nContent-Type: image/png\r\n\r\n\x89P\r\nNG\r\n--b\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\n2\r\n--b--\r\nend"
	const form, js, multi = "application/x-www-form-urlencoded", "application/json; charset=x", `multipart/form-data; boundary="b"`
	for _, test := range []struct{ contentType, body, edit, from, to string }{
		{form, "a=1&b=%zz&a=2", `{"op":"set","part":"form","name":"b","value":"é"}`, "%zz", "%C3%A9"},
		{form, "a=1&b=%zz&a=2", `{"op":"remove","part":"form","name":"a","index":1}`, "&a=2", ""},
		{form, "a=1&b=%zz&a=2", `{"op":"add","part":"form","name":"c","value":"3"}`, "a=2", "a=2&c=3"},
		{js, document, `{"op":"set","part":"json","name":"id","index":1,"value":12345678901234567890}`, `"id":2`, `"id":12345678901234567890`},
		{js, document, `{"op":"set","part":"json","name":"n[\"é/\"][1]","value":{"a": [1]}}`, "null", `{"a": [1]}`},
		{js, document, `{"op":"set","part":"json","name":"last","value":"it's \u00e9"}`, `"x"`, `"it's \u00e9"`},
		{js, document, `{"op":"set","part":"json","name":"last","value":"{","raw":true}`, `"x"`, `{`},
		{js, document, `{"op":"set","part":"json","name":"last","base64":"/yJcCg=="}`, `"x"`, "\"\xff\\\"\\\\\\u000A\""},
		{js, document, `{"op":"add","part":"json","name":"n.role","base64":"/w=="}`, `"":""`, "\"\":\"\",\"role\":\"\xff\""},
		{js, document, `{"op":"set","part":"json","name":"last","base64":"/w==","raw":true}`, `"x"`, "\xff"},
		{js, document, `{"op":"set","part":"json","name":"n[\"\"]","value":null}`, `"":""`, `"":null`},
		{js, document, `{"op":"remove","part":"json","name":"a"}`, `"a" : 1e400, `, ""},
		{js, document, `{"op":"remove","part":"json","name":"id","all":true}`, `, "id":9007199254740993,"id":2`, ""},
		{js, document, `{"op":"remove","part":"json","name":"last"}`, `,"last":"x"`, ""},
		{js, document, `{"op":"remove","part":"json","name":"n.é/[0]"}`, `true , `, ""},
		{js, document, `{"op":"add","part":"json","name":"n.role","value":"admin"}`, `"":""`, `"":"","role":"admin"`},
		{js, document, `{"op":"add","part":"json","name":"id","value":3}`, `"last":"x"`, `"last":"x","id":3`},
		{js, document, `{"op":"add","part":"json","name":"n.é/[3]","value":4}`, `"\ud800"`, `"\ud800",4`},
		{js, document, `{"op":"add","part":"json","name":"n.é/[0]","value":4}`, `[true`, `[4,true`},
		{js, `[]`, `{"op":"add","part":"json","name":"[0]","value":4}`, `[]`, `[4]`},
		{js, ` {} `, `{"op":"add","part":"json","name":"a","value":4}`, `{}`, `{"a":4}`},
		{js, ` 1 `, `{"op":"set","part":"json","value":[]}`, `1`, `[]`},
		{multi, multipart, `{"op":"set","part":"form","name":"f","value":"new\r\n"}`, "\x89P\r\nNG", "new\r\n"},
		{multi, multipart, `{"op":"set","part":"form","name":"a","index":1,"value":""}`, "\r\n\r\n2\r\n", "\r\n\r\n\r\n"},
		{multi, multipart, `{"op":"remove","part":"form","name":"a","index":0}`, "\r\n--b\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\n1", ""},
		{multi, multipart, `{"op":"remove","part":"form","name":"f"}`, "\r\n--b\r\nContent-Disposition: form-data; name=\"f\"; filename=\"x.png\"\r\nContent-Type: image/png\r\n\r\n\x89P\r\nNG", ""},
		{multi, multipart, `{"op":"add","part":"form","name":"q\"","value":"3"}`, "--b--", "--b\r\nContent-Disposition: form-data; name=\"q%22\"\r\n\r\n3\r\n--b--"},
		{"text/xml", "<a>&x;</a>", `{"op":"set","part":"body","find":"&x;","value":"<b/>"}`, "&x;", "<b/>"},
		{"text/xml", "<a>&x;</a>", `{"op":"add","part":"body","value":"\u0000"}`, "</a>", "</a>\x00"},
		{"text/xml", "<a>&x;</a>", `{"op":"remove","part":"body"}`, "<a>&x;</a>", ""},
	} {
		want := post(test.contentType, strings.Replace(test.body, test.from, test.to, 1))
		if got, _, err := apply(t, post(test.contentType, test.body), test.edit); got != want || err != nil {
			t.Errorf("%s: %v\ngot  %q\nwant %q", test.edit, err, got, want)
		}
	}
	// The first part of a body without a preamble, and a chunked one.
	first := strings.TrimPrefix(multipart, "preamble\r\n")
	if got, _, err := apply(t, post(multi, first), `{"op":"remove","part":"form","name":"a","index":0}`); got != post(multi, first[strings.Index(first[1:], "--b")+1:]) {
		t.Errorf("got %q, %v", got, err)
	}
	const chunked = "POST / HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n1;x\r\na\r\n2\r\n=1\r\n0\r\nT: 1\r\n\r\n"
	if got, _, err := apply(t, chunked, `{"op":"set","part":"form","name":"a","value":"long value"}`); got != "POST / HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\ne\r\na=long%20value\r\n0\r\nT: 1\r\n\r\n" {
		t.Errorf("got %q, %v", got, err)
	}
}

// The lengths are those that an edit gives, whatever its place in the list.
func TestLengths(t *testing.T) {
	base := post("application/x-www-form-urlencoded", "a=1&b=2")
	for _, edits := range []string{
		`{"op":"set","part":"header","name":"content-length","value":"3"},{"op":"set","part":"form","name":"b","value":"long"}`,
		`{"op":"set","part":"form","name":"b","value":"long"},{"op":"set","part":"header","name":"content-length","value":3}`,
	} {
		if got, _, err := apply(t, base, edits); got != strings.Replace(strings.Replace(base, "b=2", "b=long", 1), ":  7", ":  3", 1) {
			t.Errorf("%s: got %q, %v", edits, got, err)
		}
	}
	// A length that is wrong stays when nothing changes the body, and what is after
	// the body too.
	wrong := strings.Replace(base, ":  7", ":  3", 1)
	if got, _, err := apply(t, wrong, `{"op":"set","part":"path","value":"/y"}`); got != strings.Replace(wrong, "/x", "/y", 1) {
		t.Errorf("got %q, %v", got, err)
	}
	const both = "POST / HTTP/1.1\r\nContent-Length: 3\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n"
	if _, _, err := apply(t, both, `{"op":"set","part":"body","value":"x"}`); err == nil || !strings.Contains(err.Error(), "contradict") {
		t.Errorf("got %v", err)
	}
	if got, _, err := apply(t, both, `{"op":"set","part":"body","value":"x"},{"op":"remove","part":"header","name":"transfer-encoding"}`); got != "POST / HTTP/1.1\r\nContent-Length: 3\r\n\r\nx" {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestEditErrors(t *testing.T) {
	js := post("application/json", `{"a":1,"a":2,"l":[1],"s":""}`)
	for _, test := range []struct{ request, edit, want string }{
		{odd, `{"op":"set","part":"query","name":"id","value":"3"}`, `2 parameters are named "id"; give index 0 or 1, or all`},
		{odd, `{"op":"set","part":"query","name":"id","index":2,"value":"3"}`, "the index goes from 0 to 1"},
		{odd, `{"op":"set","part":"query","name":"nope","value":"3"}`, `none of the parameters is named "nope": there are ["flag" "id" "q" "\xff"]`},
		{"GET /?" + strings.Repeat("a&", 30) + "b&c&d&e&f&g&h&i&j&k&l&m&n&o&p&q&r&s&t&u&v&w HTTP/1.1\r\n\r\n", `{"op":"remove","part":"query","name":"x"}`, `"s" "t"] and 3 more`},
		{post("multipart/form-data; boundary=b", "--b\r\nContent-Disposition: form-data; name=a\r\n\r\n1\r\n--b--"), `{"op":"remove","part":"form","name":"z"}`, `none of the fields is named "z": there are ["a"]`},
		{odd, `{"op":"remove","part":"header","name":"nope"}`, `none of the headers is named "nope": there are ["Cookie" "X-Bad\xe9" "X-Dup" "hOsT" "x-dup"]`},
		{odd, `{"op":"set","part":"cookie","name":"A","value":""}`, `none of the cookies is named "A": there are ["a" "b" "c"]`},
		{odd, `{"op":"set","part":"cookie","name":"a","value":""}`, "2 cookies are named"},
		{odd, `{"op":"set","part":"path","find":"zz","value":""}`, `"zz" is not in the path`},
		{odd, `{"op":"set","part":"path","find":"/","value":""}`, `places of the path have "/"`},
		{odd, `{"op":"set","part":"path","value":"/a?b"}`, "a path has no query"},
		{odd, `{"op":"set","part":"method","value":"A B"}`, "has no blank"},
		{odd, `{"op":"add","part":"header","name":"A","value":"a\nb"}`, "add raw"},
		{odd, `{"op":"set","part":"form","name":"a","value":"1"}`, "not a form"},
		{odd, `{"op":"set","part":"json","name":"a","value":"1"}`, "not JSON"},
		{odd, `{"op":"set","part":"query","name":"q","value":true}`, "between quotes"},
		{odd, `{"op":"set","part":"query","name":"q"}`, "give a value"},
		{odd, `{"op":"remove","part":"query","name":"q","value":"a"}`, "give its name"},
		{odd, `{"op":"set","part":"header","value":"a"}`, "give the name"},
		{odd, `{"op":"set","part":"nope","value":"a"}`, `"part" is`},
		{odd, `{"op":"nope"}`, `"op" is`},
		{odd, `{"op":"convert","to":"yaml"}`, `"to" is`},
		{odd, `{"op":"convert","to":"json","part":"body"}`, "nothing else"},
		{odd, `{"op":"convert","to":"json"}`, "no body"},
		{odd, `{"op":"remove","part":"body"}`, "no body"},
		{js, `{"op":"set","part":"json","name":"a","value":3}`, `2 values are at "a"`},
		{js, `{"op":"set","part":"json","name":"b.c","value":3}`, `no field named "b", after "$"`},
		{js, `{"op":"set","part":"json","name":"l[1]","value":3}`, "an array of 1 items"},
		{js, `{"op":"set","part":"json","name":"l.x","value":3}`, "give an index"},
		{js, `{"op":"set","part":"json","name":"l[","value":3}`, "malformed"},
		{js, `{"op":"add","part":"json","name":"l[3]","value":3}`, "add [1]"},
		{js, `{"op":"add","part":"json","name":"s.x","value":3}`, "cannot have"},
		{js, `{"op":"add","part":"json","name":"a.x","value":3}`, "2 values are at"},
		{js, `{"op":"convert","to":"json"}`, "already"},
		{js, `{"op":"convert","to":"POST"}`, "a body already"},
		{post("application/json", `{"a":tru}`), `{"op":"convert","to":"form"}`, "not JSON at offset 8"},
		{post("application/json", `{} x`), `{"op":"set","part":"json","name":"a","value":3}`, "at offset 3"},
		{post("application/xml", `<a><b></a>`), `{"op":"convert","to":"json"}`, "not XML at offset 6"},
		{post("application/xml", `<a>`), `{"op":"convert","to":"json"}`, "at offset 3"},
		{post("application/xml", `<!-- a -->`), `{"op":"convert","to":"json"}`, "ends before its root element"},
		{post("application/xml", `<a/><b/>`), `{"op":"convert","to":"json"}`, "second root element"},
		{post("application/xml", strings.Repeat("<a>", 1000)), `{"op":"convert","to":"json"}`, "nested"},
		{post("application/json", strings.Repeat("[", 1000)+strings.Repeat("]", 1000)), `{"op":"convert","to":"xml"}`, "nested"},
		{post("multipart/form-data", `--b`), `{"op":"convert","to":"json"}`, "no boundary"},
		{post("multipart/form-data; boundary=b", "--b\r\nA: b"), `{"op":"convert","to":"json"}`, "at offset 5"},
		{post("image/png", `x`), `{"op":"convert","to":"json"}`, "image/png"},
		{strings.Replace(js, "X: y", "Content-Encoding: gzip", 1), `{"op":"remove","part":"json","name":"s"}`, "compressed"},
		{strings.Replace(js, "X: y", "Content-Type: b", 1), `{"op":"convert","to":"form"}`, "2 headers are named Content-Type"},
	} {
		if got, _, err := apply(t, test.request, `{"op":"set","part":"method","value":"PUT"},`+test.edit); err == nil || !strings.Contains(err.Error(), test.want) || !strings.HasPrefix(err.Error(), "edit 2: ") || got != "" {
			t.Errorf("%s: got %q, %v, want %q", test.edit, got, err, test.want)
		}
	}
}

// What an agent may not see is not found, whether its guess is right or not.
func TestHidden(t *testing.T) {
	hide := func(content []byte) func(int, int) bool {
		at := bytes.Index(content, []byte("hidden"))
		return func(start, end int) bool { return start < at+6 && end > at }
	}
	request := []byte("GET / HTTP/1.1\r\nX: a hidden a\r\n\r\n")
	set := func(find string) error {
		_, _, err := Apply(request, false, []Edit{{Op: "set", Part: "header", Name: "X", Find: find, Value: []byte(`"b"`)}}, hide)
		return err
	}
	right, wrong := set("hidd"), set("hid-")
	if right == nil || strings.ReplaceAll(right.Error(), "hidd", "hid-") != wrong.Error() || set("a") != nil || set("en a") == nil {
		t.Errorf("got %v, and %v", right, wrong)
	}
	// A parameter whose name is a piece of a secret is not there.
	request = []byte("GET /?a=1&hidden=2 HTTP/1.1\r\n\r\n")
	_, _, err := Apply(request, false, []Edit{{Op: "remove", Part: "query", Name: "hidden"}}, hide)
	if err == nil || !strings.HasSuffix(err.Error(), `named "hidden": there are ["a"]`) {
		t.Errorf("got %v", err)
	}
}

func TestConversions(t *testing.T) {
	const form, js, xml = "application/x-www-form-urlencoded", "application/json", "application/xml"
	for _, test := range []struct{ from, body, options, to, want, losses string }{
		{form, "a=1&b=x+y%26&c=true&d=007&e", ``, "json", `{"a":"1","b":"x y&","c":"true","d":"007","e":""}`, "e: it had no = sign"},
		{form, "a=1&c=true&d=007&e=-1.50&f=1e5&g=12345678901234567890&h=false", `,"types":true`, "json", `{"a":1,"c":true,"d":"007","e":-1.50,"f":"1e5","g":12345678901234567890,"h":false}`, ""},
		{form, "a=1&b=2&a=3&a=4", ``, "json", `{"a":["1","3","4"],"b":"2"}`, "a: the fields with this name are an array"},
		{form, "u[n]=1&u[t][]=2&u[t][]=3&v.w=4&x[0][k]=5", `,"nested":true`, "json", `{"u":{"n":"1","t":["2","3"]},"v":{"w":"4"},"x":[{"k":"5"}]}`, "u[n]: its name is read as a path"},
		{form, "u[n]=1&u=2&u[n]=3&[x]=4&a[b=5&a[b]c]=6", `,"nested":true`, "json", `{"u":[{"n":"1"},"2"],"u[n]":"3","[x]":"4","a[b":"5","a[b]c]":"6"}`, "it is kept as a plain name"},
		{form, "u[n]=1", ``, "json", `{"u[n]":"1"}`, `u[n]: its name is kept as it is: "nested" makes objects of it`},
		{form, "a=%ff%00", ``, "json", `{"a":"/wA="}`, "a: it is in base64"},
		{js, `{"a":1.0,"b":"x y","c":null,"d":[1,2],"e":{"f":[{"g":true}]},"h":{},"a":12345678901234567890}`, ``, "form",
			"a=1.0&b=x%20y&c=&d%5B%5D=1&d%5B%5D=2&e%5Bf%5D%5B0%5D%5Bg%5D=true&a=12345678901234567890",
			"c: null is an empty value|d: it was nested|h: it is empty|5 numbers or booleans are plain text"},
		{js, `{"d":[1,2],"e":{"f":3}}`, `,"dots":true`, "form", "d.0=1&d.1=2&e.f=3", "d: it was nested"},
		{js, `{"a":[{"b":"\ud800"}]}`, ``, "form", "a%5B0%5D%5Bb%5D=%EF%BF%BD", "a.0.b: it was not valid Unicode"},
		{js, `["a",{"b":"c"}]`, ``, "form", "0=a&1%5Bb%5D=c", "1: it was nested"},
		{js, `{"a":1,"b":[1,[2,3]],"c d":"<&\u0001","e":null,"1":{"@x":"y"}}`, ``, "xml",
			`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<root><a>1</a><b>1</b><b><item>2</item><item>3</item></b><c_d>PCYB</c_d><e></e><_1><_x>y</_x></_1></root>`,
			"c d: its name is no element name: it is c_d|c d: it is in base64|e: null is an empty element|types are plain text"},
		{js, `{"a":"x\ty\n"}`, ``, "xml", `<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<root><a>x&#x9;y&#xA;</a></root>`, "types are plain text"},
		{js, `[1]`, ``, "xml", `<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<root><item>1</item></root>`, "elements named item"},
		{xml, `<?xml version="1.0"?><!DOCTYPE a [<!ENTITY x SYSTEM "file:///etc/passwd">]><u id="1"><!-- c --><n:a>x&amp;&x;&#65;</n:a><b>1</b><b>2</b><c/>t<d><![CDATA[&x;]]></d></u>`, ``, "json",
			`{"@id":"1","n:a":"x&A","b":["1","2"],"c":"","d":"&x;","#text":"t"}`,
			"@id: it was an attribute|n:a: an entity is dropped|the comments are dropped|the document type is dropped|#text|the name of the root element"},
		{xml, `<?xml version="1.0" encoding="ISO-8859-1"?>` + "\n" + `<root><a>&lt;</a></root>` + "\n", ``, "json", `{"a":"<"}`, ""},
		{xml, `<root><a>1</a></root>`, `,"types":true`, "form", "a=1", ""},
	} {
		got, losses, err := apply(t, post(test.from, test.body), `{"op":"convert","to":"`+test.to+`"`+test.options+`}`)
		types := map[string]string{"json": js, "form": form, "xml": xml}
		if want := post(types[test.to], test.want); got != want || err != nil {
			t.Errorf("%s to %s: %v\ngot  %q\nwant %q", test.body, test.to, err, got, want)
		}
		said := ""
		for _, l := range losses {
			said += l.Field + ": " + l.What + "\n"
		}
		for want := range strings.SplitSeq(test.losses, "|") {
			if !strings.Contains(said, want) || test.losses == "" && said != "" {
				t.Errorf("%s to %s: %q is not said in\n%s", test.body, test.to, want, said)
			}
		}
	}
}

func TestMethods(t *testing.T) {
	const get = "GET /p?a=1&&b=%41+c HTTP/1.1\r\nHost: a\r\n\r\n"
	const asPost = "POST /p HTTP/1.1\r\nHost: a\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 12\r\n\r\na=1&&b=%41+c"
	got, _, err := apply(t, get, `{"op":"convert","to":"POST"}`)
	if got != asPost || err != nil {
		t.Errorf("got %q, %v", got, err)
	}
	if back, _, err := apply(t, got, `{"op":"convert","to":"GET"}`); back != get || err != nil {
		t.Errorf("got %q, %v", back, err)
	}
	for request, want := range map[string]string{
		"POST /p?x=1 HTTP/1.1\r\nTransfer-Encoding: chunked\r\nX: y\r\nContent-Type: application/x-www-form-urlencoded\r\n\r\n3\r\na=1\r\n0\r\n\r\n": "GET /p?x=1&a=1 HTTP/1.1\r\nX: y\r\n\r\n",
		post("application/json", `{"a":{"b":"c d"}}`):                          "GET /x?a%5Bb%5D=c%20d HTTP/1.1\r\nHost: a\r\nX: y\r\n\r\n",
		"POST /p HTTP/1.1\r\nContent-Length: 0\r\n\r\n":                        "GET /p HTTP/1.1\r\n\r\n",
		strings.Replace(post("application/json", `{"a":"b"}`), "/x", "/x?", 1): "GET /x?a=b HTTP/1.1\r\nHost: a\r\nX: y\r\n\r\n",
	} {
		if got, _, err := apply(t, request, `{"op":"convert","to":"GET"}`); got != want || err != nil {
			t.Errorf("got %q, want %q, %v", got, want, err)
		}
	}
}

// A body may have bytes that would end the URL, or the line.
func TestFormThatEndsTheLine(t *testing.T) {
	for body, want := range map[string]string{
		"a=1&b=x y\r\n":         "a=1&b=x%20y%0D%0A",
		"a=%41+b&&c\t=#d\x00&e": "a=%41+b&&c%09=%23d%00&e",
		"q={{e1.cookie}}&\xe9":  "q={{e1.cookie}}&\xe9",
	} {
		got, losses, err := apply(t, post("application/x-www-form-urlencoded", body), `{"op":"convert","to":"GET"}`)
		if !strings.HasPrefix(got, "GET /x?"+want+" HTTP/1.1\r\nHost: a\r\n") || err != nil {
			t.Errorf("%q: got %q, %v", body, got, err)
		}
		if said := len(losses) == 1; said != !strings.HasSuffix(want, body) {
			t.Errorf("%q: got %+v", body, losses)
		}
	}
}

// The operators of a database start with $, as the root of a path does.
func TestOperatorAtTheRoot(t *testing.T) {
	added, _, err := apply(t, post("application/json", `{"where":1}`), `{"op":"add","part":"json","name":"$where","value":"sleep(1)"}`)
	if !strings.HasSuffix(added, `{"where":1,"$where":"sleep(1)"}`) || err != nil {
		t.Errorf("got %q, %v", added, err)
	}
	if set, _, err := apply(t, added, `{"op":"set","part":"json","name":"$where","value":true}`); !strings.HasSuffix(set, `{"where":1,"$where":true}`) || err != nil {
		t.Errorf("got %q, %v", set, err)
	}
}

// With raw, a name goes as it is, even with an equals sign in it.
func TestNameWithAnEquals(t *testing.T) {
	for edit, want := range map[string]string{
		`{"op":"set","part":"query","name":"a=b","value":"X","raw":true}`:  "a%3Db=X&c&a%3Dd=1",
		`{"op":"set","part":"query","name":"a=d","value":"=&","raw":true}`: "a%3Db=1&c&a%3Dd==&",
		`{"op":"set","part":"query","name":"c","value":"a=b","raw":true}`:  "a%3Db=1&c=a=b&a%3Dd=1",
		`{"op":"set","part":"query","name":"a=b","value":"X=Y"}`:           "a%3Db=X%3DY&c&a%3Dd=1",
		`{"op":"add","part":"query","name":"a=b","value":"X","raw":true}`:  "a%3Db=1&c&a%3Dd=1&a=b=X",
	} {
		if got, _, err := apply(t, "GET /?a%3Db=1&c&a%3Dd=1 HTTP/1.1\r\n\r\n", edit); got != "GET /?"+want+" HTTP/1.1\r\n\r\n" || err != nil {
			t.Errorf("%s: got %q, %v", edit, got, err)
		}
	}
}

// A form and a multipart body hold the same fields: nothing is renamed or lost.
func TestFlatBodies(t *testing.T) {
	const form = "id=0012&user%5Bname%5D=bob&id=3&a.b=%FF%00&empty=&%5B=x"
	multipart, losses, err := apply(t, post("application/x-www-form-urlencoded", form), `{"op":"convert","to":"multipart"}`)
	if strings.Count(multipart, `name="id"`) != 2 || !strings.Contains(multipart, `name="user[name]"`) || len(losses) != 0 || err != nil {
		t.Errorf("got %q, %q, %v", multipart, losses, err)
	}
	if back, losses, err := apply(t, multipart, `{"op":"convert","to":"form"}`); !strings.HasSuffix(back, "\r\n\r\n"+form) || len(losses) != 0 || err != nil {
		t.Errorf("got %q, %q, %v", back, losses, err)
	}
	upload := "--b\r\nContent-Disposition: form-data; name=\"f\"; filename=\"x.png\"\r\n\r\n1\r\n--b--"
	for _, to := range []string{"form", "GET"} {
		got, losses, err := apply(t, post("multipart/form-data; boundary=b", upload), `{"op":"convert","to":"`+to+`"}`)
		if !strings.Contains(got, "f=1") || len(losses) != 1 || !strings.Contains(fmt.Sprint(losses), "x.png") || err != nil {
			t.Errorf("%s: got %q, %q, %v", to, got, losses, err)
		}
	}
}

// What is read back from a multipart body is what was written, files included.
func TestMultipart(t *testing.T) {
	got, losses, err := apply(t, post("application/json", `{"a\"\n":"1\r\n--x","b":["2","3"]}`), `{"op":"convert","to":"multipart"}`)
	if err != nil || len(losses) != 1 {
		t.Fatalf("got %v, %v", losses, err)
	}
	if back, _, err := apply(t, got, `{"op":"convert","to":"json","nested":true}`); !strings.HasSuffix(back, `{"a\"\n":"1\r\n--x","b":["2","3"]}`) || err != nil {
		t.Errorf("got %q, %v", back, err)
	}
	upload := "--b\nContent-Type: image/png\nContent-Disposition: form-data; name=f; filename=\"x.png\"\n\n\xff\n--b--"
	got, losses, err = apply(t, post("multipart/form-data; boundary=b", upload), `{"op":"convert","to":"json"}`)
	if !strings.HasSuffix(got, `{"f":"/w=="}`) || err != nil || len(losses) != 2 || !strings.Contains(losses[0].What, "x.png") {
		t.Errorf("got %q, %v, %v", got, losses, err)
	}
}

// Whatever the request, an edit of a header changes nothing else, and no parser
// panics.
func FuzzApply(f *testing.F) {
	f.Add([]byte(odd))
	for _, body := range []string{`{"a":[1,{"b":null}],"a":"\ud800"}`, `<a b="c">&x;<d/>t</a>`, "a[b]=1&a[]=2&c.d=%zz", "--b\r\nContent-Disposition: form-data; name=\"a\"; filename=x\r\n\r\n1\r\n--b--"} {
		for _, contentType := range []string{"application/json", "application/xml", "application/x-www-form-urlencoded", "multipart/form-data; boundary=b"} {
			f.Add([]byte(post(contentType, body)))
		}
	}
	f.Add([]byte(listed))
	f.Fuzz(func(t *testing.T, request []byte) {
		if in2, _, err := ToHTTP2(request, "https", "a"); err == nil {
			if _, _, _, err := engine.ReadListing(in2); err != nil {
				t.Fatalf("%q gives the listing %q: %v", request, in2, err)
			}
			ToHTTP1(in2, "https")
		}
		ToHTTP1(request, "https")
		out, _, err := Apply(request, false, []Edit{{Op: "add", Part: "header", Name: "X-Added", Value: []byte(`"1"`)}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		// A head left open gets the end of its last line too.
		if at := bytes.Index(out, []byte("X-Added: 1\r\n")); at < 0 || !bytes.Contains(request, []byte("X-Added")) &&
			!bytes.Equal(slices.Concat(out[:at], out[at+12:]), request) && !bytes.Equal(slices.Concat(bytes.TrimSuffix(out[:at], []byte("\r\n")), out[at+12:]), request) {
			t.Fatalf("%q gives %q", request, out)
		}
		for _, name := range []string{"a", "a.b", "[0]"} {
			for _, part := range []string{"query", "cookie", "form", "json"} {
				for _, op := range []string{"set", "add", "remove"} {
					e := Edit{Op: op, Part: part, Name: name, All: op != "add"}
					if op != "remove" {
						e.Value = []byte(`"v"`)
					}
					Apply(request, false, []Edit{e}, nil)
					Apply(request, true, []Edit{e}, nil)
				}
			}
		}
		for _, to := range []string{"GET", "POST", "form", "json", "xml", "multipart"} {
			for _, e := range []Edit{{Op: "convert", To: to}, {Op: "convert", To: to, Types: true, Nested: true, Dots: true}} {
				Apply(request, true, []Edit{e}, nil)
				out, _, err := Apply(request, false, []Edit{e}, nil)
				if err != nil || to != "json" {
					continue
				}
				if r, _ := engine.ParseRequest(out); !r.AmbiguousFraming() && jsonpath.Check(r.Content()) != nil {
					t.Fatalf("%q gives %q, which is not JSON", request, r.Content())
				}
			}
		}
	})
}

// A value cannot end its part without a word, whether it is new or not.
func TestValueWithTheBoundary(t *testing.T) {
	request := post("multipart/form-data; boundary=b", "--b\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\n1\r\n--b--")
	for _, op := range []string{"add", "set"} {
		got, _, err := apply(t, request, `{"op":"`+op+`","part":"form","name":"a","value":"x\r\n--b\r\ny"}`)
		if err == nil || !strings.Contains(err.Error(), "has the boundary") {
			t.Errorf("%s: got %q, %v", op, got, err)
		}
		if got, _, err := apply(t, request, `{"op":"`+op+`","part":"form","name":"a","value":"x\r\n--b\r\ny","raw":true}`); err != nil || !strings.Contains(got, "\r\n\r\nx\r\n--b\r\ny\r\n--b") {
			t.Errorf("%s, raw: got %q, %v", op, got, err)
		}
	}
}

// A part may end right after its headers, without the line ending of the next delimiter.
func TestPartWithoutContent(t *testing.T) {
	const a, empty = "--b\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\n1\r\n", "--b\r\nContent-Disposition: form-data; name=\"e\"\r\n\r\n"
	for edits, want := range map[string]string{
		`{"op":"set","part":"form","name":"e","value":"2"}`: a + empty + "2\r\n--b--",
		`{"op":"set","part":"form","name":"e","value":""}`:  a + empty + "--b--",
		`{"op":"remove","part":"form","name":"e"}`:          a + "--b--",
	} {
		got, _, err := apply(t, post("multipart/form-data; boundary=b", a+empty+"--b--"), edits)
		if _, body, _ := strings.Cut(got, "\r\n\r\n"); body != want || err != nil {
			t.Errorf("%s: got %q, %v", edits, body, err)
		}
	}
}

// Servers read a name that the standard would want between quotes.
func TestNameWithoutQuotes(t *testing.T) {
	for head, want := range map[string]string{
		`name=a[]`: "a%5B%5D=1", `x; Name = "a;\"b[" ; name=c; y=[]`: "a%3B%22b%5B=1", `name="a"; filename*=x; z=[`: "a=1",
	} {
		request := post("multipart/form-data; boundary=b", "--b\r\nContent-Disposition: form-data; "+head+"\r\n\r\n1\r\n--b--")
		if got, losses, err := apply(t, request, `{"op":"convert","to":"form"}`); err != nil || len(losses) > 0 || !strings.HasSuffix(got, "\r\n\r\n"+want) {
			t.Errorf("%s: got %q, %v, %v", head, got, losses, err)
		}
	}
}
