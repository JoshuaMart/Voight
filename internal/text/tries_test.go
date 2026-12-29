package text

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/internal/service"
)

// A series takes a line for each group. What is worth a look is there however many tries
// the group has.
func TestSeries(t *testing.T) {
	reference := answered("e2", 200)
	page := service.NewBytes([]byte("Bad month 13"))
	many := service.TryGroup{Same: true, First: reference.Exchanges[0].Exchange}
	for i := range 20 {
		many.Tries = append(many.Tries, service.Tried{ID: fmt.Sprintf("e%d", i+3), Value: fmt.Sprintf("site=%d", i), Slow: i == 17, WaitMS: new(5200.0)})
		if i == 15 {
			many.Tries[i].Shown = []string{"the header location", "the page"}
		}
	}
	got := Replay(&service.Replay{Tries: &service.Tries{
		Reference: &service.Replay{Sequence: reference}, Total: 30, Sent: 22, Next: new(22), Stopped: "try 21 (month=x\n) got no answer, as e24",
		Groups: []service.TryGroup{many,
			{First: service.Exchange{ID: "e23", Status: 302, Type: "text/html", ResponseSize: 12, Outcome: "complete"}, Headers: []service.Field{{Name: "location", Value: "/login"}}, Removed: []string{"etag", "vary"},
				Tries: []service.Tried{{ID: "e23", Value: "month=13"}}, Body: &service.Excerpt{Content: page, Size: 12}},
			{First: service.Exchange{ID: "e24", Outcome: "timeout"}, Tries: []service.Tried{{ID: "e24", Value: "month=x\n"}}},
		},
	}})
	for _, want := range []string{
		"the series ended: try 21 (month=x\\n) got no answer, as e24\nnot sent: 8 of the 30 tries: once a request that worked before has answered again, go on with the same call and --from 22\n",
		"\n22 tries sent, 2 other answers than that of the reference\n",
		"same as e2  20 tries: site=0 (e3)  ", "site=9 (e12)  site=15 (e18, the value is in the header location, the page)  site=17 (e20, SLOW: 5200 ms)  8 more, up to e22\n",
		"\n302  text/html  12 B  1 try: month=13 (e23)\n  headers that the reference has not:\n--- target data", "\nlocation: /login\n", "\n  without the header etag, vary\n  body, 12 bytes:\n--- target data",
		"\nno response, timeout  1 try: month=x\\n (e24)\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
}

func TestSeriesOfEchoes(t *testing.T) {
	reference := answered("e2", 200)
	got := Replay(&service.Replay{Tries: &service.Tries{Reference: &service.Replay{Sequence: reference}, Total: 2, Sent: 2, Groups: []service.TryGroup{{Same: true, Tries: []service.Tried{
		{ID: "e3", Value: "id={}zq", Sent: "7zq", Echoed: true, Shown: []string{"the page"}}, {ID: "e4", Value: "id=8", Edited: []string{"the page, as zqb"}},
	}}}}})
	if want := "\nsame as e2  1 try: id=8 (e4, an edited value is in the page, as zqb)\nsame as e2 but for the value sent, which comes back  1 try: id={}zq, sent as 7zq (e3, the value is in the page)\n"; !strings.HasSuffix(got, want) {
		t.Errorf("got %s", got)
	}
}

func TestSeriesAgainst(t *testing.T) {
	reference := answered("e2", 200)
	reference.Exchanges[0].At = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	other := service.TryGroup{First: service.Exchange{ID: "e3", Status: 200, Outcome: "complete"}, Tries: []service.Tried{{ID: "e3", Value: "a=1"}}}
	got := Replay(&service.Replay{Tries: &service.Tries{
		Reference: &service.Replay{Sequence: reference}, Recorded: true, Total: 2, Sent: 2, Groups: []service.TryGroup{other, other},
		Varying: []string{"line 4", "markup line 2"}, Unsure: true,
	}})
	for _, want := range []string{
		"the reference, recorded on 2026-01-02 03:04 and not sent again:\ne2  ", "\nleft out of the groups, since it changes between two sends: line 4, markup line 2\n", "\nmany answers are alone: if the page changes at each send, --noise in place of --against makes better groups",
	} {
		if !strings.Contains(got, want) || strings.Contains(got, "sent first") {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
}

// The answer stays short, whatever the values and however many the page shows.
func TestSeriesIsShort(t *testing.T) {
	reference := answered("e2", 200)
	groups := []service.TryGroup{{Same: true, First: reference.Exchanges[0].Exchange}}
	for i := range 100 {
		one := service.Tried{ID: fmt.Sprintf("e%d", i+3), Value: "q=" + strings.Repeat("<script>", 60), Shown: []string{"the page"}}
		groups[0].Tries = append(groups[0].Tries, one)
	}
	got := Replay(&service.Replay{Tries: &service.Tries{Reference: &service.Replay{Sequence: reference}, Total: 100, Sent: 100, Groups: groups}})
	if len(got) > 3000 || !strings.Contains(got, "88 more, up to e102, 88 of them slow or with the value in the answer") || !strings.Contains(got, "...(482 bytes) (e3, ") {
		t.Errorf("%d bytes:\n%s", len(got), got)
	}
}

// A series that the time ended says what would send more.
func TestLateTries(t *testing.T) {
	reference := &service.Sequence{Exchanges: []service.Answer{{Exchange: service.Exchange{ID: "e1", Status: 200, Outcome: "complete"}}}}
	got := Replay(&service.Replay{Tries: &service.Tries{Reference: &service.Replay{Sequence: reference}, Total: 5, Sent: 1, Next: new(1), Late: true}})
	if !strings.Contains(got, "not sent: 4 of the 5 tries, for lack of time: ") || !strings.Contains(got, "so a shorter timeout sends more. Go on with the same call and --from 1\n") {
		t.Errorf("got %s", got)
	}
}

// The time of the first byte is not that of the answer.
func TestTimes(t *testing.T) {
	first, whole := 237.0, 2300.0
	for want, one := range map[string]*float64{"237 ms": nil, "237 ms, whole in 2300 ms": &whole} {
		if got := times(&first, one); got != want {
			t.Errorf("got %s, and not %s", got, want)
		}
	}
}
