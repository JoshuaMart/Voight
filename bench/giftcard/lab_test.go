package giftcard

import (
	"crypto/tls"
	"encoding/json/v2"
	"fmt"
	"io"
	"log"
	"net"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/internal/service"
)

// jitter is that of a good connection to a distant server.
const jitter = 5 * time.Millisecond

const requests = 20

// The same twenty requests, sent in three ways. Each is a sequence as an agent
// writes it: %[1]s is the target, %[2]s the card and %[3]s the session.
const (
	greet = `{"request":{"path":"/"}},{"read":{"responses":1}}`
	ask   = `{"request":{"method":"POST","path":"/redeem","headers":["Cookie: session=%[3]s","Content-Type: application/x-www-form-urlencoded"],"body":"code=%[2]s","times":20%[4]s}}`

	singlePacket = `{"target":"%[1]s","connections":[{"id":"race","protocol":"h2","steps":[` + greet + `,` + ask + `,{"release":true},{"read":{"responses":20}}]}]}`
	oneByOne     = `{"target":"%[1]s","connections":[{"id":"race","protocol":"h2","steps":[` + greet + `,` + ask + `,{"read":{"responses":20}}]}]}`
)

// lastBytes is what HTTP/1.1 has: a connection for each request, and its last byte
// held until all are ready.
func lastBytes(target, code, session string) string {
	var all []string
	body := "code=" + code
	request := fmt.Sprintf("POST /redeem HTTP/1.1\r\nHost: shop\r\nCookie: session=%s\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: %d\r\n\r\n%s", session, len(body), body)
	start, _ := json.Marshal(request[:len(request)-1])
	end, _ := json.Marshal(request[len(request)-1:])
	for i := range requests {
		all = append(all, fmt.Sprintf(`{"id":"c%d","steps":[{"send":{"text":%s}},{"sleep":100},{"barrier":"go"},{"send":{"text":%s}},{"read":{"responses":1}}]}`, i, start, end))
	}
	return fmt.Sprintf(`{"target":%q,"connections":[%s]}`, target, strings.Join(all, ","))
}

func open(t *testing.T, query time.Duration) (*Shop, *service.Service, string) {
	t.Helper()
	shop := New(query)
	server := httptest.NewUnstartedServer(shop)
	server.EnableHTTP2 = true
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = &tls.Config{}
	server.StartTLS()
	t.Cleanup(server.Close)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go Network{Server: server.Listener.Addr().String(), Jitter: jitter}.Serve(listener)
	s, err := service.New(service.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Stop() })
	if _, err := s.Open("race", service.MayCreate); err != nil {
		t.Fatal(err)
	}
	return shop, s, "https://" + listener.Addr().String()
}

func play(t *testing.T, s *service.Service, document string) *service.Sequence {
	t.Helper()
	var r service.SequenceRequest
	if err := json.Unmarshal([]byte(document), &r, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	answer, err := s.Sequence(t.Context(), service.Owner, r)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

// One card is credited several times, each time that it is tried. The other ways and
// the shorter window are there to compare, and their numbers are no promise: they get
// one card, or none, unless VOIGHT_BENCH_RUNS says how many each way gets.
func TestRace(t *testing.T) {
	windows, runs, compared := []time.Duration{time.Millisecond}, 20, 1
	if n, err := strconv.Atoi(os.Getenv("VOIGHT_BENCH_RUNS")); err == nil && n > 0 {
		windows, runs, compared = append(windows, 100*time.Microsecond), n, n
	}
	for _, query := range windows {
		t.Run("queries of "+query.String(), func(t *testing.T) { race(t, query, runs, compared) })
	}
}

func race(t *testing.T, query time.Duration, runs, compared int) {
	shop, s, target := open(t, query)
	try := func(name string, runs int, document func(code, session string) string, check func(*service.Sequence)) (won int) {
		credits := 0
		for range runs {
			code, session := shop.Sell()
			answer := play(t, s, document(code, session))
			times := shop.Credited(code)
			if times == 0 {
				t.Fatalf("%s: the card was never credited: %+v", name, answer.Connections)
			}
			if times > 1 {
				won++
			}
			credits += times
			if check != nil {
				check(answer)
			}
		}
		t.Logf("%-42s won %d times out of %d, a card credited %.1f times on average", name, won, runs, float64(credits)/float64(runs))
		return won
	}
	won := try("HTTP/2, the ends in one packet", runs, func(code, session string) string {
		return fmt.Sprintf(singlePacket, target, code, session, `,"hold":true`)
	}, func(answer *service.Sequence) {
		steps := answer.Connections[0].Steps
		if release := steps[2+requests]; release.Released != requests || release.Packets != 1 {
			t.Errorf("got %+v", release)
		}
		if len(answer.Exchanges) != 1+requests {
			t.Errorf("%d exchanges", len(answer.Exchanges))
		}
	})
	// The shorter window is a tenth of what a busy machine may take to wake a request.
	if query == time.Millisecond && won < runs*9/10 {
		t.Errorf("the race is won %d times out of %d", won, runs)
	}
	try("HTTP/2, one request after the other", compared, func(code, session string) string {
		return fmt.Sprintf(oneByOne, target, code, session, "")
	}, nil)
	try("HTTP/1.1, the last bytes at the same time", compared, func(code, session string) string { return lastBytes(target, code, session) }, nil)
}

// Without a race, a card is good once.
func TestShop(t *testing.T) {
	shop, s, target := open(t, time.Millisecond)
	code, session := shop.Sell()
	for i, want := range []int{200, 409} {
		answer := play(t, s, fmt.Sprintf(`{"target":%q,"connections":[{"id":"a","protocol":"h2","steps":[{"request":{"method":"POST","path":"/redeem","headers":["Cookie: session=%s","Content-Type: application/x-www-form-urlencoded"],"body":"code=%s"}},{"read":{"responses":1}}]}]}`, target, session, code))
		if got := answer.Exchanges[0].Status; got != want {
			t.Errorf("try %d: got %d, want %d", i+1, got, want)
		}
	}
	if n := shop.Credited(code); n != 1 {
		t.Errorf("credited %d times", n)
	}
}
