package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json/v2"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/internal/daemon"
)

// proxyAddress is where the live proxy of a daemon listens.
func (d *daemonProcess) proxyAddress() string {
	d.t.Helper()
	found := regexp.MustCompile(`live proxy listens on (\S+):`).FindStringSubmatch(d.log.String())
	if found == nil {
		d.t.Fatalf("no proxy in\n%s", d.log)
	}
	return found[1]
}

// client is a browser that goes through the proxy and trusts its certificate.
func (d *daemonProcess) client() *http.Client {
	d.t.Helper()
	file := filepath.Join(d.t.TempDir(), "voight.pem")
	d.voight(0, "", "proxy", "certificate", file)
	content, err := os.ReadFile(file)
	if err != nil || bytes.Contains(content, []byte("PRIVATE")) {
		d.t.Fatalf("got %s, %v", content, err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(content)
	transport := &http.Transport{
		Proxy:           http.ProxyURL(&url.URL{Scheme: "http", Host: d.proxyAddress()}),
		TLSClientConfig: &tls.Config{RootCAs: roots}, MaxIdleConnsPerHost: 100, DisableCompression: true,
	}
	d.t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 30 * time.Second}
}

func fetch(t *testing.T, c *http.Client, url string) string {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestProxyCommands(t *testing.T) {
	home := t.TempDir()
	d := start(t, home, "--allow", "localhost")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "hello %s", r.Header.Get("X-Role"))
	}))
	t.Cleanup(server.Close)
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	c := d.client()
	inside, outside := "https://localhost:"+port, "https://127.0.0.1:"+port

	if got := fetch(t, c, inside+"/one"); got != "hello " {
		t.Errorf("got %q", got)
	}
	out, _ := d.voight(0, "", "configure", "--add-rule", `{"on":"request","part":"header","action":"add","name":"X-Role","with":"the admin","if":{"path":"/two"}}`)
	contains(t, out, "rule r1: on a request, add the header X-Role with 'the admin', if path /two")
	if got := fetch(t, c, inside+"/two"); got != "hello the admin" {
		t.Errorf("got %q", got)
	}
	out, _ = d.voight(0, "", "search")
	contains(t, out, "e2  GET "+inside+"/two  200", "by proxy  rules applied")
	out, _ = d.voight(0, "", "read", "e2")
	contains(t, out, "made by proxy", "TLS 1.3, certificate not valid: ", "rule r1 changed the request", "what the browser sent, ", "X-Role: the admin")
	out, _ = d.voight(0, "", "read", "e2", "--browser", "--request", "--raw")
	if strings.Contains(out, "X-Role") || !strings.HasPrefix(out, "GET /two HTTP/1.1\r\n") {
		t.Errorf("got %q", out)
	}
	d.voight(1, "", "read", "e1", "--browser", "--request")

	// Out of the scope: seen, counted, and nothing else. The certificate is that of
	// the target, which this browser does not trust.
	if _, err := c.Get(outside + "/secret"); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("got %v", err)
	}
	out, _ = d.voight(0, "", "proxy")
	contains(t, out, "the live proxy listens on "+d.proxyAddress(), "127.0.0.1  1 connections", "to add one: configure --allow localhost,127.0.0.1", "rule r1")
	out, _ = d.voight(0, "", "proxy", "--json")
	var status struct {
		Address string `json:"address"`
		Ignored []struct {
			Host string `json:"host"`
		} `json:"ignored"`
	}
	if err := json.Unmarshal([]byte(out), &status); err != nil || status.Address != d.proxyAddress() || len(status.Ignored) != 1 || status.Ignored[0].Host != "127.0.0.1" || strings.Contains(out, "recording") {
		t.Errorf("got %s, %v", out, err)
	}
	d.voight(0, "", "configure", "--allow", "localhost,127.0.0.1", "--remove-rule", "r1", "--never-decrypt", "bank.test")
	out, _ = d.voight(0, "", "search", "--host", "127.0.0.1")
	contains(t, out, "no exchange matches")
	fetch(t, c, outside+"/now")
	out, _ = d.voight(0, "", "search", "--host", "127.0.0.1")
	contains(t, out, "/now  200")
	out, _ = d.voight(0, "", "configure")
	contains(t, out, "never decrypted by the proxy: bank.test", "rules of the proxy: none")

	out, _ = d.voight(0, "", "proxy", "certificate")
	contains(t, out, "BEGIN CERTIFICATE", "SHA-256: ", "--proxy-server=http://"+d.proxyAddress(), "--ignore-certificate-errors-spki-list=")
	if strings.Contains(out, "PRIVATE") {
		t.Error("the private key is shown")
	}
	mine := filepath.Join(t.TempDir(), "mine")
	if err := os.WriteFile(mine, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.voight(1, "", "proxy", "certificate", mine)
	if content, err := os.ReadFile(mine); string(content) != "mine" {
		t.Errorf("a file is overwritten with %q, %v", content, err)
	}
	for _, wrong := range [][]string{
		{"proxy", "what"}, {"configure", "--add-rule", `{"on":"request","typo":1}`}, {"read", "e1", "2"}, {"read", "e1", "--messages", "--raw"},
		{"read", "e1", "--browser"}, {"read", "e1", "--messages", "--leftover"}, {"read", "e1", "--interim", "--request"},
		{"read", "e1", "--interim", "--browser"}, {"read", "e1", "--browser", "--request", "--head"},
	} {
		d.voight(2, "", wrong...)
	}
	d.voight(1, "", "configure", "--add-rule", `{"on":"request"}`)

	// The authority is that of the folder, and its key is private.
	before := d.log.String()
	d.stop()
	info, err := os.Stat(filepath.Join(home, "authority.pem"))
	if err != nil || info.Mode() != 0o600 {
		t.Errorf("got %v, %v", info, err)
	}
	if strings.Contains(before+d.log.String(), "PRIVATE") {
		t.Error("the key is in the log")
	}
	again := start(t, home)
	if got, _ := again.voight(0, "", "proxy", "certificate"); got[:200] != out[:200] {
		t.Error("the authority changed")
	}
}

func TestAddresses(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	home := t.TempDir()
	t.Setenv("VOIGHT_HOME", home)
	// What a daemon that died left. While the next one starts, a command that reads it would
	// give the token to whoever listens there now.
	stale := filepath.Join(home, "daemon.json")
	if err := os.WriteFile(stale, []byte(`{"address":"127.0.0.1:1","pid":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for option, want := range map[string]string{"--proxy": "give another address with --proxy, or off", "--listen": "give another address with --listen"} {
		args := []string{"serve", "--listen", "127.0.0.1:0", "--proxy", "off", option, busy.Addr().String()} // the last one counts
		var log bytes.Buffer
		if code := (&cli{stderr: &log}).run(t.Context(), args); code != 1 || !strings.Contains(log.String(), want) {
			t.Errorf("%s: got %d, %s", option, code, &log)
		}
		if _, err := os.Stat(stale); err == nil {
			t.Error("the address of a dead daemon is still there")
		}
	}
	off := start(t, t.TempDir(), "--proxy", daemon.NoProxy)
	out, _ := off.voight(0, "", "proxy")
	contains(t, out, "the live proxy does not run")
	open := start(t, t.TempDir(), "--proxy", "0.0.0.0:0")
	waitFor(t, "the warning", func() bool { return strings.Contains(open.log.String(), "other machines can use the proxy") })
}

// Neither the API nor the proxy is a target, through the proxy either.
func TestProxyNeverReachesVoight(t *testing.T) {
	d := start(t, t.TempDir())
	home := daemon.Home(d.home)
	api, _, err := home.Find("")
	if err != nil {
		t.Fatal(err)
	}
	through := d.proxyAddress()
	for _, address := range []string{api, through} {
		_, port, _ := net.SplitHostPort(address)
		for _, host := range []string{"127.0.0.1", "localhost", "0.0.0.0", "[::ffff:127.0.0.1]"} {
			for _, ask := range []string{"POST http://%s:%s/api/search HTTP/1.1\r\nHost: %[1]s:%[2]s\r\nContent-Length: 2\r\n\r\n{}", "CONNECT %s:%s HTTP/1.1\r\n\r\n"} {
				conn, err := net.Dial("tcp", through)
				if err != nil {
					t.Fatal(err)
				}
				fmt.Fprintf(conn, ask, host, port)
				answer, _ := io.ReadAll(conn)
				conn.Close()
				if !strings.HasPrefix(string(answer), "HTTP/1.1 502 ") || !strings.Contains(string(answer), "Voight itself") {
					t.Errorf("%s:%s: got %q", host, port, answer)
				}
			}
		}
	}
}

// A witness is a target that keeps all that it receives, and all that it sends.
type witness struct {
	listener net.Listener
	mu       sync.Mutex
	received map[string]string // by the path, which is unique
}

func newWitness(t *testing.T, config *tls.Config) *witness {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if config != nil {
		listener = tls.NewListener(listener, config)
	}
	t.Cleanup(func() { listener.Close() })
	w := &witness{listener: listener, received: map[string]string{}}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go w.serve(conn)
		}
	}()
	return w
}

// serve keeps each read of a body, whole or not, and answers slowly.
func (w *witness) serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for {
		head, path, length := "", "", 0
		for !strings.HasSuffix(head, "\r\n\r\n") {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			fmt.Sscanf(line, "POST %s HTTP/1.1", &path)
			fmt.Sscanf(line, "Content-Length: %d", &length)
			head += line
		}
		keep := func(s string) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.received[path] += s
		}
		keep(head)
		for buf := make([]byte, 4096); length > 0; {
			n, err := r.Read(buf[:min(length, len(buf))])
			keep(string(buf[:n]))
			if length -= n; err != nil {
				return
			}
		}
		fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n", 10*len(path))
		for range 10 {
			io.WriteString(conn, path)
			time.Sleep(time.Millisecond)
		}
	}
}

// The end criterion of the record: whatever moment Voight dies at, what a target
// received and what a browser read are in the history.
func TestKillDuringTraffic(t *testing.T) {
	home := t.TempDir()
	const rounds = 5
	for round := range rounds {
		killDuringTraffic(t, home, round)
	}
}

func killDuringTraffic(t *testing.T, home string, round int) {
	d := start(t, home)
	secure := httptest.NewUnstartedServer(nil)
	secure.StartTLS()
	certificate := secure.TLS.Certificates
	secure.Close()
	plain, hidden := newWitness(t, nil), newWitness(t, &tls.Config{Certificates: certificate})
	through := d.proxyAddress()
	d.client() // waits for the daemon

	read := map[string]string{} // by path, what a browser read of the answer
	var mu sync.Mutex
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var wg sync.WaitGroup
	for browser := range 12 {
		wg.Go(func() {
			conn, err := net.Dial("tcp", through)
			if err != nil {
				return
			}
			defer context.AfterFunc(ctx, func() { conn.Close() })()
			defer conn.Close()
			prefix := "http://" + plain.listener.Addr().String()
			if browser%2 == 1 {
				prefix = ""
				fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\n\r\n", hidden.listener.Addr())
				if _, err := io.ReadFull(conn, make([]byte, len("HTTP/1.1 200 Connection established\r\n\r\n"))); err != nil {
					return
				}
				conn = tls.Client(conn, &tls.Config{InsecureSkipVerify: true})
			}
			for i := 0; ; i++ {
				path := fmt.Sprintf("/r%d-b%d-%d", round, browser, i)
				body := strings.Repeat("0123456789", rand.IntN(3000))
				if _, err := fmt.Fprintf(conn, "POST %s%s HTTP/1.1\r\nContent-Length: %d\r\n\r\n%s", prefix, path, len(body), body); err != nil {
					return
				}
				want := len(fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n", 10*len(path))) + 10*len(path)
				for buf := make([]byte, 100); want > 0; {
					n, err := conn.Read(buf[:min(want, len(buf))])
					mu.Lock()
					read[path] += string(buf[:n])
					mu.Unlock()
					if want -= n; err != nil {
						return
					}
				}
			}
		})
	}
	for _, w := range []*witness{plain, hidden} {
		requests := 1 + rand.IntN(40)
		waitFor(t, "the traffic", func() bool {
			w.mu.Lock()
			defer w.mu.Unlock()
			return len(w.received) >= requests
		})
	}
	d.process.Process.Kill()
	d.process.Wait()
	time.Sleep(50 * time.Millisecond) // the last bytes reach the target
	cancel()
	wg.Wait()

	again := start(t, home)
	defer again.stop()
	contains(t, again.log.String(), "connections of the browser that a crash cut")
	db, err := sql.Open("sqlite", "file://"+filepath.Join(home, "projects", "default.db")+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	recorded := func(path string) (sent, received []byte) {
		t.Helper()
		rows, err := db.Query(`SELECT substr(b.data, q.start - s.start + 1, q.size) FROM exchange e JOIN request q ON q.exchange_id = e.id
			JOIN send s ON s.connection_id = q.connection_id AND s.start <= q.start AND q.start < s.start + (SELECT size FROM blob WHERE id = s.blob_id)
			JOIN blob b ON b.id = s.blob_id WHERE e.path = ?`, path)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			if err := rows.Scan(&sent); err != nil {
				t.Fatal(err)
			}
		}
		var body []byte
		db.QueryRow(`SELECT r.head, coalesce(b.data, x'') FROM exchange e JOIN response r ON r.exchange_id = e.id LEFT JOIN blob b ON b.id = r.blob_id WHERE e.path = ?`, path).Scan(&received, &body)
		return sent, append(received, body...)
	}
	partial := 0
	for _, w := range []*witness{plain, hidden} {
		w.mu.Lock()
		if len(w.received) == 0 {
			t.Error("a target received nothing")
		}
		for path, got := range w.received {
			sent, _ := recorded(path)
			if !strings.HasPrefix(string(sent), got) {
				t.Errorf("%s: the target received %d bytes, %d are recorded", path, len(got), len(sent))
			}
			if len(sent) > len(got) {
				partial++
			}
		}
		w.mu.Unlock()
	}
	for path, got := range read {
		if _, received := recorded(path); !strings.HasPrefix(string(received), got) {
			t.Errorf("%s: the browser read %d bytes, %d are recorded", path, len(got), len(received))
		}
	}
	t.Logf("round %d: %d answers read, %d requests ahead of their target", round, len(read), partial)
	var open int
	if err := db.QueryRow("SELECT (SELECT count(*) FROM journal) + (SELECT count(*) FROM exchange WHERE outcome IS NULL AND unsent = '') + (SELECT count(*) FROM connection WHERE ended_at IS NULL)").Scan(&open); err != nil || open != 0 {
		t.Errorf("%d things are still open, %v", open, err)
	}
}

// Voight stops, or changes project, at once whatever is open, and says what
// became of it.
func TestStopWithEverythingOpen(t *testing.T) {
	d := start(t, t.TempDir())
	events := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 1 << 30 {
			if _, err := fmt.Fprintf(w, "data: %d\n\n", i); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(time.Millisecond):
			}
		}
	}))
	t.Cleanup(events.Close)
	listen := func() []net.Conn {
		var all []net.Conn
		for _, ask := range []string{
			"GET " + events.URL + "/events HTTP/1.1\r\nHost: a\r\n\r\n",
			"POST " + events.URL + "/upload HTTP/1.1\r\nHost: a\r\nContent-Length: 1000\r\n\r\nstart",
			"CONNECT " + events.Listener.Addr().String() + " HTTP/1.1\r\n\r\n",
			"",
		} {
			conn, err := net.Dial("tcp", d.proxyAddress())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { conn.Close() })
			io.WriteString(conn, ask)
			all = append(all, conn)
		}
		conn := all[0]
		if text, err := bufio.NewReader(conn).ReadString(':'); err != nil {
			t.Fatalf("got %q, %v", text, err)
		}
		return all
	}
	conns := listen()
	d.voight(0, "", "projects", "create", "other")
	for _, conn := range conns[:3] {
		conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		if _, err := io.Copy(io.Discard, conn); os.IsTimeout(err) {
			t.Error("a connection of the former project is still open")
		}
	}
	out, _ := d.voight(0, "", "search")
	contains(t, out, "no exchange matches")
	d.voight(0, "", "projects", "open", "default")
	out, _ = d.voight(0, "", "search")
	contains(t, out, "/events  200  text/event-stream", "ended by: cancelled", "/upload")

	listen()
	d.process.Process.Signal(syscall.SIGTERM)
	stopped := make(chan error, 1)
	go func() { stopped <- d.process.Wait() }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Errorf("got %v\n%s", err, d.log)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the daemon does not stop")
	}
	again := start(t, d.home)
	if strings.Contains(again.log.String(), "crash") {
		t.Errorf("something was not recorded:\n%s", again.log)
	}
}
