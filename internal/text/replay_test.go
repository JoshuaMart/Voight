package text

import (
	"regexp"
	"strings"
	"testing"

	"github.com/JoshuaMart/voight/internal/compare"
	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/service"
)

// same compares an answer with what it should be, whatever its marker.
func same(t *testing.T, got, want string) {
	t.Helper()
	got = regexp.MustCompile(`--- (target data|end) [a-z0-9]{10} ---`).ReplaceAllString(got, "--- $1 ---")
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func answered(id string, status int) *service.Sequence {
	return &service.Sequence{ID: "s1", Exchanges: []service.Answer{{Exchange: service.Exchange{ID: id, Actor: "owner", Method: "GET", Scheme: "http", Host: "a", Port: 80, Path: "/", Status: status, Outcome: "complete"}}}}
}

// An agent that tests an access control is told all that may explain the answer in
// another way.
func TestReplayAsAnotherAccount(t *testing.T) {
	r := &service.Replay{Sequence: answered("e2", 403), Lost: []edit.Loss{{Field: "f", What: "it is gone"}}, As: &service.Applied{
		Name: "bob", Same: true, Doubt: "it goes to /login\n", Renewed: []string{"sid"},
		Authentication: edit.Authentication{
			Removed: []string{"cookie sid"}, Cookies: []string{"lang", "PHPSESSID"},
			Suspects: []string{"cookie PHPSESSID"}, CSRF: []string{"header X-CSRF"}, Unread: "it is compressed",
		},
	}}
	same(t, Replay(r), `e2  GET http://a/  403  0 B
as bob: removed cookie sid; added nothing
  cookies kept: lang, PHPSESSID
  the original was sent with these same values
  KEPT, and may authenticate the original account: cookie PHPSESSID. Declare it in an identity, or remove it with an edit
  looks like a token against forged requests, bound to a session: header X-CSRF. A refusal may come from it, and not from an access control
  the tokens were not looked for in the body: it is compressed
  THE SESSION OF bob MAY BE OVER: it goes to /login\n. Voight does not renew it
  the response gives new values to sid: the identity keeps the old ones, take them with configure
lost in the conversion: f: it is gone
`)
}

// Each account has a line first, the one that was not sent too.
func TestSeveralAccounts(t *testing.T) {
	other := &service.Replay{Sequence: answered("e3", 200), Comparison: &service.Comparison{Before: service.Exchange{ID: "e1", Status: 200}, After: service.Exchange{ID: "e3", Status: 200}, How: compare.Unlike}}
	got := Replay(&service.Replay{Accounts: []service.Account{
		{Name: "alice", Error: &service.Error{Message: "not sent: no", Exchanges: []string{"e2"}}},
		{Name: "bob", Replay: other},
		{Name: "carol", Replay: &service.Replay{Sequence: &service.Sequence{ID: "s4"}}},
	}})
	same(t, got, `alice  not sent: no
recorded as e2
bob  e3  GET http://a/  200  0 B  its body differs from the original
carol  s4 has no exchange

e3  GET http://a/  200  0 B
diff with e1: status 200 for both
the bodies have nothing in common

`)
}

func TestLosses(t *testing.T) {
	var lost []edit.Loss
	for range 22 {
		lost = append(lost, edit.Loss{Field: "a\n", What: "it is gone"})
	}
	lost[1].Field = ""
	got := Draft(&service.Draft{Request: service.NewBytes([]byte("GET / HTTP/1.1\r\n\r\n")), Lost: lost, Note: "a note"})
	same(t, got, "not sent: this is what a replay would send\n"+
		`lost in the conversion: a\n: it is gone`+"\nlost in the conversion: it is gone\n"+strings.Repeat(`lost in the conversion: a\n: it is gone`+"\n", 18)+
		"cut: 2 more losses of the conversion\na note\n--- target data ---\nGET / HTTP/1.1\n\n--- end ---\n")
}

func TestComparisonText(t *testing.T) {
	p := func(s string) *string { return &s }
	wait := []float64{9, 1200}
	before := service.Exchange{ID: "e1", Actor: "owner", Method: "GET", Scheme: "http", Host: "a", Port: 80, Path: "/", Status: 200, Type: "text/html", ResponseSize: 999, WaitMS: &wait[0], Outcome: "complete"}
	after := before
	after.ID, after.Status, after.Type, after.ResponseSize, after.WaitMS, after.Protocol = "e2", 500, "text/plain", 1_000_000, &wait[1], "h2"
	lines := "e1  GET http://a/  200  text/html  999 B  9.0 ms\ne2  GET http://a/  500  text/plain  1.0 MB  1200 ms  HTTP/2\n"
	same(t, Comparison(&service.Comparison{
		Before: before, After: after, How: compare.ByMarkup, Count: 5, Headers: []compare.Difference{{Where: "Server", Before: p("x")}},
		Body:  []compare.Difference{{Where: "line 1", After: p("y")}, {Where: "line 2", Before: p("a"), After: p("b")}, {Where: "line 3", Before: p("a\nb"), After: p("c")}},
		Noise: strings.Split("a,b,c,d,e,f,g,h,i,j,k,l", ","), NoiseFrom: "e3",
	}), lines+`diff with e1: version HTTP/1.1 -> HTTP/2, status 200 -> 500, type text/html -> text/plain, size 999 B -> 1.0 MB, time 9.0 ms -> 1200 ms
the text of the page is the same, its markup is not
--- target data ---
header Server: removed x
line 1: added y
line 2: a -> b
line 3:
- a
- b
+ c
--- end ---
cut: 1 of 5 differences left, read on with: compare e1 e2 --noise-from e3 --from 4
the original was sent again as e3, and what changes by itself is left out: a, b, c, d, e, f, g, h, i, j, 2 more
`)
	// What is the same is said too, and what cannot be compared.
	twin := before
	twin.ID = "e2"
	lines = "e1  GET http://a/  200  text/html  999 B  9.0 ms\ne2  GET http://a/  200  text/html  999 B  9.0 ms\ndiff with e1: status 200 for both"
	for want, c := range map[string]service.Comparison{
		", same body\n": {SameBody: true, How: compare.ByByte},
		"\nthe bodies differ, and are not text\n": {How: compare.ByByte},
		"\nthe bodies have nothing in common\n":   {How: compare.Unlike},
		"\nthe markup of the page differs too, in 8 places\ncut: 9 of 9 differences left, read on with: compare e1 e2 --from 0\n": {How: compare.ByText, Count: 9, Markup: 8},
		"\nnothing else differs than what changes by itself\nthe original was sent again as e3, and nothing was left out\n":       {How: compare.ByPath, NoiseFrom: "e3"},
		"\nnothing else differs than what changes by itself\nno second answer\n":                                                  {How: compare.ByPath, NoNoise: "no second answer"},
	} {
		c.Before, c.After = before, twin
		same(t, Comparison(&c), lines+want)
	}
}
