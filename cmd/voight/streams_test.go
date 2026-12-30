package main

import (
	"context"
	"crypto/tls"
	"database/sql"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// streamTarget answers in HTTP/2 with the path, slowly, and calls keep with what it
// receives.
func streamTarget(t *testing.T, keep func(path, part string)) string {
	t.Helper()
	borrowed := httptest.NewUnstartedServer(nil)
	borrowed.StartTLS()
	config := &tls.Config{Certificates: borrowed.TLS.Certificates, NextProtos: []string{"h2"}}
	borrowed.Close()
	listener, err := tls.Listen("tcp", "127.0.0.1:0", config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	answer := func(st *engine.Stream) {
		head, err := st.ReadHead()
		if err != nil {
			return
		}
		path := ""
		for _, f := range head.Fields {
			if f.Name == ":path" {
				path = f.Value
			}
		}
		keep(path, string(engine.List(head.Fields, nil, nil)))
		for buf := make([]byte, 4096); ; {
			n, err := st.Read(buf)
			keep(path, string(buf[:n]))
			if err == io.EOF {
				break
			}
			if err != nil {
				return
			}
		}
		st.WriteHead([]engine.Field{{Name: ":status", Value: "200"}}, false)
		for range 10 {
			io.WriteString(st, path)
			time.Sleep(time.Millisecond)
		}
		st.End(nil)
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				s := engine.NewSession(conn, engine.SessionOptions{})
				defer s.Close()
				for {
					st, err := s.Accept()
					if err != nil {
						return
					}
					go answer(st)
				}
			}()
		}
	}()
	return listener.Addr().String()
}

// throughHTTP2 opens a tunnel in the proxy, and HTTP/2 in it.
func throughHTTP2(proxy, target string) (*engine.Session, error) {
	conn, err := net.Dial("tcp", proxy)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\n\r\n", target)
	if _, err := io.ReadFull(conn, make([]byte, len("HTTP/1.1 200 Connection established\r\n\r\n"))); err != nil {
		conn.Close()
		return nil, err
	}
	secured := tls.Client(conn, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2", "http/1.1"}})
	if err := secured.Handshake(); err != nil {
		conn.Close()
		return nil, err
	}
	if got := secured.ConnectionState().NegotiatedProtocol; got != "h2" {
		conn.Close()
		return nil, fmt.Errorf("the protocol is %q", got)
	}
	return engine.NewSession(secured, engine.SessionOptions{Client: true}), nil
}

// As TestKillDuringTraffic, with several streams at once on each connection.
func TestKillDuringStreams(t *testing.T) {
	home := t.TempDir()
	for round := range 4 {
		killDuringStreams(t, home, round)
	}
}

func killDuringStreams(t *testing.T, home string, round int) {
	d := start(t, home)
	var mu sync.Mutex
	received, read := map[string]string{}, map[string]string{}
	keep := func(to map[string]string, path, part string) {
		mu.Lock()
		defer mu.Unlock()
		to[path] += part
	}
	target := streamTarget(t, func(path, part string) { keep(received, path, part) })
	d.client() // waits for the daemon
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var wg sync.WaitGroup
	for browser := range 4 {
		s, err := throughHTTP2(d.proxyAddress(), target)
		if err != nil {
			t.Fatal(err)
		}
		defer context.AfterFunc(ctx, func() { s.Close() })()
		for lane := range 6 {
			wg.Go(func() {
				for i := 0; ; i++ {
					path := fmt.Sprintf("/r%d-b%d-%d-%d", round, browser, lane, i)
					st, err := s.Open(ctx.Done(), engine.RequestFields("POST", "https", target, path, nil, nil), false)
					if err != nil {
						return
					}
					if _, err := io.WriteString(st, strings.Repeat("0123456789", rand.IntN(3000))); err != nil {
						return
					}
					st.End(nil)
					head, err := st.ReadHead()
					if err != nil {
						return
					}
					keep(read, path, string(engine.List(head.Fields, nil, nil)))
					for buf := make([]byte, 100); ; {
						n, err := st.Read(buf)
						keep(read, path, string(buf[:n]))
						if err == io.EOF {
							break
						}
						if err != nil {
							return
						}
					}
				}
			})
		}
	}
	requests := 10 + rand.IntN(150)
	waitFor(t, "the traffic", func() bool { mu.Lock(); defer mu.Unlock(); return len(received) >= requests && len(read) >= 5 })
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
	mu.Lock()
	defer mu.Unlock()
	if len(received) == 0 || len(read) == 0 {
		t.Error("nothing went through")
	}
	for path, got := range received {
		var sent string
		err := db.QueryRow(`SELECT b.data FROM exchange e JOIN request q ON q.exchange_id = e.id JOIN blob b ON b.id = q.listing_id
			WHERE e.path = ? AND e.protocol = 'h2'`, path).Scan(&sent)
		if err != nil || !strings.HasPrefix(sent, got) {
			t.Errorf("%s: the target received %d bytes, %d are recorded, %v", path, len(got), len(sent), err)
		}
	}
	for path, got := range read {
		var head, body string
		err := db.QueryRow("SELECT r.head, coalesce(b.data, x'') FROM exchange e JOIN response r ON r.exchange_id = e.id LEFT JOIN blob b ON b.id = r.blob_id WHERE e.path = ?", path).Scan(&head, &body)
		if err != nil || !strings.HasPrefix(head+body, got) {
			t.Errorf("%s: the browser read %q, %q is recorded, %v", path, got, head+body, err)
		}
	}
	var open int
	if err := db.QueryRow("SELECT (SELECT count(*) FROM journal) + (SELECT count(*) FROM exchange WHERE outcome IS NULL AND unsent = '') + (SELECT count(*) FROM connection WHERE ended_at IS NULL)").Scan(&open); err != nil || open != 0 {
		t.Errorf("%d things are still open, %v", open, err)
	}
	t.Logf("round %d: %d requests received, %d answers read", round, len(received), len(read))
}

// The commands do with an exchange of HTTP/2 what they do with another.
func TestCommandsInHTTP2(t *testing.T) {
	d := start(t, t.TempDir())
	target := streamTarget(t, func(string, string) {})
	d.voight(0, "", "configure", "--header", "")
	out, _ := d.voight(0, "", "send", "https://"+target+"/a?id=1", "--http2", "-H", "X-A: 1", "-d", "b=2")
	contains(t, out, "e1  POST https://"+target+"/a?id=1  200", "HTTP/2")
	out, notes := d.voight(0, "", "read", "e1", "--request", "--raw")
	if out != "HTTP/2\n:method: POST\n:scheme: https\n:authority: "+target+"\n:path: /a?id=1\nx-a: 1\ncontent-length: 3\n\nb=2" || !strings.Contains(notes, "HTTP/2") {
		t.Errorf("got\n%s\n%s", out, notes)
	}
	// What a read writes, a send takes.
	d.voight(0, out, "send", "--to", "https://"+target, "--http2", "--raw", "-")
	out, _ = d.voight(0, "", "replay", "e1", "--set", "query:id=2")
	contains(t, out, "/a?id=2  200", "HTTP/2  replays e1", "diff with e1")
	out, _ = d.voight(0, "", "search", "--protocol", "h2")
	contains(t, out, "e1", "e2", "e3")
	out, _ = d.voight(0, "", "replay", "e1", "--protocol", "http/1.1") // which the target does not speak
	if line, _, _ := strings.Cut(out, "\n"); !strings.HasPrefix(line, "e4  POST") || strings.Contains(line, "HTTP/2") {
		t.Errorf("got %s", out)
	}
	out, _ = d.voight(0, `{"target":{"scheme":"https","host":"127.0.0.1","port":`+target[strings.LastIndexByte(target, ':')+1:]+`},"connections":[{"id":"race","protocol":"h2","steps":[
		{"request":{"method":"POST","path":"/pay","body":{"text":"a=1"},"times":20,"hold":true}},{"release":true},{"read":{"responses":20}}]}]}`, "sequence", "-")
	contains(t, out, "and 19 more like it, to stream 39", "release of 20 requests, 200 bytes in one packet", "read 20 of 20 responses")
}

// A target that answers before the end of a request makes no race of it, and the
// answer says so.
func TestReleaseTooLate(t *testing.T) {
	d := start(t, t.TempDir())
	site := reflecting(t, "abcdefghijklmnop", true)
	out, _ := d.voight(0, `{"target":"`+site+`","connections":[{"id":"a","protocol":"h2","steps":[
		{"request":{"path":"/reflect?as=json","times":3,"hold":true}},{"release":true},{"read":{"responses":3}}]}]}`, "sequence", "-")
	contains(t, out, "release of 3 requests, 27 bytes in one packet, but 3 had their answer already")
}

// A page in HTTP/2 goes through the daemon as it does without it.
func TestBrowseInHTTP2(t *testing.T) {
	d := start(t, t.TempDir())
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.Proto, " ", r.URL) }))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	client := d.client()
	client.Transport.(*http.Transport).ForceAttemptHTTP2 = true
	if got := fetch(t, client, server.URL+"/x?y"); got != "HTTP/2.0 /x?y" {
		t.Errorf("got %q", got)
	}
	out, _ := d.voight(0, "", "read", "e1")
	contains(t, out, "GET "+server.URL+"/x?y  200", "HTTP/2", "TLS 1.3, h2", ":authority: ", "HTTP/2.0 /x?y")
	if n := strings.Count(out, "HTTP/1.1"); n > 0 {
		t.Errorf("it is shown as HTTP/1.1:\n%s", out)
	}
}
