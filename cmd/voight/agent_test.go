package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"html"
	"io"
	"log"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/JoshuaMart/voight/internal/api"
	"github.com/JoshuaMart/voight/internal/daemon"
	"github.com/JoshuaMart/voight/internal/hookd/hookdtest"
)

// as returns a client of the API that calls as an agent, or as the owner.
func (d *daemonProcess) as(agent string) *api.Client {
	d.t.Helper()
	address, token, err := daemon.Home(d.home).Find(agent)
	if err != nil {
		d.t.Fatal(err)
	}
	return &api.Client{Address: address, Token: token}
}

func TestAgents(t *testing.T) {
	d := start(t, t.TempDir())
	url := reflecting(t, "unused", false)
	out, _ := d.voight(0, "", "agents")
	contains(t, out, "no agent")
	out, note := d.voight(0, "", "agents", "create", "bob")
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(program, "go-build") { // go test removes it, as go run does
		program = "voight"
		contains(t, note, "this program is a temporary one")
	}
	contains(t, out, "claude mcp add voight --env VOIGHT_HOME="+d.home, " -- "+program+" mcp --agent bob", "VOIGHT_AGENT=bob")
	file := filepath.Join(d.home, "agents", "bob")
	token, err := os.ReadFile(file)
	if err != nil || strings.Contains(out, strings.TrimSpace(string(token))) {
		t.Errorf("%v, or the token is shown:\n%s", err, out)
	}
	for path, want := range map[string]os.FileMode{file: 0o600, filepath.Dir(file): 0o700} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: got %v, %v", path, info.Mode(), err)
		}
	}
	d.voight(1, "", "agents", "create", "bob")
	d.voight(1, "", "agents", "create", "../bob")
	d.voight(2, "", "agents", "create")
	out, _ = d.voight(0, "", "agents", "--json")
	contains(t, out, `"name": "bob"`, `"actor": "agent:bob"`)

	// The command line is the agent's with its name. No parameter says who calls.
	d.voight(0, "", "send", url+"/reflect?n=1&type=application/json", "-H", "Cookie: session=0123456789abcdef")
	t.Setenv("VOIGHT_AGENT", "bob")
	out, _ = d.voight(0, "", "replay", "e1", "--set", "query:n=2", "--add", "query:m={{e1.cookie.session}}", "--remove", "query:type")
	contains(t, out, "e2  GET "+url+"/reflect?n=2&m=[secret:cookie.session]", "replays e1", "by agent:bob", "diff with e1: status 200 for both", `n: "1" -> "2"`)
	if got, err := d.as("").Call(t.Context(), "raw", map[string]string{"id": "e2", "side": "request"}); !strings.HasPrefix(string(got), "GET /reflect?n=2&m=0123456789abcdef HTTP/1.1\r\n") || !strings.Contains(string(got), "session=0123456789abcdef\r\n") {
		t.Errorf("sent %q, %v", got, err)
	}
	out, _ = d.voight(0, "", "read", "e1")
	contains(t, out, "session=[secret:cookie.session]")
	out, note = d.voight(0, "", "read", "e1", "--request", "--raw")
	contains(t, out, "session=[secret:cookie.session]")
	contains(t, note, "not the exact bytes")
	out, _ = d.voight(0, "", "compare", "e1", "e2")
	contains(t, out, `n: "1" -> "2"`)
	d.voight(2, "", "replay", "e1", "--set", "query:id")
	out, _ = d.voight(0, "", "replay", "e1", "--set", "query:n=3", "--dry-run")
	contains(t, out, "not sent", "GET /reflect?n=3&", "session=[secret:cookie.session]")
	out, _ = d.voight(0, "", "activity", "bob", "--limit", "3")
	contains(t, out, "bob  6 calls", "now: activity  agent bob; limit 3", "draft e1  set query n = 3", "compare e1  with e2  2 differences", "more: add --before c")
	out, _ = d.voight(0, "", "activity", "--kind", "send")
	contains(t, out, "bob  replay e1  set query n = 2; add query m = {{e1.cookie.session}}; remove query type  made e2: 200")
	d.voight(1, "", "activity", "--kind", "nope")
	d.voight(2, "", "replay", "e1", "--as", "anonymous", "--dry-run")
	d.voight(2, "", "replay", "e1", "--edit", "{")
	d.voight(2, "", "compare", "e1")

	// Without the agent, its token opens nothing, at once.
	client := d.as("bob")
	d.voight(0, "", "agents", "remove", "bob")
	if _, err := client.Call(t.Context(), "search", struct{}{}); err == nil || !strings.Contains(err.Error(), "token") {
		t.Errorf("got %v", err)
	}
	_, failure := d.voight(1, "", "search")
	contains(t, failure, `no agent is named "bob"`)
	d.voight(1, "", "agents", "remove", "bob")
}

// The owner chooses which agents read the secrets, and changes that while they work.
func TestAgentInClear(t *testing.T) {
	d := start(t, t.TempDir())
	const session = "0123456789abcdef"
	d.voight(0, "", "send", reflecting(t, "unused", false)+"/reflect?n=1", "-H", "Cookie: session="+session)
	reads := func(agent string, clear bool) {
		t.Helper()
		answer, err := d.as(agent).Call(t.Context(), "read", map[string]string{"id": "e1"})
		out := string(answer)
		if err != nil || strings.Contains(out, session) != clear || strings.Contains(out, "[secret:cookie.session]") == clear {
			t.Errorf("%s, in clear %v: %v\n%s", agent, clear, err, out)
		}
	}
	out, _ := d.voight(0, "", "agents", "create", "bob", "--clear")
	contains(t, out, "mcp --agent bob")
	d.voight(0, "", "agents", "create", "eve")
	reads("bob", true)
	reads("eve", false)
	out, _ = d.voight(0, "", "agents")
	if !regexp.MustCompile(`^bob .* secrets in clear\neve .* secrets masked\n$`).MatchString(out) {
		t.Errorf("got %s", out)
	}
	out, _ = d.voight(0, "", "agents", "--json")
	contains(t, out, `"in_clear": true`)
	if got := d.connect("bob").InitializeResult().Instructions; !strings.Contains(got, "in clear") {
		t.Errorf("got %s", got)
	}

	// Its token stays, and so does the date.
	before, err := os.Stat(filepath.Join(d.home, "agents", "bob"))
	if err != nil {
		t.Fatal(err)
	}
	client := d.as("bob")
	out, _ = d.voight(0, "", "agents", "mask", "bob")
	contains(t, out, "the secrets are masked for the agent bob")
	reads("bob", false)
	if _, err := client.Call(t.Context(), "search", struct{}{}); err != nil {
		t.Error(err)
	}
	if after, err := os.Stat(filepath.Join(d.home, "agents", "bob")); err != nil || !after.ModTime().Equal(before.ModTime()) || after.Mode().Perm() != 0o600 {
		t.Errorf("got %v, %v", after, err)
	}
	out, _ = d.voight(0, "", "agents", "unmask", "bob")
	contains(t, out, "the agent bob reads the secrets in clear")
	reads("bob", true)
	d.voight(0, "", "activity", "bob")
	d.voight(1, "", "agents", "unmask", "nobody")
	d.voight(2, "", "agents", "remove", "bob", "--clear")

	// No agent gives itself that.
	t.Setenv("VOIGHT_AGENT", "eve")
	_, failure := d.voight(1, "", "agents", "unmask", "eve")
	contains(t, failure, "only the owner")
	d.voight(1, "", "agents", "create", "eve2", "--clear")
	reads("eve", false)
}

// connect gives the tools of an agent, as its client sees them.
func (d *daemonProcess) connect(agent string) *sdk.ClientSession {
	d.t.Helper()
	d.t.Setenv("VOIGHT_HOME", d.home)
	in, toServer := io.Pipe()
	fromServer, out := io.Pipe()
	c := &cli{stdin: in, stdout: out, stderr: os.Stderr}
	go c.run(context.Background(), []string{"mcp", "--agent", agent})
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).
		Connect(d.t.Context(), &sdk.IOTransport{Reader: fromServer, Writer: toServer}, nil)
	if err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() { session.Close() })
	return session
}

func tool(t *testing.T, session *sdk.ClientSession, name, arguments string) (string, bool) {
	t.Helper()
	r, err := session.CallTool(t.Context(), &sdk.CallToolParams{Name: name, Arguments: jsontext.Value(arguments)})
	if err != nil {
		t.Fatalf("%s %s: %v", name, arguments, err)
	}
	return r.Content[0].(*sdk.TextContent).Text, r.IsError
}

// The daemon may start after the agent, and stop before it.
func TestToolsWithoutDaemon(t *testing.T) {
	home := t.TempDir()
	if err := daemon.Home(home).CreateAgent("bob", false); err != nil {
		t.Fatal(err)
	}
	d := &daemonProcess{t: t, home: home}
	session := d.connect("bob")
	if text, failed := tool(t, session, "search", "{}"); !failed || !strings.Contains(text, "voight serve") {
		t.Errorf("got %q", text)
	}
	d = start(t, home)
	if text, failed := tool(t, session, "search", "{}"); failed {
		t.Errorf("got %q", text)
	}
	if text, failed := tool(t, session, "search", `{"txet":"a"}`); !failed || !strings.Contains(text, "txet") {
		t.Errorf("got %q", text)
	}
	d.stop()
	if text, failed := tool(t, session, "search", "{}"); !failed || !strings.Contains(text, "voight serve") {
		t.Errorf("got %q", text)
	}
}

// secretText has what each encoding writes in its own way.
func secretText() string {
	const special = "+/=!*'()<&~%:"
	text := make([]byte, 44)
	for i := range text {
		text[i] = "ABCDEFGHJKMNPQRSTUVWXYZabcdefghjkmnpqrstuvwxyz23456789"[rand.IntN(54)]
		if i%7 == 5 {
			text[i] = special[rand.IntN(len(special))]
		}
	}
	return string(text)
}

func each(s, format string) string {
	var b strings.Builder
	for i := range len(s) {
		fmt.Fprintf(&b, format, s[i])
	}
	return b.String()
}

// encodings are the ways a page may write a value.
func encodings(s string) map[string]string {
	quoted, _ := json.Marshal(s)
	twice, _ := json.Marshal(string(quoted))
	return map[string]string{
		"json in json": string(twice), "query in a query": url.QueryEscape(url.QueryEscape(s)), "query in json in json": each(s, `\\u0025%02x`),
		"plain": s, "query": url.QueryEscape(s), "path": url.PathEscape(s), "percent": each(s, "%%%02x"),
		"json": strings.Trim(string(quoted), `"`), "slashes": strings.ReplaceAll(strings.Trim(string(quoted), `"`), "/", `\/`),
		"unicode": each(s, `\u%04x`), "hex": each(s, `\x%02x`), "html": html.EscapeString(s), "entities": each(s, "&#%d;"), "hexadecimal": each(s, "&#x%X;"),
		"base64": base64.StdEncoding.EncodeToString([]byte(s)), "base64url": base64.RawURLEncoding.EncodeToString([]byte(s)),
		"base64+1": base64.StdEncoding.EncodeToString([]byte("a" + s + "b")), "base64+2": base64.URLEncoding.EncodeToString([]byte("ab" + s + "cd")),
		"base64 in a query": url.QueryEscape(base64.StdEncoding.EncodeToString([]byte(s))),
	}
}

var (
	escapes = regexp.MustCompile(`%[0-9a-fA-F]{2}|\\u00[0-9a-fA-F]{2}|\\x[0-9a-fA-F]{2}|\\/`)
	digits  = regexp.MustCompile(`[A-Za-z0-9+/_-]{8,}`)
	hexText = regexp.MustCompile(`(?:[0-9a-fA-F]{2}){6,}`)
)

// leaks finds a piece of a secret in a text, however it is written.
func leaks(text string, secrets []string) string {
	decoded := []string{text}
	for range 2 { // one encoding may hold another
		last := decoded[len(decoded)-1]
		last = escapes.ReplaceAllStringFunc(last, func(e string) string {
			if e == `\/` {
				return "/"
			}
			n, _ := strconv.ParseUint(e[len(e)-2:], 16, 8)
			return string([]byte{byte(n)})
		})
		decoded = append(decoded, html.UnescapeString(last))
	}
	var b strings.Builder
	for _, t := range decoded {
		for _, run := range digits.FindAllString(t, -1) {
			run = strings.NewReplacer("-", "+", "_", "/").Replace(run)
			for at := range 4 {
				part := run[at:]
				out, _ := base64.RawStdEncoding.DecodeString(part[:len(part)/4*4])
				b.Write(out)
				b.WriteByte(0)
			}
		}
		for _, run := range hexText.FindAllString(t, -1) {
			out, _ := hex.DecodeString(run)
			b.Write(out)
			b.WriteByte(0)
		}
	}
	const piece = 8
	pieces := map[string]bool{}
	for _, secret := range secrets {
		for at := 0; at+piece <= len(secret); at++ {
			pieces[secret[at:at+piece]] = true
		}
	}
	for _, t := range append(decoded, b.String()) {
		for at := 0; at+piece <= len(t); at++ {
			if pieces[t[at:at+piece]] {
				return t[at : at+piece]
			}
		}
	}
	return ""
}

// reflecting is a site that gives its visitors their own secrets back, in every
// way and at every place.
func reflecting(t *testing.T, given string, http2 bool) string {
	t.Helper()
	site := http.NewServeMux()
	site.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Set-Cookie"] = []string{"fresh=" + given + "; Path=/; HttpOnly"}
		w.Header().Set("Location", "/next?token="+url.QueryEscape(given))
		w.WriteHeader(302)
	})
	site.HandleFunc("/reflect", func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Date"] = nil // two answers would differ by it when the second changes
		q := r.URL.Query()
		pad, _ := strconv.Atoi(q.Get("pad"))
		_, session, _ := strings.Cut(strings.Join(r.Header["Cookie"], "; "), "session=")
		session, _, _ = strings.Cut(session, ";")
		var b strings.Builder
		b.WriteString(`{"pad":"` + strings.Repeat("-", pad) + `","n":"` + q.Get("n") + `"`)
		for _, value := range []string{session, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), r.Header.Get("X-Api-Key"), q.Get("csrf")} {
			if text := encodings(value)[q.Get("as")]; value != "" {
				b.WriteString(`,"value":"` + strings.ReplaceAll(text, `"`, "'") + `"`)
			}
		}
		b.WriteString("}")
		w.Header().Set("X-Value", encodings(session)[q.Get("as")])
		w.Header().Set("Content-Type", q.Get("type"))
		if q.Get("zip") == "" {
			io.WriteString(w, b.String())
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		z := gzip.NewWriter(w)
		io.WriteString(z, b.String())
		z.Close()
	})
	site.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		text := "you are " + r.Header.Get("Cookie")
		conn.Write(append([]byte{0x81, byte(len(text))}, text...))
		// A message in two fragments, cut in the middle of the secret.
		half := len(text) - 20
		conn.Write(append([]byte{0x01, byte(half)}, text[:half]...))
		conn.Write(append([]byte{0x80, byte(len(text) - half)}, text[half:]...))
		io.Copy(io.Discard, conn)
	})
	server := httptest.NewUnstartedServer(site)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	if server.EnableHTTP2 = http2; http2 {
		server.StartTLS()
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)
	return server.URL
}

// No way out of the API gives a secret to an agent: every route, in both formats,
// every tool, and the files that an export writes. The owner makes the same calls,
// to know that they had something to hide.
func TestNothingLeaks(t *testing.T) { nothingLeaks(t, false) }

// TestNothingLeaksInHTTP2 is apart so that both can run at once, each in its process.
func TestNothingLeaksInHTTP2(t *testing.T) { nothingLeaks(t, true) }

func nothingLeaks(t *testing.T, http2 bool) {
	server := hookdtest.NewFake(t, true)
	home := t.TempDir()
	if err := daemon.Home(home).SetHookd(server.Config); err != nil {
		t.Fatal(err)
	}
	d := start(t, home)
	d.voight(0, "", "agents", "create", "bob")
	session, bearer, password, fresh, inRule := secretText(), secretText(), secretText(), secretText(), secretText()
	basic := base64.StdEncoding.EncodeToString([]byte("alice:" + password))
	secrets := []string{session, bearer, password, basic, fresh, inRule}
	// Those of another account, and what no browser would show: a header and a
	// parameter that nothing makes secret before an identity declares them.
	carol := map[string]string{"cookie": secretText(), "key": secretText(), "token": secretText()}
	for _, name := range slices.Sorted(maps.Keys(carol)) {
		secrets = append(secrets, carol[name])
	}
	secrets = append(secrets, hookdtest.Key)
	site := reflecting(t, fresh, http2)
	old := site // for what only HTTP/1.1 has
	if http2 {
		old = reflecting(t, fresh, false)
	}
	_, host, _ := strings.Cut(site, "://")

	// The traffic of the owner, through the proxy.
	browser := d.client()
	browser.Transport.(*http.Transport).ForceAttemptHTTP2 = http2
	browser.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	visit := func(path string, headers ...string) {
		t.Helper()
		r, err := http.NewRequest("GET", site+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header["Cookie"] = []string{"lang=fr; session=" + session}
		for i := 0; i < len(headers); i += 2 {
			r.Header[headers[i]] = []string{headers[i+1]}
		}
		resp, err := browser.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	d.voight(0, "", "configure", "--add-rule", `{"on":"request","part":"header","action":"add","name":"Authorization","with":"Bearer `+inRule+`","if":{"path":"/ruled"}}`)
	visit("/login")
	visit("/login", "Authorization", "Basic "+basic)
	visit("/next?token=" + url.QueryEscape(fresh))
	visit("/ruled")
	forms := slices.Sorted(maps.Keys(encodings("a")))
	for i, form := range forms {
		as := "/reflect?as=" + url.QueryEscape(form)
		visit(as+"&type=application/json", "Authorization", "Bearer "+bearer)
		visit(as+"&type=text/html&zip=1&pad="+strconv.Itoa(i), "Authorization", "Bearer "+bearer)
		// The secrets are over the limit of an answer, a little further each time.
		visit(as+"&type=text/plain&pad="+strconv.Itoa(5900+7*i), "Authorization", "Bearer "+bearer)
	}
	// A WebSocket.
	conn, err := net.Dial("tcp", d.proxyAddress())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET %s/ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nCookie: session=%s\r\n\r\n", old, host, session)
	r := bufio.NewReader(conn)
	for line := ""; line != "\r\n"; line, err = r.ReadString('\n') {
		if err != nil {
			t.Fatal(err)
		}
	}
	io.ReadFull(r, make([]byte, 2+4+2*len("you are session="+session)))
	mask := []byte{1, 2, 3, 4}
	sent := []byte(session)
	for i := range sent {
		sent[i] ^= mask[i%4]
	}
	conn.Write(slices.Concat([]byte{0x81, 0x80 | byte(len(sent))}, mask, sent))

	// Those of the owner's tools: a malformed head, a proxy header, a note.
	d.voight(0, "GET /raw HTTP/1.1\nHost: a\nproxy-authorization : Basic "+basic+"\nCOOKIE:session="+session+"\n\n", "send", "--to", old, "--raw", "-")
	d.voight(0, "", "note", "e1", "the session is "+session+", in base64 "+base64.StdEncoding.EncodeToString([]byte(session)))
	last := 3*len(forms) + 6
	socket := fmt.Sprintf("e%d", last-1)
	owner, agent := d.as(""), d.as("bob")
	d.voight(0, "", "send", site+"/reflect?as=plain&csrf="+url.QueryEscape(carol["token"]), "-H", "Cookie: session="+carol["cookie"], "-H", "X-Api-Key: "+carol["key"])
	signedIn := fmt.Sprintf("e%d", last+1)
	ask := func(client *api.Client, route, request string) string {
		t.Helper()
		out, err := client.Call(t.Context(), route, jsontext.Value(request))
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", route, request, err, out)
		}
		return string(out)
	}
	ask(agent, "configure", `{"identities":[{"name":"carol","from":"`+signedIn+`","take":["cookie.session","header.X-Api-Key","query.csrf"]}]}`)
	// A callback that has them all.
	hooked := regexp.MustCompile(`hook h1  http://([0-9a-f]{16})`).FindStringSubmatch(ask(agent, "send", `{"url":"`+site+`/reflect?as=plain&n={{oob.http}}"}`))
	if hooked == nil {
		t.Fatal("no hook")
	}
	for _, form := range slices.Sorted(maps.Keys(encodings("a"))) {
		text := ""
		for _, secret := range secrets {
			text += encodings(secret)[form] + "\n"
		}
		server.Fire(hooked[1], "http", "192.0.2.1", map[string]any{
			"method": "POST", "path": "/?a=" + url.QueryEscape(session), "body": text,
			"headers": map[string]string{"Authorization": "Bearer " + bearer, "Cookie": "session=" + session, "X-Api-Key": carol["key"]},
		})
	}
	server.Fire(hooked[1], "smtp", "192.0.2.1", map[string]any{"helo": "a", "mail_from": "a@b", "rcpt_to": []string{"c@d"}, "subject": session, "body": "csrf=" + carol["token"]})
	ask(owner, "oob", `{"id":"h1","wait":true}`)
	// A path and names of parameters that have them, in each form, for the routes.
	for _, form := range slices.Sorted(maps.Keys(encodings("a"))) {
		value := encodings(session)[form]
		d.voight(0, "", "send", site+"/files/"+url.PathEscape(value)+"/12?"+url.QueryEscape(encodings(bearer)[form])+"=1")
	}
	d.voight(0, "", "send", site+"/files/none/12", "-X", "POST", "-d", session+"=1&"+carol["key"]+"=2", "-H", "Content-Type: application/x-www-form-urlencoded")
	// The secret that makes the hooks readable.
	db, err := sql.Open("sqlite", "file://"+filepath.Join(home, "projects", "default.db")+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var hookSecret string
	if err := db.QueryRow("SELECT secret FROM collector").Scan(&hookSecret); err != nil || len(hookSecret) < 32 {
		t.Fatalf("got %d bytes, %v", len(hookSecret), err)
	}
	secrets = append(secrets, hookSecret)
	waitFor(t, "the messages", func() bool {
		out, err := owner.Call(t.Context(), "read", map[string]any{"id": socket, "side": "messages", "message": 3})
		return err == nil && len(out) > 0
	})

	type call struct {
		route   string
		request string
	}
	var calls []call
	add := func(route, format string, args ...any) {
		calls = append(calls, call{route, fmt.Sprintf(format, args...)})
	}
	quote := func(s string) string { q, _ := json.Marshal(s); return string(q) }
	add("search", `{}`)
	add("search", `{"text":"session"}`)
	add("search", `{"path":"token"}`)
	for id := 1; id <= last; id++ {
		add("read", `{"id":"e%d"}`, id)
		add("raw", `{"id":"e%d"}`, id)
		add("raw", `{"id":"e%d","side":"request"}`, id)
		add("read", `{"id":"e%d","side":"request","view":"head"}`, id)
		add("read", `{"id":"e%d","grep":"session"}`, id)
		add("read", `{"id":"e%d","grep":"value"}`, id)
		add("read", `{"id":"e%d","view":"body","json":"value"}`, id)
		add("compare", `{"id":"e%d","with":"e%d"}`, id, max(1, id-1))
	}
	for _, side := range []string{"browser-request", "browser-response", "interim", "leftover"} {
		add("read", `{"id":"e4","side":%q}`, side)
		add("raw", `{"id":"e4","side":%q}`, side)
	}
	for message := range 4 {
		add("read", `{"id":%q,"side":"messages","message":%d}`, socket, message)
		add("raw", `{"id":%q,"side":"messages","message":%d}`, socket, message)
	}
	// A range that starts or ends inside a secret, and pages one after the other.
	for from := 0; from < 260; from += 13 {
		add("read", `{"id":"e5","view":"body","from":%d,"length":21}`, from)
		add("read", `{"id":"e5","side":"request","view":"head","from":%d,"length":21}`, from)
		add("read", `{"id":%q,"side":"messages","message":2,"from":%d,"length":21}`, socket, from/3)
	}
	add("replay", `{"id":"e5"}`)
	add("replay", `{"id":"e6","edits":[{"op":"set","part":"query","name":"pad","value":9000},{"op":"set","part":"query","name":"as","value":"json"},{"op":"set","part":"query","name":"n","value":"a-long-value-that-comes-back"}]}`)
	add("replay", `{"id":"e5","noise":true,"edits":[{"op":"set","part":"query","name":"n","value":"{{e5.cookie.session}}"}]}`)
	add("replay", `{"id":"e7","edits":[{"op":"set","part":"cookie","name":"session","value":"{{e1.set-cookie.fresh}}"}]}`)
	add("replay", `{"id":"e5","edits":[{"op":"set","part":"cookie","name":"nope","value":"a"}]}`)
	add("replay", `{"id":"e5","tries":[{"part":"cookie","name":"session","values":["{}zq","a-guess-of-the-value"]},{"part":"query","name":"as","values":["json","base64","nope"]},{"part":"query","name":"type","values":["{};{{e5.cookie.session}}"]}]}`)
	add("replay", `{"id":"e5","edits":[{"op":"set","part":"header","name":"cookie","find":"zz","value":"a"}]}`)
	add("replay", `{"id":"e5","edits":[{"op":"set","part":"cookie","name":"session","value":"{{e5.cookie.nope}}"}]}`)
	add("replay", `{"id":"e5","edits":[{"op":"convert","to":"json"}]}`)
	add("replay", `{"id":"e5","target":"http://localhost:%s"}`, host[strings.Index(host, ":")+1:])
	add("draft", `{"id":"e5"}`)
	add("draft", `{"id":%q}`, signedIn)
	add("draft", `{"id":"e5","edits":[{"op":"convert","to":"POST"},{"op":"convert","to":"json"}]}`)
	add("draft", `{"id":"e5","edits":[{"op":"set","part":"header","name":"cookie","find":"zz","value":"a"}]}`)
	add("draft", `{"raw":%s,"protocol":"h2"}`, quote("GET / HTTP/1.1\r\nHost: a\r\nCookie: a="+session+"\r\n\r\n"))
	add("send", `{"url":"%s/reflect?as=plain","headers":["Cookie: session={{e5.cookie.session}}","Authorization: {{e5.authorization}}"]}`, site)
	add("send", `{"target":%q,"raw":"GET /login?a={{e5.cookie.session}} HTTP/1.1\r\nHost: a\r\n\r\n"}`, site)
	add("sequence", `{"target":%q,"connections":[{"id":"a","steps":[{"send":{"text":"GET /reflect?as=base64 HTTP/1.1\r\nHost: a\r\nCookie: {{e5.cookie}}\r\n\r\n"}},{"read":{"responses":1}}]}]}`, site)
	if http2 {
		add("send", `{"url":"%s/reflect?as=plain","protocol":"h2","headers":["Cookie: session={{e5.cookie.session}}","Authorization: {{e5.authorization}}"]}`, site)
		add("send", `{"target":%q,"protocol":"h2","raw":"HTTP/2\n:method: GET\n:path: /login?a={{e5.cookie.session}}\n:scheme: https\n:authority: a\ncookie: a=1\ncookie: {{e5.cookie}}\n\n"}`, site)
		add("send", `{"target":%q,"protocol":"h2","raw":"HTTP/2\n{{e5.cookie.session}}\n\n"}`, site)
		// Raw frames, those of a secret cut in two included, a race, and errors.
		first, second, _ := strings.Cut(session, session[20:])
		second = session[20:] + second
		add("sequence", `{"target":%q,"connections":[{"id":"a","protocol":"h2","steps":[
			{"request":{"path":"/reflect?as=json","headers":["cookie: {{e5.cookie}}"],"times":3,"hold":true}},{"release":true},{"read":{"responses":3}},
			{"frames":[{"type":"HEADERS","flags":["END_HEADERS"],"stream":7,"headers":[":method: POST",":scheme: https",":authority: a",":path: /reflect?as=plain","cookie: session={{e5.cookie.session}}"]},
				{"type":"DATA","stream":7,"payload":"{{e5.cookie.session}}"},{"type":"DATA","flags":["END_STREAM"],"stream":7,"payload":"{{e5.authorization}}"}]},{"read":{"responses":1}},
			{"frames":[{"type":"0x42","payload":"{{e5.cookie.session}}","length":99999}]},{"read":{"responses":1,"timeout_ms":200}}]}]}`, site)
		add("sequence", `{"target":%q,"connections":[{"id":"a","protocol":"h2","steps":[
			{"frames":[{"type":"HEADERS","flags":["END_HEADERS"],"stream":1,"headers":[":method: POST",":scheme: https",":authority: a",":path: /reflect?as=plain","cookie: session={{e5.cookie.session}}"]},
				{"type":"DATA","stream":1,"payload":%s},{"type":"DATA","flags":["END_STREAM"],"stream":1,"payload":%s}]},{"read":{"responses":1}}]}]}`, site, quote(first), quote(second))
		add("replay", `{"id":"e5","protocol":"http/1.1"}`)
		add("replay", `{"id":"e5","protocol":"http/1.1","edits":[{"op":"add","part":"header","name":"x","value":"a\r\nb: {{e5.cookie.session}}","raw":true}]}`)
		add("replay", `{"id":"e%d","protocol":"h2","target":%q}`, last-1, site)
		add("search", `{"protocol":"h2"}`)
	}
	for id := 1; id < 12; id++ {
		add("read", `{"id":"s%d"}`, id)
	}
	add("read", `{"id":%q}`, signedIn)
	add("raw", `{"id":%q,"side":"request"}`, signedIn)
	for _, form := range forms {
		add("replay", `{"id":%q,"as":["carol"],"edits":[{"op":"set","part":"query","name":"as","value":%q}]}`, signedIn, form)
	}
	add("replay", `{"id":%q,"as":["carol","anonymous"],"noise":true}`, signedIn)
	add("replay", `{"id":"e5","as":["carol","anonymous"],"edits":[{"op":"add","part":"query","name":"csrf","value":"{{carol.token.csrf}}"}]}`)
	add("replay", `{"id":"e5","as":["dave"]}`)
	add("replay", `{"id":%q,"as":["carol"],"edits":[{"op":"set","part":"header","name":"X-Api-Key","find":"zz","value":"a"}]}`, signedIn)
	add("send", `{"url":"%s/reflect?as=json&n={{oob.smtp}}","headers":["Cookie: {{carol.cookie}}","X-Api-Key: {{carol.header.X-Api-Key}}"]}`, site)
	add("configure", `{"identities":[{"name":"carol","cookies":["other={{%s.cookie.session}}"]}]}`, signedIn)
	add("configure", `{"identities":[{"name":"carol","remove":["cookie.nope"]}]}`)
	add("oob", `{}`)
	add("oob", `{"id":"h1","wait":true}`)
	for id := 1; id <= len(forms)+1; id++ {
		add("oob", `{"id":"i%d"}`, id)
		add("oob", `{"id":"i%d","from":%d,"length":40}`, id, 7*id)
	}
	add("oob", `{"create":1}`)
	add("search", `{"callback":true}`)
	add("search", `{"text":"192.0.2.1"}`)
	add("note", `{"id":"e1","text":"seen by bob"}`)
	add("configure", `{}`)
	add("configure", `{"history":true}`)
	add("configure", `{"allowed":["*"],"add_rules":[{"on":"request","part":"header","action":"add","name":"Cookie","with":%s,"find":"a"}]}`, quote("a="+session))
	add("activity", `{"limit":500}`)
	for _, kind := range []string{"read", "send", "configure", "failed", "callback"} {
		add("activity", `{"kind":%q,"agent":"bob","limit":10}`, kind)
	}
	add("sitemap", `{}`)
	add("sitemap", `{"limit":500}`)
	for _, left := range []string{"route", "parameter", "identity"} {
		add("sitemap", `{"not_tried":%q,"as":"carol","limit":500}`, left)
	}
	routed := last + 3 // after the one signed in and that of the hook
	for id := 1; id <= routed+len(encodings("a")); id++ {
		if id%5 == 0 || id >= last { // those before have the routes of the same few paths
			add("sitemap", `{"id":"e%d"}`, id)
		}
	}
	add("sitemap", `{"path":%s}`, quote(session))
	add("sitemap", `{"split":"e%d"}`, routed)
	add("sitemap", `{"merge":["e%d","e%d"]}`, routed, routed+1)
	add("search", `{"route":"e%d","limit":100}`, routed)
	add("search", `{"as":"carol"}`)
	add("search", `{"as":"anonymous"}`)
	add("configure", `{"history":true}`)
	add("sequences", `{}`)
	add("sequences", `{"actor":"agent:bob","before":"s9","limit":2}`)
	add("release", `{"id":"b1","raw":%s}`, quote(session))
	add("proxy", `{}`)
	add("proxy/certificate", `{}`)
	add("projects", `{}`)
	add("projects/open", `{"name":"default"}`)
	add("projects/delete", `{"name":"default"}`)
	add("rebuild", `{}`)
	add("nothing", `{}`)
	folder := t.TempDir()
	files := []string{}
	for _, who := range []string{"owner", "agent"} {
		files = append(files, filepath.Join(folder, who+".db"), filepath.Join(folder, who+".har"))
	}
	add("projects/export", `{"path":"FILE.db"}`)
	add("projects/export", `{"path":%s}`, quote("/nowhere/"+session))
	add("projects/export-har", `{"file":"FILE.har"}`)

	// Every route is there.
	source, err := os.ReadFile("../../internal/api/server.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := regexp.MustCompile(`"POST /api/([^"]+)"`).FindAllSubmatch(source, -1)
	for _, r := range routes {
		if route := string(r[1]); route == "events" || route == "hold" {
			continue // they never end. TestEvents reads all of the first, and an agent is refused the second
		}
		if !slices.ContainsFunc(calls, func(c call) bool { return c.route == string(r[1]) }) {
			t.Errorf("%s is not called", r[1])
		}
	}
	if len(routes) < 15 {
		t.Errorf("only %d routes", len(routes))
	}

	hidden := map[string]int{}
	run := func(client *api.Client, who string, c call) string {
		request := strings.ReplaceAll(c.request, "FILE", filepath.Join(folder, who))
		if client.JSON {
			request = strings.NewReplacer(".db", ".json.db", ".har", ".json.har").Replace(request)
		}
		client.Note = nil
		out, err := client.Call(t.Context(), c.route, jsontext.Value(request))
		text := string(out)
		if err != nil {
			text += err.Error()
		}
		return text
	}
	for _, asJSON := range []bool{false, true} {
		owner.JSON, agent.JSON = asJSON, asJSON
		for _, c := range calls {
			if asJSON || strings.Contains(c.request, `"allowed"`) {
				continue // once is enough, and the second by the agent only: it writes a secret itself
			}
			if leaks(run(owner, "owner", c), secrets) != "" {
				hidden[c.route]++
			}
		}
		for _, c := range calls {
			out := run(agent, "agent", c)
			if found := leaks(out, secrets); found != "" {
				t.Errorf("%s %s (JSON: %t) shows %q in\n%.1500s", c.route, c.request, asJSON, found, out)
			}
		}
	}
	for _, route := range []string{"search", "read", "raw", "compare", "replay", "draft", "send", "sequence", "configure", "oob", "activity", "sitemap"} {
		if hidden[route] == 0 {
			t.Errorf("the owner saw no secret in %s: the test proves nothing there", route)
		}
	}

	// The files.
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		found := leaks(string(content), secrets)
		if isOwner := strings.Contains(file, "owner"); isOwner == (found == "") {
			at := max(0, bytes.Index(content, []byte(found)))
			t.Errorf("%s: found %q in %q", filepath.Base(file), found, content[max(0, at-300):min(at+100, len(content))])
		}
		// Nobody needs these two in a copy, not even the owner.
		if found := leaks(string(content), []string{hookSecret, hookdtest.Key}); found != "" && strings.HasSuffix(file, ".db") && !strings.Contains(file, "owner") || bytes.Contains(content, []byte(hookSecret)) {
			t.Errorf("%s has a secret of Hookd", filepath.Base(file))
		}
	}

	// The tools, which are the same calls.
	tools := d.connect("bob")
	named := map[string]bool{"search": true, "read": true, "replay": true, "send": true, "sequence": true, "compare": true, "configure": true, "note": true, "oob": true, "sitemap": true}
	largest := map[string]int{}
	for i, c := range calls {
		// The text is the one checked above: a sample shows that nothing is added.
		if !named[c.route] || i%8 > 0 && (c.route == "read" || c.route == "compare") {
			continue
		}
		out, _ := tool(t, tools, c.route, c.request)
		if leaks(out, secrets) != "" {
			t.Errorf("the tool %s %s shows %q in\n%.1500s", c.route, c.request, leaks(out, secrets), out)
		}
		kind := c.route
		if strings.Contains(c.request, `"as":["carol","anonymous"]`) {
			kind = "replay as two"
		}
		largest[kind] = max(largest[kind], len(out))
	}
	// About 500 tokens for a send or a replay, twice that with all a replay may
	// say, and 2000 for the others.
	t.Logf("the largest answers, in bytes: %v", largest)
	for route, size := range largest {
		most := 8000
		if route == "send" || route == "replay" {
			most = 3700
		}
		if size > most {
			t.Errorf("an answer of %s has %d bytes", route, size)
		}
	}

	// A guess, right or wrong, has the same answer. That to a wrong one has nothing of it,
	// so it is asked for once: each search reads the whole history through the mask.
	wrong := map[string]string{}
	guess := func(route, request, text string) {
		t.Helper()
		if wrong[route+request] == "" {
			wrong[route+request] = run(agent, "agent", call{route, fmt.Sprintf(request, quote("wrong-guess\x7f"))})
		}
		if got := run(agent, "agent", call{route, fmt.Sprintf(request, quote(text))}); got != wrong[route+request] {
			t.Errorf("%s tells that %q is right: %s", route, text, got)
		}
	}
	for i, form := range forms {
		text := encodings(secrets[i%len(secrets)])[form]
		for j, length := range []int{12, len(text)} {
			right := text[:length]
			guess("search", fmt.Sprintf(`{"text":%%s,"exact":%t}`, (i+j)%2 == 0), right)
			guess("search", `{"path":%s}`, right)
			guess("search", `{"type":%s}`, right)
			guess("sitemap", `{"path":%s}`, right)
			wrong := right[:length-1] + "\x7f"
			a, b := run(agent, "agent", call{"read", fmt.Sprintf(`{"id":"e5","grep":%s}`, quote(right))}), run(agent, "agent", call{"read", fmt.Sprintf(`{"id":"e5","grep":%s}`, quote(wrong))})
			if strings.ReplaceAll(a, quote(right), "") != strings.ReplaceAll(b, quote(wrong), "") {
				t.Errorf("a grep tells that %q is right: %s", right, a)
			}
		}
	}

	// And the values went to the target.
	out, err := owner.Call(t.Context(), "search", jsontext.Value(`{"actor":"agent:bob","text":`+quote(session)+`,"in":"request","limit":100}`))
	if err != nil || !bytes.Contains(out, []byte(`"id"`)) {
		t.Errorf("got %s, %v", out, err)
	}
}
