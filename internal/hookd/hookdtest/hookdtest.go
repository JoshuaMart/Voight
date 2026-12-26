// Package hookdtest has Hookd servers for tests: one in memory that a test can break,
// and the real one, run from the program that VOIGHT_HOOKD names. The tests of the
// client run on both, which keeps the first one honest.
package hookdtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/JoshuaMart/voight/internal/hookd"
)

// Domain is where the hooks of both servers are.
const Domain = "oob.test"

// Key is that of their API.
const Key = "the-key-of-hookd-0123456789"

// A Server is a Hookd that a target can call.
type Server struct {
	hookd.Config
	// DNS is the address of its resolver, over UDP, and HTTP the one that its hooks
	// lead to. A test has no port 53 nor 80.
	DNS, HTTP string
}

// Resolver looks names up on the server.
func (s *Server) Resolver() *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", s.DNS)
	}}
}

// Client is an HTTP client for which the names of the hooks exist: it asks the
// resolver of the server, then connects to its port.
func (s *Server) Client() *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(address)
			if strings.HasSuffix(host, "."+Domain) {
				if _, err := s.Resolver().LookupIP(ctx, "ip4", host); err != nil {
					return nil, err
				}
				address = s.HTTP
			}
			return (&net.Dialer{}).DialContext(ctx, network, address)
		},
	}}
}

// Real runs the program that VOIGHT_HOOKD names, or skips the test. owned makes each
// hook belong to a secret.
func Real(t testing.TB, owned bool) *Server {
	t.Helper()
	program := os.Getenv("VOIGHT_HOOKD")
	if program == "" {
		t.Skip("set VOIGHT_HOOKD to a program of Hookd")
	}
	port := func(network string) int {
		if network == "udp" {
			c, err := net.ListenPacket("udp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			return c.LocalAddr().(*net.UDPAddr).Port
		}
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().(*net.TCPAddr).Port
	}
	dir := t.TempDir()
	dns, web := port("udp"), port("tcp")
	config := fmt.Sprintf(`server:
  domain: %q
  public_ips: ["127.0.0.1"]
  dns: {port: %d, bind_address: "127.0.0.1"}
  http: {port: %d}
  https: {enabled: false}
  smtp: {enabled: true, port: %d, bind_address: "127.0.0.1"}
  api: {auth_token: %q, owner_secret: {enabled: %t}}
long_lived: {db_path: %q}
observability: {log_level: "warn"}
`, Domain, dns, web, port("tcp"), Key, owned, filepath.Join(dir, "long.db"))
	file := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(file, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(program, "--config", file)
	command.Stdout, command.Stderr = os.Stderr, os.Stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		command.Process.Kill()
		command.Wait()
	})
	address := "127.0.0.1:" + strconv.Itoa(web)
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if resp, err := http.Get("http://" + address + "/healthz"); err == nil {
			resp.Body.Close()
			break
		}
		if time.Since(start) > 20*time.Second {
			t.Fatal("Hookd does not start")
		}
	}
	return &Server{Config: hookd.Config{Address: "http://" + address, Key: Key}, DNS: "127.0.0.1:" + strconv.Itoa(dns), HTTP: address}
}

// A Fake does what the documentation of Hookd says, in memory.
type Fake struct {
	Server
	server *httptest.Server

	mu    sync.Mutex
	hooks map[string]*hook
	// Owned makes each hook belong to a secret.
	owned bool
	// fail, if set, answers in place of the server.
	fail http.HandlerFunc
	// Registered counts the hooks made, and Calls those of the API.
	registered, calls int
	mail              bool
	life              time.Duration
}

type hook struct {
	owner   string
	last    int64
	dropped int64
	kept    []hookd.Interaction
}

// NewFake starts a server.
func NewFake(t testing.TB, owned bool) *Fake {
	t.Helper()
	f := &Fake{hooks: map[string]*hook{}, owned: owned, mail: true, life: 24 * time.Hour}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	packets, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { packets.Close() })
	go f.resolve(packets)
	f.Server = Server{Config: hookd.Config{Address: f.server.URL, Key: Key}, DNS: packets.LocalAddr().String(), HTTP: f.server.Listener.Addr().String()}
	return f
}

// Fail makes the API answer with a handler, until it is given nil. What the hooks
// receive is still recorded.
func (f *Fake) Fail(with http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = with
}

// Set changes whether the hooks have a mail address, and how long they live.
func (f *Fake) Set(mail bool, life time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mail, f.life = mail, life
}

// Counts returns how many hooks were made, and how many calls the API had.
func (f *Fake) Counts() (registered, calls int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.registered, f.calls
}

// Kept returns how many interactions of a hook wait to be acknowledged, or -1 for
// one that is not there.
func (f *Fake) Kept(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hooks[id] == nil {
		return -1
	}
	return len(f.hooks[id].kept)
}

// Fire records an interaction, as if a target had made it.
func (f *Fake) Fire(id, kind, source string, data any) {
	text, err := json.Marshal(data, json.Deterministic(true))
	if err != nil {
		panic(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if h := f.hooks[id]; h != nil {
		h.last++
		h.kept = append(h.kept, hookd.Interaction{Seq: h.last, Type: kind, At: time.Now(), Source: source, Data: text})
	}
}

// Drop erases what a hook has, as the server does with what is too old.
func (f *Fake) Drop(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := f.hooks[id]
	h.kept, h.dropped = nil, h.last
}

// Forget removes a hook.
func (f *Fake) Forget(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.hooks, id)
}

// hookOf reads the hook in the name of a host.
func hookOf(host string) string {
	name, _, _ := strings.Cut(strings.ToLower(strings.TrimSuffix(host, ".")), ":")
	name, found := strings.CutSuffix(name, "."+Domain)
	if !found {
		return ""
	}
	return name[strings.LastIndexByte(name, '.')+1:]
}

func (f *Fake) resolve(packets net.PacketConn) {
	buf := make([]byte, 1500)
	for {
		n, from, err := packets.ReadFrom(buf)
		if err != nil {
			return
		}
		var m dnsmessage.Message
		if m.Unpack(buf[:n]) != nil || len(m.Questions) == 0 {
			continue
		}
		q := m.Questions[0]
		host, _, _ := net.SplitHostPort(from.String())
		f.Fire(hookOf(q.Name.String()), "dns", host, map[string]string{"qname": q.Name.String(), "qtype": strings.TrimPrefix(q.Type.String(), "Type")})
		m.Response, m.Authoritative, m.Additionals = true, true, nil
		if q.Type == dnsmessage.TypeA {
			m.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, TTL: 1}, Body: &dnsmessage.AResource{A: [4]byte{127, 0, 0, 1}}}}
		}
		if packed, err := m.Pack(); err == nil {
			packets.WriteTo(packed, from)
		}
	}
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	if id := hookOf(r.Host); id != "" {
		body := make([]byte, 0, 1024)
		buf := make([]byte, 1024)
		for {
			n, err := r.Body.Read(buf)
			body = append(body, buf[:n]...)
			if err != nil {
				break
			}
		}
		headers := map[string]string{}
		for name, values := range r.Header {
			headers[name] = strings.Join(values, ", ")
		}
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		f.Fire(id, "http", host, map[string]any{"method": r.Method, "path": r.RequestURI, "headers": headers, "body": strings.ToValidUTF8(string(body), "\uFFFD")})
		return
	}
	f.mu.Lock()
	f.calls++
	if fail := f.fail; fail != nil {
		f.mu.Unlock() // it may take its time
		fail(w, r)
		return
	}
	defer f.mu.Unlock()
	say := func(status int, answer any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.MarshalWrite(w, answer, json.Deterministic(true))
	}
	refuse := func(status int, message string) { say(status, map[string]string{"error": message}) }
	if r.Header.Get("X-API-Key") != Key {
		refuse(http.StatusUnauthorized, "Invalid or missing API key")
		return
	}
	owner := ""
	if f.owned {
		if owner = r.Header.Get("X-Hookd-Secret"); len(owner) < 32 {
			refuse(http.StatusUnauthorized, "Invalid or missing owner secret")
			return
		}
	}
	switch r.URL.Path {
	case "/register":
		var request struct {
			Hooks []struct {
				TTL      string            `json:"ttl"`
				Metadata map[string]string `json:"metadata"`
			} `json:"hooks"`
		}
		if json.UnmarshalRead(r.Body, &request) != nil {
			refuse(http.StatusBadRequest, "Invalid request body")
			return
		}
		all := []hookd.Hook{}
		for i, spec := range request.Hooks {
			life := f.life
			if spec.TTL != "" {
				days, err := strconv.Atoi(strings.TrimSuffix(spec.TTL, "d"))
				if err != nil || days < 2 {
					refuse(http.StatusBadRequest, fmt.Sprintf("hooks[%d]: ttl must exceed the ephemeral hook ttl (24h0m0s); omit ttl for ephemeral hooks", i))
					return
				}
				life = time.Duration(days) * 24 * time.Hour
			}
			raw := make([]byte, 8)
			rand.Read(raw)
			id := hex.EncodeToString(raw)
			h := hookd.Hook{ID: id, DNS: id + "." + Domain, HTTP: "http://" + id + "." + Domain, HTTPS: "https://" + id + "." + Domain, Expires: time.Now().Add(life)}
			if f.mail {
				h.SMTP = id + "@" + Domain
			}
			f.hooks[id] = &hook{owner: owner}
			f.registered++
			all = append(all, h)
		}
		say(http.StatusOK, map[string]any{"hooks": all})
	case "/read", "/ack":
		var request map[string]map[string]int64
		if json.UnmarshalRead(r.Body, &request) != nil {
			refuse(http.StatusBadRequest, "Invalid request body")
			return
		}
		results := map[string]any{}
		for _, cursors := range request {
			for id, seq := range cursors {
				h := f.hooks[id]
				if h == nil || h.owner != owner {
					results[id] = map[string]any{"interactions": nil, "error": "Hook not found"}
					continue
				}
				after := []hookd.Interaction{}
				for _, i := range h.kept {
					if i.Seq > seq {
						after = append(after, i)
					}
				}
				if r.URL.Path == "/ack" {
					results[id] = map[string]int{"acknowledged": len(h.kept) - len(after)}
					h.kept = after
					continue
				}
				results[id] = map[string]any{"interactions": after, "dropped_through": h.dropped}
			}
		}
		say(http.StatusOK, map[string]any{"results": results})
	default: // it records anybody, and says nothing
	}
}
