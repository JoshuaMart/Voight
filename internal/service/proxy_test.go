package service

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/internal/proxy"
)

// withProxy starts the live proxy of a service, and returns its address.
func withProxy(t *testing.T) (*Service, string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	authority, err := proxy.NewAuthority()
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	s, err := New(Options{Dir: t.TempDir(), Own: []netip.AddrPort{netip.MustParseAddrPort(address)}, Proxy: address, Authority: authority})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open("test", MayCreate); err != nil {
		t.Fatal(err)
	}
	p := proxy.New(s, authority)
	go p.Serve(listener)
	t.Cleanup(func() {
		if err := s.Stop(); err != nil {
			t.Error(err)
		}
		p.Close(errors.New("the end"))
	})
	return s, address
}

// A visit is a connection of a browser to the proxy.
type visit struct {
	net.Conn
	t *testing.T
	r *bufio.Reader
}

func visitThrough(t *testing.T, address string) *visit {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(30 * time.Second))
	return &visit{Conn: conn, t: t, r: bufio.NewReader(conn)}
}

// ask sends a text and reads the answer expected.
func (v *visit) ask(text, want string) {
	v.t.Helper()
	io.WriteString(v, text)
	got := make([]byte, len(want))
	if n, err := io.ReadFull(v.r, got); string(got) != want {
		v.t.Fatalf("got %q, %v, want %q", got[:n], err, want)
	}
}

func get(l *lab, host, path string) string {
	return fmt.Sprintf("GET http://%s:%d%s HTTP/1.1\r\nHost: x\r\n\r\n", host, l.Port, path)
}

func configure(t *testing.T, s *Service, r ConfigureRequest) *Configuration {
	t.Helper()
	c, err := s.Configure(t.Context(), "owner", r)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func status(t *testing.T, s *Service) *ProxyStatus {
	t.Helper()
	v, err := s.ProxyStatus(t.Context(), Owner, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestProxyScope(t *testing.T) {
	s, address := withProxy(t)
	answer := response("", "hello")
	l := newLab(t, answer)
	configure(t, s, ConfigureRequest{Allowed: &[]string{"127.0.0.1"}})
	in, out := visitThrough(t, address), visitThrough(t, address)
	in.ask(get(l, "127.0.0.1", "/in"), answer)
	for range 2 {
		out.ask(get(l, "localhost", "/out"), answer)
		out = visitThrough(t, address)
	}
	out.ask(get(l, "LOCALHOST", "/spelled"), answer)
	if got := search(t, s, SearchRequest{Actor: "proxy"}); got != "e1" {
		t.Errorf("got %q", got)
	}
	v := status(t, s)
	if len(v.Ignored) != 1 || v.Ignored[0].Host != "localhost" || v.Ignored[0].Connections != 3 || v.Ignored[0].Excluded || v.Connections == 0 || v.Address != address {
		t.Errorf("got %+v", v)
	}

	out = visitThrough(t, address)
	out.ask(get(l, "localhost", "/out"), answer)

	// Once added, the connections already open stay as they were, and it is said.
	c := configure(t, s, ConfigureRequest{Allowed: &[]string{"127.0.0.1", "localhost"}})
	if c.KeptConnections != 4 {
		t.Errorf("%d connections are kept", c.KeptConnections)
	}
	out.ask(get(l, "localhost", "/still out"), answer)
	visitThrough(t, address).ask(get(l, "localhost", "/now in"), answer)
	if got := search(t, s, SearchRequest{Path: "/still"}); got != "" {
		t.Errorf("got %q", got)
	}
	if got := search(t, s, SearchRequest{Path: "/now"}); got != "e2" {
		t.Errorf("got %q", got)
	}
	if v := status(t, s); len(v.Ignored) != 0 {
		t.Errorf("got %+v", v.Ignored)
	}
	configure(t, s, ConfigureRequest{Excluded: &[]string{"localhost"}})
	if v := status(t, s); len(v.Ignored) != 1 || !v.Ignored[0].Excluded {
		t.Errorf("got %+v", v.Ignored)
	}
}

// A browser may meet any number of hosts: the busiest are shown, and the others counted.
func TestProxyStatusIsBounded(t *testing.T) {
	s := newTest(t)
	configure(t, s, ConfigureRequest{Allowed: &[]string{"a.test"}})
	s.Report(proxy.ReportHidden, "old.test", "")
	for i := range maxHosts + 5 {
		s.Report(proxy.ReportOutOfScope, fmt.Sprintf("h%d.test", i), "")
	}
	s.Report(proxy.ReportOutOfScope, "h500.test", "")
	for range 3 { // it came too late to have its own count
		s.Report(proxy.ReportOutOfScope, fmt.Sprintf("h%d.test", maxHosts), "")
	}
	s.Report(proxy.ReportHidden, "new.test", "")
	v := status(t, s)
	if len(v.Ignored) != maxShown || v.Ignored[0].Host != "h500.test" || v.Ignored[0].Connections != 2 || v.NotShown != 5+3+maxHosts-maxShown {
		t.Errorf("got %d hosts, %d not shown, %+v first", len(v.Ignored), v.NotShown, v.Ignored[0])
	}
	if len(v.Problems) != 2 || v.Problems[0].Host != "new.test" {
		t.Errorf("got %+v", v.Problems)
	}
}

func TestNeverDecrypt(t *testing.T) {
	s, address := withProxy(t)
	l := newLab(t, "opaque")
	configure(t, s, ConfigureRequest{NeverDecrypt: &[]string{"Localhost"}})
	v := visitThrough(t, address)
	v.ask(fmt.Sprintf("CONNECT localhost:%d HTTP/1.1\r\n\r\n", l.Port), "HTTP/1.1 200 Connection established\r\n\r\n")
	v.ask("\x16 anything", "opaque")
	if got := status(t, s); len(got.Problems) != 1 || got.Problems[0].Kind != "hidden" || got.Problems[0].Host != "localhost" || got.NeverDecrypt[0] != "localhost" {
		t.Errorf("got %+v", got.Problems)
	}
	if got := search(t, s, SearchRequest{}); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestProxyRules(t *testing.T) {
	s, address := withProxy(t)
	l := newLab(t, response("Server: a\r\n", "user"))
	add := func(rules ...proxy.Rule) ConfigureRequest { return ConfigureRequest{AddRules: rules} }
	configure(t, s, add(
		proxy.Rule{On: "request", Part: "header", Action: "add", Name: "X-Role", With: "admin"},
		proxy.Rule{On: "response", Part: "body", Action: "replace", Find: "user", With: "root"}))
	c := configure(t, s, ConfigureRequest{RemoveRules: []string{"r1"}, AddRules: []proxy.Rule{{On: "request", Part: "line", Action: "replace", Find: "/a", With: "/b"}}})
	if len(c.Rules) != 2 || c.Rules[0].ID != "r2" || c.Rules[1].ID != "r3" {
		t.Errorf("got %+v", c.Rules)
	}
	for want, r := range map[string]ConfigureRequest{
		`no rule is named "r1"`: {RemoveRules: []string{"r1"}},
		"leave it out":          add(proxy.Rule{ID: "r9", On: "request", Part: "line", Action: "remove", Find: "a"}),
		`"part" is`:             add(proxy.Rule{On: "request"}),
	} {
		if _, err := s.Configure(t.Context(), "owner", r); kindOf(err) != KindInvalid || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
	v := visitThrough(t, address)
	v.ask(get(l, "127.0.0.1", "/a"), response("Server: a\r\n", "root"))
	if !strings.HasPrefix(l.bytes(), "GET /b HTTP/1.1\r\n") {
		t.Errorf("the target got %q", l.bytes())
	}
	r, err := s.Read(t.Context(), Owner, ReadRequest{ID: "e1"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Exchange.Path != "/b" || len(r.Exchange.Rules) != 2 || r.BrowserRequest == nil || !strings.HasPrefix(shown(r.BrowserRequest.Excerpt), "GET http://127.0.0.1") || r.BrowserRequest.BodyUnchanged ||
		!strings.HasSuffix(shown(r.BrowserResponse.Excerpt), "root") || shown(r.Response.Body) != "user" || r.Connection == nil || r.Connection.Remote == "" {
		t.Errorf("got %+v, %+v", r.Exchange, r)
	}
	for side, want := range map[string]string{"browser-request": get(l, "127.0.0.1", "/a"), "browser-response": response("Server: a\r\n", "root")} {
		if data, cut, err := raw(t, s, "e1", side, 0); string(data) != want || cut || err != nil {
			t.Errorf("%s: got %q, %v, %v", side, data, cut, err)
		}
		if r, err := s.Read(t.Context(), Owner, ReadRequest{ID: "e1", Side: side, From: 2, Length: 3}); err != nil || shown(map[bool]*BrowserForm{true: r.BrowserRequest, false: r.BrowserResponse}[side == "browser-request"].Excerpt) != want[2:5] {
			t.Errorf("%s: got %+v, %v", side, r, err)
		}
	}
	// Both forms are searched, and exported or said to be missing.
	for _, text := range []string{"root", "user", "/a HTTP"} {
		if got := search(t, s, SearchRequest{Text: text}); got != "e1" {
			t.Errorf("%s: got %q", text, got)
		}
	}
	if got := search(t, s, SearchRequest{Text: "root", In: "request"}); got != "" {
		t.Errorf("got %q", got)
	}
	file := filepath.Join(t.TempDir(), "a.har")
	if _, err := s.ExportHAR(t.Context(), Owner, HARRequest{File: file}); err != nil {
		t.Fatal(err)
	}
	if comment := readHAR(t, file).Log.Entries[0].Comment; !strings.Contains(comment, "r3 changed the request") || !strings.Contains(comment, lostBrowser) {
		t.Errorf("got %s", comment)
	}

	// They come back with the project, and an identifier is never used twice.
	configure(t, s, ConfigureRequest{RemoveRules: []string{"r3"}})
	for _, name := range []string{"other", "test"} {
		if _, err := s.Open(name, MayCreate); err != nil {
			t.Fatal(err)
		}
	}
	c = configure(t, s, add(proxy.Rule{On: "request", Part: "line", Action: "remove", Find: "a"}))
	if len(c.Rules) != 2 || c.Rules[0].ID != "r2" || c.Rules[1].ID != "r4" {
		t.Errorf("got %+v", c.Rules)
	}
	c = configure(t, s, ConfigureRequest{History: true})
	if len(c.Changes) != 6 || c.Changes[0].Name != "rule r4" || string(c.Changes[1].Value) != "null" {
		t.Errorf("got %+v", c.Changes)
	}
	// Without a change, both sides are those of the exchange.
	visitThrough(t, address).ask(get(l, "127.0.0.1", "/c"), "HTTP")
	configure(t, s, ConfigureRequest{RemoveRules: []string{"r2", "r4"}})
	visitThrough(t, address).ask(get(l, "127.0.0.1", "/c"), response("Server: a\r\n", "user"))
	if _, err := s.Read(t.Context(), Owner, ReadRequest{ID: "e3", Side: "browser-request"}); err == nil || !strings.Contains(err.Error(), "no rule changed it") {
		t.Errorf("got %v", err)
	}
	if _, _, err := raw(t, s, "e3", "browser-response", 0); kindOf(err) != KindNotFound {
		t.Errorf("got %v", err)
	}
}

func TestReadWebSocket(t *testing.T) {
	s, address := withProxy(t)
	const accept = "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\n\r\n"
	target := server(t, func(conn net.Conn) {
		r := bufio.NewReader(conn)
		for line := ""; line != "\r\n"; line, _ = r.ReadString('\n') {
		}
		io.WriteString(conn, accept)
		for i := range 100 {
			text := fmt.Sprintf("message %02d", i)
			conn.Write(append([]byte{0x81, byte(len(text))}, text...))
		}
		io.Copy(io.Discard, r)
	})
	v := visitThrough(t, address)
	v.ask(fmt.Sprintf("CONNECT 127.0.0.1:%d HTTP/1.1\r\n\r\n", target.Port), "HTTP/1.1 200 Connection established\r\n\r\n")
	v.ask("GET /ws HTTP/1.1\r\nUpgrade: websocket\r\n\r\n", accept+"\x81\x0amessage 00")
	io.WriteString(v, "\x82\x83\x00\x00\x00\x00\xff\x00\x01")
	io.ReadFull(v.r, make([]byte, 99*12))
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		r, err := s.Read(t.Context(), Owner, ReadRequest{ID: "e1"})
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("got %+v, %v", r, err)
		}
		if r.Messages == nil || r.Messages.Count < 101 {
			continue
		}
		if !r.Exchange.Open || r.Exchange.Status != 101 || len(r.Messages.Shown) == 0 || len(r.Messages.Shown) == 101 {
			t.Errorf("got %+v, %+v", r.Exchange, r.Messages)
		}
		break
	}
	read := func(r ReadRequest) *Reading {
		t.Helper()
		r.ID = "e1"
		reading, err := s.Read(t.Context(), Owner, r)
		if err != nil {
			t.Fatal(err)
		}
		return reading
	}
	outgoing := 0
	seen := 0
	for from := 1; from <= 101; {
		shown := read(ReadRequest{Side: "messages", From: from}).Messages.Shown
		for _, m := range shown {
			if seen++; m.Number != seen {
				t.Fatalf("message %d comes after %d", m.Number, seen-1)
			}
			if m.Outgoing {
				outgoing++
				if m.Kind != "binary" || m.Size != 3 || !strings.Contains(m.Content.Binary, "ff0001") {
					t.Errorf("got %+v", m)
				}
			}
		}
		from = shown[len(shown)-1].Number + 1
	}
	if seen != 101 || outgoing != 1 {
		t.Errorf("%d messages, %d sent", seen, outgoing)
	}
	if m := read(ReadRequest{Side: "messages", Message: 1, From: 8, Length: 1}).Messages.Shown; len(m) != 1 || shown(m[0].Content) != "0" || m[0].Kind != "text" {
		t.Errorf("got %+v", m)
	}
	if r := read(ReadRequest{Grep: "message 0", From: 0}); *r.Found != 10 || r.Matches[0].Message != 1 || r.Matches[0].Side != "messages" {
		t.Errorf("got %d, %+v", *r.Found, r.Matches)
	}
	if data, cut, err := raw(t, s, "e1", "messages", 1); string(data) != "message 00" || cut || err != nil {
		t.Errorf("got %q, %v", data, err)
	}
	if _, _, err := raw(t, s, "e1", "messages", 102); kindOf(err) != KindNotFound {
		t.Errorf("got %v", err)
	}
	if got := search(t, s, SearchRequest{Text: "message 42", In: "response"}); got != "e1" {
		t.Errorf("got %q", got)
	}
	if got := search(t, s, SearchRequest{Text: "message 42", In: "request"}); got != "" {
		t.Errorf("got %q", got)
	}
	for _, r := range []ReadRequest{
		{Side: "messages", Message: 102}, {Side: "messages", Length: 3}, {Message: 1}, {Side: "messages", View: "head"}, {Side: "messages", Message: 1, Grep: "a"},
	} {
		r.ID = "e1"
		if _, err := s.Read(t.Context(), Owner, r); kindOf(err) != KindInvalid {
			t.Errorf("%+v: got %v", r, err)
		}
	}
	file := filepath.Join(t.TempDir(), "a.har")
	if _, err := s.ExportHAR(t.Context(), Owner, HARRequest{File: file}); err != nil {
		t.Fatal(err)
	}
	entry := readHAR(t, file).Log.Entries[0]
	if len(entry.Messages) != 101 || entry.Type != "websocket" {
		t.Fatalf("got %d messages, %q", len(entry.Messages), entry.Type)
	}
	sent := 0
	for _, m := range entry.Messages {
		if m.Type == "send" && m.Data == "/wAB" && m.Opcode == 2 {
			sent++
		}
	}
	if sent != 1 || entry.Messages[0].Data != "message 00" && entry.Messages[1].Data != "message 00" {
		t.Errorf("got %+v", entry.Messages[:2])
	}
}

// The page goes on when the disk is full, and the owner reads what is missing.
func TestProxyFullDisk(t *testing.T) {
	s, address := withProxy(t)
	answer := response("", strings.Repeat("0123456789", 20_000))
	l := newLab(t, answer)
	file := s.project.store
	if err := file.LimitSize(4096); err != nil {
		t.Fatal(err)
	}
	v := visitThrough(t, address)
	for range 400 { // more than what is kept in memory
		v.ask(get(l, "127.0.0.1", "/"), answer)
	}
	got := status(t, s)
	if r := got.Recording; !strings.Contains(r.Failing, "full") || r.Since.IsZero() || r.Waiting == 0 || r.Missed == 0 {
		t.Errorf("got %+v", r)
	}
	if s.Recording().Failing == "" {
		t.Error("nothing is said")
	}
	if _, err := s.Open("other", MayCreate); err == nil {
		t.Error("the project closed with what is not written")
	}
	missed := got.Recording.Missed
	if err := file.LimitSize(0); err != nil {
		t.Fatal(err)
	}
	if err := file.WritePending(); err != nil {
		t.Fatal(err)
	}
	result, err := s.Search(t.Context(), Owner, SearchRequest{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if g := result.Recording.Gaps; len(g) != 1 || g[0].Exchanges != missed || result.Recording.Failing != "" || len(result.Exchanges) != 400-missed {
		t.Errorf("got %+v and %d exchanges, %d missed", result.Recording, len(result.Exchanges), missed)
	}
}

// Whatever the name, nothing goes to Voight through its proxy.
func TestProxyToItself(t *testing.T) {
	s, address := withProxy(t)
	_, port, _ := net.SplitHostPort(address)
	for _, host := range []string{"127.0.0.1", "localhost", "0.0.0.0", "[::ffff:127.0.0.1]", "127.1", "2130706433"} {
		for _, ask := range []string{"GET http://%s:%s/ HTTP/1.1\r\n\r\n", "CONNECT %s:%s HTTP/1.1\r\n\r\n"} {
			visitThrough(t, address).ask(fmt.Sprintf(ask, host, port), "HTTP/1.1 502 Bad Gateway\r\n")
		}
	}
	if got := search(t, s, SearchRequest{Limit: 1}); !strings.HasPrefix(got, "e12") {
		t.Errorf("got %q", got)
	}
}

func TestOwnOnEveryAddress(t *testing.T) {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, own := range []string{"0.0.0.0", "::"} {
		for _, a := range addresses {
			prefix, err := netip.ParsePrefix(a.String())
			if err == nil && !isSame(prefix.Addr(), netip.MustParseAddr(own)) {
				t.Errorf("%s is not refused with a listener on %s", prefix.Addr(), own)
			}
		}
		if isSame(netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr(own)) {
			t.Error("another machine is refused")
		}
	}
}
