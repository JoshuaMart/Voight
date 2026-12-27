package proxy

import (
	"bytes"
	"compress/gzip"
	"slices"
	"strings"
	"testing"

	"github.com/JoshuaMart/voight/engine"
)

func compileRules(t *testing.T, rules ...Rule) *Ruleset {
	t.Helper()
	for i := range rules {
		rules[i].ID = "r" + string(rune('1'+i))
	}
	set, _, err := Compile(rules)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func TestCompileRefuses(t *testing.T) {
	for want, r := range map[string]Rule{
		`"on" is`:              {Part: "line", Action: "replace", Find: "a"},
		`"part" is`:            {On: "request", Action: "replace", Find: "a"},
		`"action" is`:          {On: "request", Part: "line", Find: "a"},
		`needs its "name"`:     {On: "request", Part: "header", Action: "add", With: "a"},
		`has a "name"`:         {On: "request", Part: "body", Action: "add", With: "a", Name: "b"},
		"to add":               {On: "request", Part: "body", Action: "add", With: "a", Find: "b"},
		"added to the start":   {On: "request", Part: "line", Action: "add", With: "a"},
		"what to add":          {On: "request", Part: "body", Action: "add"},
		"takes the place":      {On: "request", Part: "body", Action: "remove", Find: "a", With: "b"},
		"text to look for":     {On: "response", Part: "body", Action: "replace", With: "b"},
		"regular expression":   {On: "response", Part: "header", Name: "a", Action: "replace", Regexp: true},
		"has no status":        {On: "request", Part: "line", Action: "remove", Find: "a", If: When{Status: "200"}},
		"missing closing":      {On: "request", Part: "line", Action: "remove", Find: "(", Regexp: true},
		`"20" is not a status`: {On: "response", Part: "line", Action: "remove", Find: "a", If: When{Status: "20"}},
		`"xx4" is not`:         {On: "response", Part: "line", Action: "remove", Find: "a", If: When{Status: "xx4"}},
		"r9: ":                 {ID: "r9"},
		"host":                 {On: "request", Part: "line", Action: "remove", Find: "a", If: When{Host: "a b"}},
	} {
		if _, _, err := Compile([]Rule{r}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: got %v, want %q", r, err, want)
		}
	}
}

func TestRulesOnHeads(t *testing.T) {
	const request = "GET /a?x=1 HTTP/1.1\r\nHost: lab.test\r\nCookie: role=user; id=1\r\ncookie: other\r\n\r\n"
	const response = "HTTP/1.1 403 Forbidden\r\nServer: a\r\nX: 1\r\n\r\n"
	for name, test := range map[string]struct {
		head  string
		rule  Rule
		want  string
		notes string
	}{
		"the line":                 {request, Rule{Part: "line", Action: "replace", Find: "x=1", With: "x=$1"}, strings.Replace(request, "x=1", "x=$1", 1), "r1 changed the request"},
		"the line, by a pattern":   {request, Rule{Part: "line", Action: "replace", Find: `x=(\d)`, Regexp: true, With: "y=${1}0"}, strings.Replace(request, "x=1", "y=10", 1), "r1 changed the request"},
		"a part of a header":       {request, Rule{Part: "header", Name: "COOKIE", Action: "replace", Find: "user", With: "admin"}, strings.Replace(request, "user", "admin", 1), "r1 changed the request"},
		"whole values":             {request, Rule{Part: "header", Name: "Cookie", Action: "replace", With: "z$1"}, "GET /a?x=1 HTTP/1.1\r\nHost: lab.test\r\nCookie: z$1\r\ncookie: z$1\r\n\r\n", "r1 changed the request"},
		"a header more":            {request, Rule{Part: "header", Name: "X-New", Action: "add", With: "1"}, strings.TrimSuffix(request, "\r\n") + "X-New: 1\r\n\r\n", "r1 changed the request"},
		"headers less":             {request, Rule{Part: "header", Name: "cookie", Action: "remove"}, "GET /a?x=1 HTTP/1.1\r\nHost: lab.test\r\n\r\n", "r1 changed the request"},
		"a header less, by value":  {request, Rule{Part: "header", Name: "cookie", Action: "remove", Find: "other"}, strings.Replace(request, "cookie: other\r\n", "", 1), "r1 changed the request"},
		"the line of a response":   {response, Rule{On: "response", Part: "line", Action: "replace", Find: "403 Forbidden", With: "200 OK"}, strings.Replace(response, "403 Forbidden", "200 OK", 1), "r1 changed the response"},
		"a header of a response":   {response, Rule{On: "response", Part: "header", Name: "server", Action: "remove"}, strings.Replace(response, "Server: a\r\n", "", 1), "r1 changed the response"},
		"nothing found":            {request, Rule{Part: "line", Action: "replace", Find: "zzz", With: "y"}, request, ""},
		"the same in the place":    {request, Rule{Part: "line", Action: "replace", Find: "x", With: "x"}, request, ""},
		"no header of this name":   {request, Rule{Part: "header", Name: "None", Action: "remove"}, request, ""},
		"another host":             {request, Rule{Part: "line", Action: "remove", Find: "x", If: When{Host: "other.test"}}, request, ""},
		"its host, by a wildcard":  {request, Rule{Part: "line", Action: "remove", Find: "?x=1", If: When{Host: "*.Lab.test", Method: "get", Path: "/a"}}, strings.Replace(request, "?x=1", "", 1), "r1 changed the request"},
		"another method":           {request, Rule{Part: "line", Action: "remove", Find: "x", If: When{Method: "POST"}}, request, ""},
		"another path":             {request, Rule{Part: "line", Action: "remove", Find: "x", If: When{Path: "/b"}}, request, ""},
		"a class of status":        {response, Rule{On: "response", Part: "line", Action: "remove", Find: "Forbidden", If: When{Status: "4XX"}}, strings.Replace(response, "Forbidden", "", 1), "r1 changed the response"},
		"another class of status":  {response, Rule{On: "response", Part: "line", Action: "remove", Find: "Forbidden", If: When{Status: "5xx"}}, response, ""},
		"another status":           {response, Rule{On: "response", Part: "line", Action: "remove", Find: "Forbidden", If: When{Status: "404"}}, response, ""},
		"another type":             {response, Rule{On: "response", Part: "line", Action: "remove", Find: "Forbidden", If: When{Type: "json"}}, response, ""},
		"what is for the response": {request, Rule{On: "response", Part: "line", Action: "remove", Find: "x"}, request, ""},
	} {
		t.Run(name, func(t *testing.T) {
			on := "response"
			if test.rule.On == "" {
				test.rule.On = "request"
			}
			var m *engine.Message
			status := 0
			if test.head == request {
				on = "request"
				req, _ := engine.ParseRequest([]byte(request))
				m = &req.Message
			} else {
				resp, _ := engine.ParseResponse([]byte(response), "")
				m, status = &resp.Message, resp.Status
			}
			head, body := compileRules(t, test.rule).matching(on, asked{"www.lab.test", "GET", "/a?x=1"}, m, status)
			got, notes := applyHead(head, []byte(test.head), false)
			if string(got) != test.want || strings.Join(notes, "|") != test.notes || len(body) != 0 {
				t.Errorf("got %q, %q", got, notes)
			}
		})
	}
}

// The rules apply one after the other, each to what the one before left.
func TestRulesInOrder(t *testing.T) {
	set := compileRules(t,
		Rule{On: "request", Part: "line", Action: "replace", Find: "one", With: "two"},
		Rule{On: "request", Part: "header", Name: "X", Action: "add", With: "one"},
		Rule{On: "request", Part: "line", Action: "replace", Find: "two", With: "three"})
	const raw = "GET /one HTTP/1.1\r\n\r\n"
	req, _ := engine.ParseRequest([]byte(raw))
	head, _ := set.matching("request", asked{}, &req.Message, 0)
	got, notes := applyHead(head, []byte(raw), false)
	if want := []string{"r1 changed the request", "r2 changed the request", "r3 changed the request"}; string(got) != "GET /three HTTP/1.1\r\nX: one\r\n\r\n" || !slices.Equal(notes, want) {
		t.Errorf("got %q, %q", got, notes)
	}
}

func gzipped(s string) string {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	w.Write([]byte(s))
	w.Close()
	return b.String()
}

func TestRulesOnBodies(t *testing.T) {
	replace := Rule{On: "response", Part: "body", Action: "replace", Find: "admin", With: "root"}
	for name, test := range map[string]struct {
		raw  string
		rule Rule
		want string // "" when it passes as it is
		note string
	}{
		"sized":                        {"HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nadmin", replace, "HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\nroot", "r1 changed the response"},
		"in chunks":                    {"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nad\r\n3\r\nmin\r\n0\r\n\r\n", replace, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n4\r\nroot\r\n0\r\n\r\n", "r1 changed the response"},
		"compressed":                   {"HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\n\r\n" + gzipped("the admin"), replace, "HTTP/1.1 200 OK\r\n\r\nthe root", "r1 changed the response"},
		"compressed twice":             {"HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\nX: 1\r\ncontent-encoding: gzip\r\n\r\n" + gzipped(gzipped("the admin")), replace, "HTTP/1.1 200 OK\r\nX: 1\r\n\r\nthe root", "r1 changed the response"},
		"compressed, without the text": {"HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\n\r\n" + gzipped("nobody"), replace, "", ""},
		"compressed in a way unknown":  {"HTTP/1.1 200 OK\r\nContent-Encoding: zzz\r\n\r\nadmin", replace, "", "r1 failed on the response, which passed without it: "},
		"broken":                       {"HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\n\r\nadmin", replace, "", "r1 failed on the response"},
		"more":                         {"HTTP/1.1 200 OK\r\nContent-Length: 1\r\n\r\na", Rule{On: "response", Part: "body", Action: "add", With: "$1"}, "HTTP/1.1 200 OK\r\nContent-Length: 3\r\n\r\na$1", "r1 changed the response"},
		"less":                         {"POST / HTTP/1.1\r\nContent-Length: 5\r\n\r\na1b22", Rule{On: "request", Part: "body", Action: "remove", Regexp: true, Find: `\d+`}, "POST / HTTP/1.1\r\nContent-Length: 2\r\n\r\nab", "r1 changed the request"},
	} {
		got, notes := applyBody(compileRules(t, test.rule).rules, []byte(test.raw), "GET", false)
		want := test.want
		if want == "" {
			want = test.raw
		}
		if string(got) != want || !strings.HasPrefix(strings.Join(notes, "|"), test.note) || (test.note == "") != (len(notes) == 0) {
			t.Errorf("%s: got %q, %q", name, got, notes)
		}
	}
}

// A rule that would make a body too large fails, and leaves the others.
func TestRuleThatInflates(t *testing.T) {
	const times, each = 992, (maxRuleContent - 32) / 992 // which fill it to the last byte
	start, many := strings.Repeat("z", 29), strings.Repeat("a", times)
	for _, test := range []struct {
		each  int
		want  string
		notes string
	}{
		{each, "six" + start + strings.Repeat("b", maxRuleContent-32), "r1 changed the response|r2 changed the response|r3 changed the response"},
		{each + 1, "six" + start + many, "r1 changed the response|r2 failed on the response, which passed without it: the body would be larger than 32 MB|r3 changed the response"},
	} {
		set := compileRules(t,
			Rule{On: "response", Part: "body", Action: "replace", Find: "one", With: "two"},
			Rule{On: "response", Part: "body", Action: "replace", Find: "a", With: strings.Repeat("b", test.each)},
			Rule{On: "response", Part: "body", Action: "replace", Find: "two", With: "six"})
		got, notes := applyBody(set.rules, []byte("HTTP/1.1 200 OK\r\n\r\none"+start+many), "GET", false)
		if string(got) != "HTTP/1.1 200 OK\r\n\r\n"+test.want || strings.Join(notes, "|") != test.notes {
			t.Errorf("%d for each: got %d bytes, %q", test.each, len(got), notes)
		}
	}
}
