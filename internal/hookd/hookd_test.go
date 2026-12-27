package hookd_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/internal/hookd"
	"github.com/JoshuaMart/voight/internal/hookd/hookdtest"
)

// The proxy of the environment is read once, by the first test that asks for it.
func TestMain(m *testing.M) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	for name, value := range map[string]string{"HTTP_PROXY": proxy.URL, "NO_PROXY": "", "no_proxy": ""} {
		os.Setenv(name, value)
	}
	os.Exit(m.Run())
}

func client(t *testing.T, c hookd.Config) *hookd.Client {
	t.Helper()
	made, err := hookd.New(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(made.Close)
	return made
}

var plenty = func(string) hookd.Room { return hookd.Room{Interactions: 1000, Bytes: 1 << 30} }

func readOne(t *testing.T, c *hookd.Client, secret, id string, after int64) (got hookd.Reading) {
	t.Helper()
	err := c.Read(t.Context(), secret, map[string]int64{id: after}, plenty, func(_ string, r hookd.Reading) error {
		got = r
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// resolveWith replaces the resolver of the machine during a test.
func resolveWith(t *testing.T, r *net.Resolver) {
	usual := net.DefaultResolver
	net.DefaultResolver = r
	t.Cleanup(func() { net.DefaultResolver = usual })
}

// The same tests run on the server of the tests and on the real one.
func TestClient(t *testing.T) {
	for _, owned := range []bool{false, true} {
		t.Run(fmt.Sprintf("fake, owned %t", owned), func(t *testing.T) { testClient(t, &hookdtest.NewFake(t, owned).Server, owned) })
		t.Run(fmt.Sprintf("real, owned %t", owned), func(t *testing.T) { testClient(t, hookdtest.Real(t, owned), owned) })
	}
}

func testClient(t *testing.T, s *hookdtest.Server, owned bool) {
	c := client(t, s.Config)
	if err := c.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	secret := hookd.NewSecret()
	hooks, err := c.Register(t.Context(), secret, 2, "", "tag")
	if err != nil || len(hooks) != 2 || hooks[0].SMTP != hooks[0].ID+"@"+hookdtest.Domain || time.Until(hooks[0].Expires) < 23*time.Hour {
		t.Fatalf("got %+v, %v", hooks, err)
	}
	long, err := c.Register(t.Context(), secret, 1, "7d", "tag")
	if err != nil || time.Until(long[0].Expires) < 6*24*time.Hour {
		t.Fatalf("got %+v, %v", long, err)
	}
	if _, err := c.Register(t.Context(), secret, 1, "1h", "tag"); err == nil || !strings.Contains(err.Error(), "ttl must exceed") {
		t.Errorf("got %v", err)
	}
	for _, h := range []hookd.Hook{hooks[0], long[0]} {
		resp, err := s.Client().Post(h.HTTP+"/seen?a=1", "text/plain", strings.NewReader("hello"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		var got hookd.Reading
		for start := time.Now(); len(got.Interactions) < 2 && time.Since(start) < 10*time.Second; time.Sleep(10 * time.Millisecond) {
			got = readOne(t, c, secret, h.ID, 0)
		}
		if len(got.Interactions) < 2 || got.Dropped != 0 || got.Unknown {
			t.Fatalf("got %+v", got)
		}
		first, last := got.Interactions[0], got.Interactions[len(got.Interactions)-1]
		if first.Type != "dns" || !strings.Contains(strings.ToLower(string(first.Data)), h.DNS) || last.Type != "http" || last.Source != "127.0.0.1" ||
			!strings.Contains(string(last.Data), "/seen?a=1") || !strings.Contains(string(last.Data), "hello") || got.Last != last.Seq {
			t.Errorf("got %+v", got)
		}
		// Nothing is erased before it is acknowledged, and nothing comes twice after.
		if again := readOne(t, c, secret, h.ID, first.Seq); len(again.Interactions) != len(got.Interactions)-1 {
			t.Errorf("got %+v", again)
		}
		if done, err := c.Ack(t.Context(), secret, map[string]int64{h.ID: got.Last, "nope": 1}); err != nil || len(done) != 2 {
			t.Errorf("got %q, %v", done, err)
		}
		if after := readOne(t, c, secret, h.ID, 0); len(after.Interactions) != 0 || after.Dropped != 0 {
			t.Errorf("got %+v", after)
		}
		if other := readOne(t, c, hookd.NewSecret(), h.ID, 0); other.Unknown != owned {
			t.Errorf("another owner has %+v", other)
		}
	}
	if got := readOne(t, c, secret, "nope", 0); !got.Unknown {
		t.Errorf("got %+v", got)
	}
	bad := client(t, hookd.Config{Address: s.Address, Key: "another"})
	for _, err := range []error{bad.Check(t.Context()), func() error { _, err := bad.Register(t.Context(), secret, 1, "", ""); return err }()} {
		if err == nil || !strings.Contains(err.Error(), "refuses the key") {
			t.Errorf("got %v", err)
		}
	}
}

// What is past the room of the caller is counted, and the cursor goes past it.
func TestRoom(t *testing.T) {
	f := hookdtest.NewFake(t, true)
	c, secret := client(t, f.Config), hookd.NewSecret()
	hooks, err := c.Register(t.Context(), secret, 1, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		f.Fire(hooks[0].ID, "http", "1.2.3.4", map[string]string{"body": strings.Repeat("a", 100)})
	}
	for _, test := range []struct {
		room hookd.Room
		kept int
	}{{hookd.Room{Interactions: 2, Bytes: 1000}, 2}, {hookd.Room{Interactions: 9, Bytes: 250}, 2}, {hookd.Room{}, 0}} {
		err := c.Read(t.Context(), secret, map[string]int64{hooks[0].ID: 0}, func(string) hookd.Room { return test.room }, func(_ string, r hookd.Reading) error {
			if len(r.Interactions) != test.kept || r.Skipped != 5-test.kept || r.Last != 5 {
				t.Errorf("got %+v", r)
			}
			return nil
		})
		if err != nil {
			t.Error(err)
		}
	}
	f.Drop(hooks[0].ID)
	if got := readOne(t, c, secret, hooks[0].ID, 2); got.Dropped != 5 || got.Last != 2 {
		t.Errorf("got %+v", got)
	}
}

// Each failure says what it is, without the address nor the key.
func TestFailures(t *testing.T) {
	answer := func(status int, body string, headers ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			for i := 0; i < len(headers); i += 2 {
				w.Header().Set(headers[i], headers[i+1])
			}
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}
	}
	single := `{"id":"abc","dns":"abc.oob.test"}`
	for _, test := range []struct {
		name string
		with http.HandlerFunc
		want string
		off  bool
	}{
		{"an old server, or a public address", answer(200, ""), "1.5 or later", true},
		{"no route", answer(404, "nope"), "1.5 or later", true},
		{"another method", answer(405, ""), "1.5 or later", true},
		{"forbidden", answer(403, ""), "refuses the key", true},
		{"a page", answer(200, "<html>"), "does not answer as Hookd does", true},
		{"another JSON", answer(200, `[1]`), "does not answer as Hookd does", true},
		{"an odd type", answer(200, `{"results":{"abc":{"interactions":[{"seq":"a"}]}},"hooks":3}`), "does not answer as Hookd does", true},
		{"cut", answer(200, `{"results":{"abc":{"inter`, "Content-Length", "900"), "closed the connection", false},
		{"plain", answer(426, ""), "https", true},
		{"elsewhere", answer(302, "", "Location", "https://evil.test/"), "leads to another one", true},
		{"full", answer(429, `{"error":"long-lived hook limit reached"}`), "long-lived hook limit reached", false},
		{"broken", answer(500, `{"error":"x"}`), "HTTP 500", false},
		{"no answer about it", answer(200, `{"results":{},"hooks":[]}`), "out of", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := hookdtest.NewFake(t, true)
			c := client(t, f.Config)
			f.Fail(test.with)
			_, registered := c.Register(t.Context(), hookd.NewSecret(), 1, "", "")
			read := c.Read(t.Context(), hookd.NewSecret(), map[string]int64{"abc": 0}, plenty, func(string, hookd.Reading) error { return nil })
			for what, err := range map[string]error{"register": registered, "read": read} {
				var known *hookd.Error
				if !errors.As(err, &known) || !strings.Contains(err.Error(), test.want) || known.Off != test.off {
					t.Errorf("%s: got %v", what, err)
				}
				if err != nil && (strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), hookdtest.Key)) {
					t.Errorf("%s names the server: %v", what, err)
				}
			}
		})
	}
	f := hookdtest.NewFake(t, false)
	c := client(t, f.Config)
	f.Fail(answer(200, single))
	if _, err := c.Register(t.Context(), hookd.NewSecret(), 1, "", ""); err == nil || !strings.Contains(err.Error(), "1.5 or later") {
		t.Errorf("got %v", err)
	}
	resolveWith(t, &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no network") }})
	closed := httptest.NewServer(nil)
	closed.Close()
	for address, want := range map[string]string{closed.URL: "refused", "http://nothing.invalid": "does not resolve"} {
		if err := client(t, hookd.Config{Address: address, Key: "k"}).Check(t.Context()); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "127.0.0.1") {
			t.Errorf("got %v", err)
		}
	}
	secure := httptest.NewTLSServer(nil)
	defer secure.Close()
	if err := client(t, hookd.Config{Address: secure.URL, Key: "k"}).Check(t.Context()); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("got %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.Check(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	// What the caller cannot store ends the reading, with its own error.
	f.Fail(nil)
	full := errors.New("the disk is full")
	if err := c.Read(t.Context(), hookd.NewSecret(), map[string]int64{"a": 0}, plenty, func(string, hookd.Reading) error { return full }); !errors.Is(err, full) {
		t.Errorf("got %v", err)
	}
}

// An answer that is true of one hook says nothing of another.
func TestPartialAnswers(t *testing.T) {
	f := hookdtest.NewFake(t, true)
	c := client(t, f.Config)
	answer := func(body string) {
		f.Fail(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) })
	}
	answer(`{"results":{"a":{"acknowledged":1},"b":{"error":"database is locked"},"c":{"error":"Hook not found"}}}`)
	if done, err := c.Ack(t.Context(), "s", map[string]int64{"a": 1, "b": 1, "c": 1}); err != nil || strings.Join(done, " ") != "a c" {
		t.Errorf("got %q, %v", done, err)
	}

	answer(`{"results":{"a":{"interactions":[{"seq":4,"data":{"x":"\ud800"}},{"seq":2},{"seq":3}]}}}`)
	if got := readOne(t, c, "s", "a", 2); len(got.Interactions) != 2 || got.Last != 4 || string(got.Interactions[0].Data) != `{"x":"\ud800"}` {
		t.Errorf("got %+v", got)
	}
	for body, want := range map[string]string{
		`{"results":{"b":{"interactions":[{"seq":1}]}}}`:           "not asked for",
		`{"results":{"a":{"error":"database is locked"}}}`:         "failed to read a hook",
		`{"results":{"a":{"interactions":null}},"results":{}}`:     "", // null for none
		`{"results":{"a":{"error":"Hook not found"},"b":{}}}`:      "not asked for",
		`{"results":{"a":{"interactions":[{"seq":1}],"error":1}}}`: "does not answer as Hookd does",
	} {
		answer(body)
		var got []hookd.Reading
		err := c.Read(t.Context(), "s", map[string]int64{"a": 0}, plenty, func(_ string, r hookd.Reading) error {
			got = append(got, r)
			return nil
		})
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: got %v", body, err)
		}
		for _, r := range got {
			if len(r.Interactions) > 0 {
				t.Errorf("%s: got %+v", body, r)
			}
		}
	}

	for body, want := range map[string]string{
		`{"hooks":[{"id":"a","dns":"a.oob.test"}]}`:                               "1 hooks out of 2",
		`{"hooks":[{"id":"a","dns":"a.oob.test"},{"id":"b"}]}`:                    "without its address",
		`{"hooks":[{"id":"a","dns":"a.oob.test"},{"id":"b","dns":"a.oob.test"}]}`: "without its address",
	} {
		answer(body)
		if hooks, err := c.Register(t.Context(), "s", 2, "", ""); err == nil || !strings.Contains(err.Error(), want) || hooks != nil {
			t.Errorf("%s: got %+v, %v", body, hooks, err)
		}
	}
}

// The proxy of the environment may be Voight, whose history would have the key.
func TestNoProxyOfTheEnvironment(t *testing.T) {
	f := hookdtest.NewFake(t, true)
	resolveWith(t, f.Resolver())
	_, port, _ := net.SplitHostPort(f.HTTP)
	address := "http://hookd.test:" + port // localhost never has a proxy
	if via, _ := http.ProxyFromEnvironment(httptest.NewRequest("POST", address, nil)); via == nil {
		t.Fatal("the environment has no proxy")
	}
	if err := client(t, hookd.Config{Address: address, Key: hookdtest.Key}).Check(t.Context()); err != nil {
		t.Error(err)
	}
}

func TestRequest(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = fmt.Sprintf("%s %s %s %s %s", r.Method, r.URL, r.Header.Get("X-API-Key"), r.Header.Get("X-Hookd-Secret"), body)
		fmt.Fprint(w, `{"hooks":[{"id":"a","dns":"a.oob.test"}]}`)
	}))
	defer server.Close()
	c := client(t, hookd.Config{Address: server.URL + "/api/", Key: "k"})
	if _, err := c.Register(t.Context(), "s", 1, "7d", "tag"); err != nil {
		t.Fatal(err)
	}
	if want := `POST /api/register k s {"hooks":[{"ttl":"7d","metadata":{"voight":"tag"}}]}`; got != want {
		t.Errorf("got %s", got)
	}
}

func TestConfig(t *testing.T) {
	for _, c := range []hookd.Config{{}, {Address: "hookd.test", Key: "k"}, {Address: "ftp://a", Key: "k"}, {Address: "https://a"}, {Address: "https://a", Key: "a b"},
		{Address: "https://u:p@a", Key: "k"}, {Address: "https://a/?x", Key: "k"}} {
		if _, err := hookd.New(c); err == nil {
			t.Errorf("%+v is accepted", c)
		}
	}
	a, b := client(t, hookd.Config{Address: "https://Hookd.test/", Key: "k"}), client(t, hookd.Config{Address: "https://hookd.test", Key: "other"})
	if a.Server() != b.Server() || strings.Contains(a.Server(), "hookd") {
		t.Errorf("got %q and %q", a.Server(), b.Server())
	}
}

// Whatever a server answers, a reading ends, and gives nothing that is not there.
func FuzzRead(f *testing.F) {
	f.Add(`{"results":{"abc":{"interactions":[{"id":"int_1","seq":1,"type":"dns","timestamp":"2026-10-01T10:31:00Z","source_ip":"1.2.3.4","data":{"qname":"a"}}],"dropped_through":0}}}`)
	f.Add(`{"results":{"abc":{"interactions":null,"error":"Hook not found"}}}`)
	f.Add(`{"x":[{}],"results":{"abc":{"interactions":[{"seq":-1},{"seq":9223372036854775807,"data":"\ud800"}]},"abc":{}}}`)
	var body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }))
	defer server.Close()
	c, err := hookd.New(hookd.Config{Address: server.URL, Key: "k"})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, answer string) {
		body = answer
		c.Read(t.Context(), "s", map[string]int64{"abc": 0}, plenty, func(id string, r hookd.Reading) error {
			if id != "abc" || r.Last < 0 {
				t.Errorf("got %q, %+v", id, r)
			}
			for _, i := range r.Interactions {
				if i.Seq <= 0 || i.Data != nil && !i.Data.IsValid() && !strings.Contains(answer, "\\u") && strings.ToValidUTF8(answer, "") == answer {
					t.Errorf("got %+v", i)
				}
			}
			return nil
		})
	})
}
