package edit

import (
	"strings"
	"testing"

	"encoding/json/jsontext"
)

// A value goes where the one before was, with its bytes for {}, and nothing else changes
// but the length.
func TestPlace(t *testing.T) {
	const head = "POST /a%2Fb?x=1%2f2&y&z= HTTP/1.1\r\nHost: h\r\nCookie: s=q%3b; t=1\r\n"
	post := func(contentType, body string) string {
		return head + "Content-Type: " + contentType + "\r\nContent-Length: " + strings.Repeat("0", 3-len(length(body))) + length(body) + "\r\n\r\n" + body
	}
	const form, js, multi = "application/x-www-form-urlencoded", "application/json", "multipart/form-data; boundary=b"
	one := 1
	for _, test := range []struct {
		name, request string
		edit          Edit
		before, after string
		want          string // in the request
	}{
		{"query", post(form, ""), Edit{Part: "query", Name: "x", Value: jsontext.Value(`"{}zq<"`)}, "1%2f2", "1%2f2zq%3C", "?x=1%2f2zq%3C&y&z= "},
		{"no equals", post(form, ""), Edit{Part: "query", Name: "y", Value: jsontext.Value(`"{}a"`)}, "", "a", "&y=a&z= "},
		{"empty", post(form, ""), Edit{Part: "query", Name: "z", Value: jsontext.Value(`"{}{}a"`)}, "", "a", "&z=a "},
		{"raw", post(form, ""), Edit{Part: "query", Name: "x", Raw: true, Value: jsontext.Value(`"<{}>"`)}, "1%2f2", "<1%2f2>", "?x=<1%2f2>&y"},
		{"whole query", post(form, ""), Edit{Part: "query", Value: jsontext.Value(`"{}&w=1"`)}, "x=1%2f2&y&z=", "x=1%2f2&y&z=&w=1", "&z=&w=1 "},
		{"path", post(form, ""), Edit{Part: "path", Value: jsontext.Value(`"{}/../c"`)}, "/a%2Fb", "/a%2Fb/../c", "POST /a%2Fb/../c?x="},
		{"part of the path", post(form, ""), Edit{Part: "path", Find: "b", Value: jsontext.Value(`"{}{}"`)}, "b", "bb", "POST /a%2Fbb?x="},
		{"cookie", post(form, ""), Edit{Part: "cookie", Name: "s", Value: jsontext.Value(`"{};"`)}, "q%3b", "q%3b%3B", "s=q%3b%3B; t=1"},
		{"header", post(form, ""), Edit{Part: "header", Name: "host", Value: jsontext.Value(`"{}.x"`)}, "h", "h.x", "Host: h.x\r\n"},
		{"form", post(form, "a=%41&a=2"), Edit{Part: "form", Name: "a", Index: &one, Value: jsontext.Value(`"{}000"`)}, "2", "2000", "Content-Length: 12\r\n\r\na=%41&a=2000"},
		{"text", post(js, `{"a":"b\n","n":12}`), Edit{Part: "json", Name: "a", Value: jsontext.Value(`"{}\""`)}, `"b\n"`, `"b\n\""`, `{"a":"b\n\"","n":12}`},
		{"escapes", post(js, `{"a":"b\u0041"}`), Edit{Part: "json", Name: "a", Value: jsontext.Value(`"{}\u0027\/"`)}, `"b\u0041"`, `"b\u0041\u0027\/"`, `{"a":"b\u0041\u0027\/"}`},
		{"number", post(js, `{"n":12}`), Edit{Part: "json", Name: "n", Value: jsontext.Value(`"{}zq"`)}, `12`, `"12zq"`, `{"n":"12zq"}`},
		{"object", post(js, `{"n":12}`), Edit{Part: "json", Name: "n", Value: jsontext.Value(`{}`)}, `12`, `{}`, `{"n":{}}`},
		{"part", post(multi, "--b\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\nv\r\n--b--"), Edit{Part: "form", Name: "a", Value: jsontext.Value(`"{}{}"`)}, "v", "vv", "\r\n\r\nvv\r\n--b--"},
	} {
		test.edit.Op = "set"
		out, placed, err := Place([]byte(test.request), false, test.edit, false, false, nil)
		if err != nil {
			t.Errorf("%s: %v", test.name, err)
			continue
		}
		if !placed.Known || string(placed.Before) != test.before || string(placed.After) != test.after || !strings.HasPrefix(string(out[placed.At:]), test.after) || !strings.Contains(string(out), test.want) {
			t.Errorf("%s: %q becomes %q, %v, in\n%s", test.name, placed.Before, placed.After, placed.Known, out)
		}
	}

	out, _, err := Place([]byte(post(form, "")), false, Edit{Op: "set", Part: "query", Name: "x", Value: jsontext.Value(`"{}"`)}, false, true, nil)
	if err != nil || !strings.Contains(string(out), "?x=%7B%7D&y") {
		t.Errorf("literal: %v\n%s", err, out)
	}
	// Its place is not known in chunks: a value leaves, and {} does not.
	chunked := head + "Content-Type: " + form + "\r\nTransfer-Encoding: chunked\r\n\r\n3\r\na=1\r\n0\r\n\r\n"
	if _, placed, err := Place([]byte(chunked), false, Edit{Op: "set", Part: "form", Name: "a", Value: jsontext.Value(`"2"`)}, false, false, nil); err != nil || placed.Known {
		t.Errorf("chunks: %+v, %v", placed, err)
	}
	if _, _, err := Place([]byte(chunked), false, Edit{Op: "set", Part: "form", Name: "a", Value: jsontext.Value(`"{}2"`)}, false, false, nil); err == nil {
		t.Error("{} left in chunks")
	}
}

func length(s string) string {
	digits := ""
	for n := len(s); n > 0 || digits == ""; n /= 10 {
		digits = string(rune('0'+n%10)) + digits
	}
	return digits
}
