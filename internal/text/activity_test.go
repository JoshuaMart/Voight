package text

import (
	"testing"
	"time"

	"github.com/JoshuaMart/voight/internal/service"
)

// A callback stands where it came, and what an agent writes adds no line.
func TestActivityLines(t *testing.T) {
	at := func(second int) time.Time { return time.Date(2026, 1, 2, 3, 4, second, 0, time.UTC) }
	content := service.NewBytes([]byte("GET /a\nHost: b\n"))
	got := Activity(&service.Activity{
		Agents: []service.Agent{{Name: "bob", Actor: "agent:bob", Calls: 4, Last: at(9)}},
		Calls: []service.Call{
			{ID: "c4", Actor: "agent:bob", At: at(8), Name: "oob", About: "e2", Asked: "wait 30s"},
			{ID: "c3", Actor: "agent:bob", At: at(5), Ended: at(6), Name: "note", About: "e2", Asked: "one\nc9  two"},
			{ID: "c2", Actor: "agent:bob", At: at(3), Ended: at(3), Name: "sequence", Made: 3, Statuses: map[int]int{200: 1, 0: 2}, Exchanges: []service.Exchange{{ID: "e3"}}},
			{ID: "c1", Actor: "agent:bob", At: at(1), Ended: at(1), Name: "replay", About: "e1", Error: "not sent", Exchanges: []service.Exchange{{ID: "e2", NotSent: "no"}}},
		},
		Callbacks: []service.Interaction{{ID: "i1", Hook: "h1", Exchange: "e2", Type: "http", At: at(4), Source: "192.0.2.1", Content: &service.Excerpt{Content: content}}, {ID: "i0", Hook: "h1", Type: "dns", At: at(0), Source: "192.0.2.1"}},
		Before:    "c1",
	})
	want := `bob  4 calls, the last one at 2026-01-02T03:04:09Z
c4  2026-01-02T03:04:08Z  bob  oob e2  wait 30s  running
c3  2026-01-02T03:04:05Z  bob  note e2  one\nc9  two
i1  2026-01-02T03:04:04Z  callback of e2  HTTP from 192.0.2.1  GET /a
c2  2026-01-02T03:04:03Z  bob  sequence  made e3 and 2 more: 2 x no response, 1 x 200
c1  2026-01-02T03:04:01Z  bob  replay e1  FAILED: not sent  made e2: not sent
i0  2026-01-02T03:04:00Z  callback of h1  DNS from 192.0.2.1
more: add --before c1
`
	if got != want {
		t.Errorf("got\n%s", got)
	}
}
