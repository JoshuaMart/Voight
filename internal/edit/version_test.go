package edit

import (
	"fmt"
	"strings"
	"testing"

	"encoding/json/v2"
)

const listed = "HTTP/2\n:method: POST\n:scheme: https\n:authority: lab.test\n:path: /a?id=1\ncookie: a=1\ncookie: b=2\ncontent-type: application/x-www-form-urlencoded\ncontent-length: 7\nx: a\\r\\nb\n\nc=1&d=2"

func TestEditsOnAListing(t *testing.T) {
	for _, test := range []struct{ edit, from, to string }{
		{`{"op":"set","part":"method","value":"PUT"}`, "POST", "PUT"},
		{`{"op":"set","part":"query","name":"id","value":"2"}`, "id=1", "id=2"},
		{`{"op":"set","part":"cookie","name":"b","value":"3"}`, "b=2", "b=3"},
		{`{"op":"remove","part":"cookie","name":"a"}`, "cookie: a=1\n", ""},
		{`{"op":"add","part":"cookie","name":"c","value":"3"}`, "b=2", "b=2; c=3"},
		{`{"op":"set","part":"header","name":"Host","value":"evil"}`, "lab.test", "evil"},
		{`{"op":"set","part":"header","name":":path","value":"/b"}`, "/a?id=1", "/b"},
		{`{"op":"add","part":"header","name":"X-New","value":"1"}`, "a\\r\\nb\n", "a\\r\\nb\nx-new: 1\n"},
		{`{"op":"add","part":"header","name":"X-New","value":"1\r\nY: 2","raw":true}`, "a\\r\\nb\n", "a\\r\\nb\nX-New: 1\\r\\nY\x3a 2\n"},
		{`{"op":"set","part":"form","name":"d","value":"22"}`, "length: 7|d=2", "length: 8|d=22"},
		{`{"op":"set","part":"header","name":"content-length","value":"0"}`, "length: 7", "length: 0"},
		{`{"op":"convert","to":"json"}`, "x-www-form-urlencoded\ncontent-length: 7|c=1&d=2", "json\ncontent-length: 17|{\"c\":\"1\",\"d\":\"2\"}"},
		{`{"op":"convert","to":"GET"}`, "POST|?id=1|content-type: application/x-www-form-urlencoded\ncontent-length: 7\n|\n\nc=1&d=2", "GET|?id=1&c=1&d=2||\n\n"},
	} {
		want := listed
		from, to := strings.Split(test.from, "|"), strings.Split(test.to, "|")
		for i := range from {
			want = strings.Replace(want, from[i], to[i], 1)
		}
		var list []Edit
		if err := json.Unmarshal([]byte("["+test.edit+"]"), &list); err != nil {
			t.Fatal(err)
		}
		got, _, err := Apply([]byte(listed), true, list, nil)
		if err != nil || string(got) != want {
			t.Errorf("%s gives\n%s\nwant\n%s\n%v", test.edit, got, want, err)
		}
	}
}

// Host stands for :authority there, and no other name does.
func TestListingWithoutTheHeader(t *testing.T) {
	_, _, err := Apply([]byte(listed), true, []Edit{{Op: "set", Part: "header", Name: "X-None", Value: []byte(`"1"`)}}, nil)
	if err == nil || !strings.Contains(err.Error(), `none of the headers is named "X-None"`) {
		t.Errorf("got %v", err)
	}
}

func TestVersions(t *testing.T) {
	const old = "POST /a?b=1 HTTP/1.1\r\nHost: lab.test\r\nConnection: keep-alive\r\nX-A: 1\r\nCookie: a=1; b=2\r\nTE: trailers\r\nTransfer-Encoding: chunked\r\n\r\n4\r\nbody\r\n0\r\nSum: 1\r\n\r\n"
	got, losses, err := ToHTTP2([]byte(old), "https", "other")
	want := "HTTP/2\n:method: POST\n:scheme: https\n:authority: lab.test\n:path: /a?b=1\nx-a: 1\ncookie: a=1; b=2\nte: trailers\nHTTP/2 trailers\nsum: 1\n\nbody"
	if err != nil || string(got) != want || len(losses) != 3 {
		t.Errorf("got\n%s\n%v, %v", got, losses, err)
	}
	for _, bad := range []string{"GET / HTTP/1.1\r\nContent-Length: 1\r\nContent-Length: 2\r\n\r\nabc", "GET / HTTP/1.1\r\n\r\nGET / HTTP/1.1\r\n\r\n", "GET / HTTP/1.1\r\nHo"} {
		if got, _, err := ToHTTP2([]byte(bad), "https", "a"); err == nil {
			t.Errorf("%q gives %q", bad, got)
		}
	}
	if got, _, err := ToHTTP2([]byte("GET / HTTP/1.1\r\nContent-Length: 0\r\n\r\n"), "https", "a:8443"); err != nil || string(got) != "HTTP/2\n:method: GET\n:scheme: https\n:authority: a:8443\n:path: /\ncontent-length: 0\n\n" {
		t.Errorf("got %q: %v", got, err)
	}

	got, losses, err = ToHTTP1([]byte(listed), "https")
	want = "POST /a?id=1 HTTP/1.1\r\nHost: lab.test\r\ncookie: a=1; b=2\r\ncontent-type: application/x-www-form-urlencoded\r\ncontent-length: 7\r\nx: a\r\nb\r\n\r\nc=1&d=2"
	if err != nil || string(got) != want || fmt.Sprint(losses) != "[{x it has a line break, which starts another line in HTTP/1.1} {cookie its 2 fields are one header}]" {
		t.Errorf("got\n%s\n%v, %v", got, losses, err)
	}
	got, losses, _ = ToHTTP1([]byte("HTTP/2\n:method: GET /x\n:path: /\n:path: /b\n:scheme: http\n:protocol: websocket\nhost: b\n:authority: a\nHTTP/2 trailers\na: b\n\n"), "https")
	if string(got) != "GET /x / HTTP/1.1\r\nHost: a\r\nhost: b\r\n\r\n" || len(losses) != 5 {
		t.Errorf("got\n%s\n%v", got, losses)
	}
	// A length or a host given twice would make the request another test.
	for listing, want := range map[string]string{
		":method: POST\n:path: /\n":                              "POST / HTTP/1.1\r\nContent-Length: 0\r\n\r\n",
		":method: POST\n:path: /\ncontent-length: 0\nx: 1\n":     "POST / HTTP/1.1\r\ncontent-length: 0\r\nx: 1\r\n\r\n",
		":method: GET\n:path: /\n:authority: a\nx: 1\nhost: a\n": "GET / HTTP/1.1\r\nx: 1\r\nhost: a\r\n\r\n",
		":method: GET\n:path: /\n:authority: a\nx: a\n":          "GET / HTTP/1.1\r\nHost: a\r\nx: a\r\n\r\n",
	} {
		if got, _, err := ToHTTP1([]byte("HTTP/2\n"+listing+"\n"), "https"); string(got) != want || err != nil {
			t.Errorf("%q: got %q, %v", listing, got, err)
		}
	}
}
