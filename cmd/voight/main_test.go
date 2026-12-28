package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/internal/daemon"
)

// The test binary is voight itself when asked, so that a real process can be
// killed.
func TestMain(m *testing.M) {
	if os.Getenv("VOIGHT_TEST_RUN") != "" {
		main()
	}
	os.Unsetenv("VOIGHT_AGENT") // the calls are those of the owner unless a test says otherwise
	os.Exit(m.Run())
}

// A daemon is a voight serve process with its own folder.
type daemonProcess struct {
	t       *testing.T
	home    string
	process *exec.Cmd
	log     *lockedBuffer
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func start(t *testing.T, home string, args ...string) *daemonProcess {
	t.Helper()
	d := &daemonProcess{t: t, home: home, log: &lockedBuffer{}}
	d.process = exec.Command(os.Args[0], append([]string{"serve", "--listen", "127.0.0.1:0", "--proxy", "127.0.0.1:0"}, args...)...)
	// With the race detector, a process takes a second more to end unless told otherwise.
	d.process.Env = append(os.Environ(), "VOIGHT_TEST_RUN=1", "VOIGHT_HOME="+home, "GORACE=atexit_sleep_ms=0 "+os.Getenv("GORACE"))
	d.process.Stderr = d.log
	if err := d.process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		d.process.Process.Kill()
		d.process.Wait()
		for _, trouble := range []string{"DATA RACE", "panic"} {
			if strings.Contains(d.log.String(), trouble) {
				t.Errorf("the daemon had a problem:\n%s", d.log)
			}
		}
	})
	waitFor(t, "the daemon", func() bool { return strings.Contains(d.log.String(), "Ctrl-C stops Voight") }) // the last line
	return d
}

// waitRecorded waits until bytes received by a running sequence are on the disk.
func (d *daemonProcess) waitRecorded(text string) {
	d.t.Helper()
	db, err := sql.Open("sqlite", "file://"+filepath.Join(d.home, "projects", "default.db")+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		d.t.Fatal(err)
	}
	defer db.Close()
	waitFor(d.t, "the record of "+text, func() bool {
		var found int
		err := db.QueryRow("SELECT count(*) FROM journal WHERE instr(data, CAST(? AS BLOB)) > 0", text).Scan(&found)
		return err == nil && found > 0
	})
}

func waitFor(t *testing.T, what string, ready func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ready(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s is still awaited", what)
		}
	}
}

// voight runs a command and returns what it prints.
func (d *daemonProcess) voight(want int, input string, args ...string) (stdout, stderr string) {
	d.t.Helper()
	d.t.Setenv("VOIGHT_HOME", d.home)
	var out, failure bytes.Buffer
	c := &cli{stdin: strings.NewReader(input), stdout: &out, stderr: &failure}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute) // for a daemon that should have refused to start
	defer cancel()
	if code := c.run(ctx, args); code != want {
		d.t.Fatalf("voight %s: exit code %d, want %d\n%s%s", strings.Join(args, " "), code, want, &out, &failure)
	}
	return out.String(), failure.String()
}

func (d *daemonProcess) stop(how ...os.Signal) {
	d.t.Helper()
	d.process.Process.Signal(append(how, syscall.SIGTERM)[0])
	if err := d.process.Wait(); err != nil {
		d.t.Errorf("the daemon stopped with %v\n%s", err, d.log)
	}
}

// lab answers each read of a connection with the next answer, then stays silent.
func lab(t *testing.T, answers ...string) (url string, received func() string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	log := &lockedBuffer{}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				buf := make([]byte, 1<<16)
				for i := 0; ; i++ {
					n, err := conn.Read(buf)
					log.Write(buf[:n])
					if err != nil {
						return
					}
					if i < len(answers) {
						io.WriteString(conn, answers[i])
					}
				}
			}()
		}
	}()
	return "http://" + listener.Addr().String(), log.String
}

const found = "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: 11\r\n\r\nthe needle!"

func contains(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("%q is not in\n%s", part, text)
		}
	}
}

func TestCommands(t *testing.T) {
	d := start(t, t.TempDir(), "--project", "acme", "--exclude", "cdn.test")
	url, received := lab(t, found)

	out, _ := d.voight(0, "", "send", url+"/a?b=1", "-H", "X: y")
	contains(t, out, "e1  GET "+url+"/a?b=1  200  text/plain  11 B", "the needle!")
	contains(t, received(), "GET /a?b=1 HTTP/1.1\r\n", "\r\nX: y\r\n")
	out, _ = d.voight(0, "GET /raw HTTP/1.1\nHost: \xff\n\n", "send", "--to", url, "--raw", "-")
	contains(t, out, "bare-lf at offset 17")
	contains(t, received(), "GET /raw HTTP/1.1\nHost: \xff\n\n")

	// What is sent is found.
	out, _ = d.voight(0, "", "search", "NEEDLE", "--host", "127.0.0.1", "--limit", "1")
	contains(t, out, "e2  GET", "more: add --before e2")
	out, _ = d.voight(0, "", "search", "--path", "/a", "--status", "2xx,404", "--json")
	var result struct {
		Exchanges []struct{ ID string }
	}
	if err := json.Unmarshal([]byte(out), &result, json.MatchCaseInsensitiveNames(true)); err != nil || len(result.Exchanges) != 1 || result.Exchanges[0].ID != "e1" {
		t.Errorf("got %s, %v", out, err)
	}

	// Out of the scope, nothing leaves, and the refusal is recorded.
	_, refusal := d.voight(1, "", "send", "http://cdn.test/x")
	contains(t, refusal, `not sent: host "cdn.test" is outside the scope`, "recorded as e3")
	out, _ = d.voight(0, "", "search", "--not-sent")
	contains(t, out, "e3  GET http://cdn.test/x  not sent")
	d.voight(0, "", "configure", "--exclude", "")
	out, _ = d.voight(0, "", "configure", "--history")
	contains(t, out, "project: acme", "excluded hosts: none", `"cdn.test"`, "by owner")

	out, _ = d.voight(0, "", "read", "e1", "--request", "--raw")
	if !strings.HasPrefix(out, "GET /a?b=1 HTTP/1.1\r\nHost: ") || !strings.HasSuffix(out, "\r\nX: y\r\n\r\n") {
		t.Errorf("got %q", out)
	}
	out, _ = d.voight(0, "", "read", "--grep", "needle", "e1")
	contains(t, out, "found 1 times", "response body at offset 4")
	saved := filepath.Join(t.TempDir(), "body")
	out, _ = d.voight(0, "", "read", "e1", "--body", "--out", saved)
	contains(t, out, "bytes written to "+saved)
	content, err := os.ReadFile(saved)
	if info, _ := os.Stat(saved); err != nil || !strings.Contains(string(content), "needle") || info.Mode().Perm() != 0o600 {
		t.Errorf("got %q, %v", content, err)
	}
	d.voight(1, "", "read", "e1", "--body", "--out", saved) // it exists
	d.voight(2, "", "read", "e1", "--out", saved)
	d.voight(2, "", "read", "e1", "--body", "--from", "2", "--out", saved)
	if out, _ = d.voight(0, "", "read", "e1", "--body", "--out", "-"); out != string(content) {
		t.Errorf("got %q", out)
	}
	d.voight(0, "", "note", "e1", "--tag", "x,y", "--", "--odd text")
	out, _ = d.voight(0, "", "read", "e1")
	contains(t, out, "[x, y]", "--odd text")

	sequence := fmt.Sprintf(`{"target":{"scheme":"http","host":"127.0.0.1","port":%s},"connections":[
		{"id":"attack","steps":[{"send":{"text":"GET /s HTTP/1.1\r\nHost: a\r\n\r\n","split":[3],"gap_ms":1}},{"read":{"responses":1}},{"signal":"go"}]},
		{"id":"victim","steps":[{"wait":"go"},{"send":{"text":"GET /v HTTP/1.1\r\nHost: a\r\n\r\n"}},{"read":{"responses":1,"timeout_ms":5000}}]}]}`, url[strings.LastIndexByte(url, ':')+1:])
	out, _ = d.voight(0, sequence, "sequence", "-")
	contains(t, out, "s4  "+url+"  complete", "connection victim", "in 2 writes", "read 1 of 1 responses", "/s  200", "/v  200")
	again, _ := d.voight(0, "", "read", "s4")
	contains(t, again, "connection victim", "/v  200")
	out, _ = d.voight(0, "", "sequences")
	contains(t, out, "s4  ", "2 connections  2 exchanges: 2 x 200  by owner")
	out, _ = d.voight(0, "", "sitemap")
	contains(t, out, "4 routes, 4 not replayed", "e1  GET "+url+"/a", "not tried: query b")

	out, _ = d.voight(0, "", "rebuild")
	contains(t, out, "0 exchanges changed")
	copied := filepath.Join(t.TempDir(), "copy.db")
	d.voight(0, "", "projects", "export", copied)
	d.voight(1, "", "projects", "export", copied)
	d.voight(0, "", "projects", "create", "second")
	out, _ = d.voight(0, "", "search")
	contains(t, out, "no exchange matches")
	out, _ = d.voight(0, "", "projects")
	contains(t, out, "acme  ", "second  open")
	d.voight(0, "", "projects", "create", "third")
	out, _ = d.voight(0, "", "projects", "delete", "second")
	contains(t, out, "deleted the project second, ", "second.db")
	d.voight(0, "", "projects", "create", "second")

	for _, args := range [][]string{
		{"nothing"}, {"send", "a", "b"}, {"read"}, {"read", "--nothing"}, {"send", url, "-H", "no colon"}, {"send", "--to", "a:80", "--raw", "-"},
		{"projects", "open"}, {"projects", "remove", "a"}, {"read", "e1", "--raw", "--head"},
	} {
		if _, failure := d.voight(2, "", args...); strings.TrimSpace(failure) == "" {
			t.Errorf("voight %v does not say what is wrong", args)
		}
	}
	_, failure := d.voight(2, "", "read", "e1", "--response", "--body", "--raw")
	contains(t, failure, "leave out --body")
	d.voight(1, `{"targt":{}}`, "sequence", "-")
	out, _ = d.voight(0, "", "help")
	contains(t, out, "voight serve")
	d.voight(0, "", "search", "--help")

	// The last project is opened again.
	d.stop()
	if _, err := os.Stat(filepath.Join(d.home, "daemon.json")); err == nil {
		t.Error("the daemon left its address behind")
	}
	_, failure = d.voight(1, "", "search")
	contains(t, failure, "not running")
	d = start(t, d.home)
	contains(t, d.log.String(), "Project     second")
	if token, _ := os.ReadFile(filepath.Join(d.home, "token")); strings.Contains(d.log.String(), strings.TrimSpace(string(token))) {
		t.Error("the token is in the log")
	}
}

func TestSecondDaemon(t *testing.T) {
	d := start(t, t.TempDir())
	_, failure := d.voight(1, "", "serve", "--listen", "127.0.0.1:0")
	contains(t, failure, "already runs", fmt.Sprintf("process %d", d.process.Process.Pid))
	d.voight(0, "", "search") // the first one still answers

	// One that is stopped meanwhile says so too, and not that it was interrupted.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var stopped bytes.Buffer
	if code := (&cli{stderr: &stopped}).run(ctx, []string{"serve", "--listen", "127.0.0.1:0", "--proxy", "off"}); code != 1 || !strings.Contains(stopped.String(), "already runs") {
		t.Errorf("got %d, %s", code, &stopped)
	}

	other := &daemonProcess{t: t, home: t.TempDir()}
	_, failure = other.voight(1, "", "serve", "--listen", "0.0.0.0:0")
	contains(t, failure, "reachable from other machines")
}

func TestPrivateFiles(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	d := start(t, home)
	d.voight(1, "", "send", "http://127.0.0.1:1/")
	err := filepath.WalkDir(home, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err == nil && info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has mode %v", path, info.Mode())
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
}

// Ctrl-C is a clean stop: it cancels what runs, records it, and leaves one whole file.
func TestStopDuringSequence(t *testing.T) {
	d := start(t, t.TempDir())
	url, _ := lab(t, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nhalf")
	answer := make(chan string, 1)
	go func() {
		defer close(answer)
		out, _ := d.voight(0, "", "send", url+"/slow", "--timeout", "1m")
		answer <- out
	}()
	d.waitRecorded("half")
	d.stop(os.Interrupt)
	contains(t, <-answer, "/slow  200", "ended by: cancelled")
	if left, _ := filepath.Glob(filepath.Join(d.home, "projects", "*")); len(left) != 1 {
		t.Errorf("the project is made of %v", left)
	}
	d = start(t, d.home)
	if strings.Contains(d.log.String(), "interrupted") {
		t.Errorf("a clean stop is taken for a crash:\n%s", d.log)
	}
	out, _ := d.voight(0, "", "search", "half")
	contains(t, out, "/slow  200", "ended by: cancelled")
}

// Killed in the middle of a sequence, Voight has recorded what was sent, what
// came back, and what may have left.
func TestKill(t *testing.T) {
	d := start(t, t.TempDir())
	url, received := lab(t, found, "HTTP/1.1 500 Oops\r\nContent-Length: 100\r\n\r\nhalf")
	d.voight(0, "", "send", url+"/before")
	port := url[strings.LastIndexByte(url, ':')+1:]
	request := func(path string) string { return "GET " + path + " HTTP/1.1\r\nHost: a\r\n\r\n" }
	text := fmt.Sprintf(`{"target":{"scheme":"http","host":"127.0.0.1","port":%s},"timeout_ms":60000,"connections":[{"id":"main","steps":[
		{"send":{"text":%q}},{"read":{"responses":1}},{"send":{"text":%q}},{"read":{"responses":1}},{"send":{"text":%q}}]}]}`,
		port, request("/first"), request("/second"), request("/third"))
	// The command loses its daemon.
	lost := make(chan struct{})
	go func() {
		defer close(lost)
		d.voight(1, text, "sequence", "-")
	}()
	d.waitRecorded("half")
	d.process.Process.Kill()
	d.process.Wait()
	<-lost

	// Another program may have the port now: no command speaks to it.
	_, failure := d.voight(1, "", "search")
	contains(t, failure, "not running")

	d = start(t, d.home)
	waitFor(t, "the recovery", func() bool { return strings.Contains(d.log.String(), "a crash interrupted: 1\n") })
	out, _ := d.voight(0, "", "search")
	contains(t, out, "e1  GET "+url+"/before  200", "e2  GET "+url+"/first  200", "e3  GET "+url+"/second  500", "e4  GET "+url+"/third  no response", "ended by: interrupted")
	out, _ = d.voight(0, "", "read", "e2", "--raw")
	if out != found {
		t.Errorf("got %q", out)
	}
	out, _ = d.voight(0, "", "read", "e3", "--raw")
	if !strings.HasSuffix(out, "\r\n\r\nhalf") {
		t.Errorf("got %q", out)
	}
	out, _ = d.voight(0, "", "read", "s2")
	contains(t, out, "interrupted", "send 32 of 32 bytes in 1 writes  complete", "send an unknown number of 32 bytes in 0 writes  interrupted")
	if strings.Contains(received(), "/third") {
		t.Error("the third request left")
	}
}

// Certificates that the standard library refuses by default.
func TestOddCertificates(t *testing.T) {
	d := start(t, t.TempDir())
	t.Setenv("GODEBUG", "rsa1024min=0,tlssha1=1") // for the server below only
	for name, test := range map[string]struct {
		bits     int
		negative bool
	}{"negative serial": {2048, true}, "short key": {768, false}} {
		key, err := rsa.GenerateKey(rand.Reader, test.bits)
		if err != nil {
			t.Fatal(err)
		}
		template := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
		der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		if test.negative {
			der[bytes.Index(der, []byte("\x02\x01\x01"))+2] = 0xff
		}
		listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
			Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MaxVersion: tls.VersionTLS12,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				go func() {
					defer conn.Close()
					if _, err := conn.Read(make([]byte, 1000)); err == nil {
						io.WriteString(conn, found)
						io.Copy(io.Discard, conn)
					}
				}()
			}
		}()
		t.Run(name, func(t *testing.T) {
			d.t = t
			out, _ := d.voight(0, "", "send", "https://"+listener.Addr().String()+"/")
			contains(t, out, "200  text/plain")
		})
		d.t = t
	}
}

// What an answer does not show, it says how to read, and the command it gives
// works.
func TestReadOn(t *testing.T) {
	d := start(t, t.TempDir())
	early := "HTTP/1.1 103 Early Hints\r\nLink: </" + strings.Repeat("b", 300) + "hint-end>\r\n\r\n"
	smuggled := "HTTP/1.1 200 OK\r\nContent-Length: 1006\r\n\r\n" + strings.Repeat("A", 1000) + "NEEDLE"
	url, _ := lab(t, early+found+smuggled)
	out, _ := d.voight(0, "", "send", url+"/")
	contains(t, out, "leftover, after the last response asked for, 1047 bytes:", "read on with: read e1 --leftover --from 160")
	out, _ = d.voight(0, "", "read", "e1", "--leftover", "--from", "160")
	contains(t, out, "NEEDLE")
	out, _ = d.voight(0, "", "read", "e1", "--leftover", "--raw")
	if out != smuggled {
		t.Errorf("got %q", out)
	}
	out, _ = d.voight(0, "", "read", "e1")
	contains(t, out, "heads of 1 interim responses", "read e1 --interim --from 160", "read e1 --leftover --from 160")
	out, _ = d.voight(0, "", "read", "e1", "--interim", "--from", "160")
	contains(t, out, "hint-end")
	out, _ = d.voight(0, "", "read", "e1", "--grep", "AA")
	contains(t, out, "leftover at offset 41", "cut: 480 places left, read on with: read e1 --grep AA --from 20")
	out, _ = d.voight(0, "", "read", "e1", "--grep", "AA", "--from", "20")
	contains(t, out, "found 500 times", " more with the same text around:")
	out, _ = d.voight(0, "", "search", "needle", "--in", "response")
	contains(t, out, "e1  GET ")
	d.voight(2, "", "read", "e1", "--leftover", "--head")
}

// The history of the settings says when it is cut, and the call it gives reads
// the rest.
func TestHistoryIsCut(t *testing.T) {
	d := start(t, t.TempDir())
	for i := range 53 {
		d.voight(0, "", "configure", "--rate", fmt.Sprint(i+1))
	}
	out, _ := d.voight(0, "", "configure", "--history")
	contains(t, out, "rate = 53  by owner", "rate = 4  by owner", "cut: 3 older changes left, read on with: configure --history --before 4\n")
	if strings.Contains(out, "rate = 3  ") {
		t.Errorf("got\n%s", out)
	}
	out, _ = d.voight(0, "", "configure", "--history", "--before", "4")
	contains(t, out, "rate = 3  by owner", "rate = 1  by owner")
	if strings.Contains(out, "cut:") || strings.Contains(out, "rate = 4  ") {
		t.Errorf("got\n%s", out)
	}
	d.voight(1, "", "configure", "--before", "4")
}

func TestExportHAR(t *testing.T) {
	d := start(t, t.TempDir())
	url, _ := lab(t, found)
	d.voight(0, "", "send", url+"/a")
	d.voight(0, "", "send", url+"/b")
	path := filepath.Join(t.TempDir(), "b.har")
	out, _ := d.voight(0, "", "projects", "export", path, "needle", "--har", "--path", "/b")
	contains(t, out, "1 exchanges exported to "+path)
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	contains(t, string(content), url+"/b", "the needle!")
	_, failure := d.voight(1, "", "projects", "export", path, "--har")
	contains(t, failure, "already exists")
	d.voight(2, "", "projects", "--har")
	d.voight(2, "", "projects", "export", path+"2", "--path", "/b")
	d.voight(2, "", "projects", "export", path+"2", "needle")
}

// The page that opens the interface has the token, and only the owner can read it. The
// command line of the browser, which every program of the machine sees, has its path only.
func TestInterface(t *testing.T) {
	bin, home := t.TempDir(), t.TempDir()
	opened := filepath.Join(bin, "opened")
	opener := func(code int) {
		t.Helper()
		for _, name := range []string{"open", "xdg-open"} {
			if err := os.WriteFile(filepath.Join(bin, name), fmt.Appendf(nil, "#!/bin/sh\necho \"$@\" > '%s'\nexit %d\n", opened, code), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	opener(0)
	t.Setenv("PATH", bin)
	_, failure := (&daemonProcess{t: t, home: home}).voight(1, "", "ui")
	contains(t, failure, "not running")
	if _, err := os.Stat(opened); err == nil {
		t.Error("a page without a daemon")
	}

	d := start(t, home)
	d.voight(0, "", "ui")
	path := filepath.Join(home, "ui.html")
	if given, err := os.ReadFile(opened); string(given) != path+"\n" {
		t.Errorf("the browser gets %q, %v", given, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("got %v, %v", info, err)
	}
	page, _ := os.ReadFile(path)
	address, token, err := daemon.Home(home).Find("")
	if want := `"http://` + address + `/#token=` + token + `"`; err != nil || !strings.Contains(strings.ReplaceAll(string(page), `\/`, "/"), want) {
		t.Errorf("got %s, %v", page, err)
	}
	opener(3)
	_, failure = d.voight(1, "", "ui")
	contains(t, failure, "open "+path+" in your browser yourself")
}

// Ctrl-C on a command cancels what it sent, and says where the rest is.
func TestInterruptedCommand(t *testing.T) {
	d := start(t, t.TempDir())
	url, _ := lab(t, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nhalf")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	t.Setenv("VOIGHT_HOME", d.home)
	var out, failure bytes.Buffer
	code := make(chan int, 1)
	go func() {
		code <- (&cli{stdout: &out, stderr: &failure}).run(ctx, []string{"send", url + "/slow", "--timeout", "1m"})
	}()
	d.waitRecorded("half")
	cancel()
	if got := <-code; got != 1 || !strings.Contains(failure.String(), "interrupted: what was sent is in the history") {
		t.Errorf("got %d\n%s%s", got, &out, &failure)
	}
	waitFor(t, "the end of the sequence", func() bool {
		found, _ := d.voight(0, "", "search", "half")
		return strings.Contains(found, "/slow  200") && strings.Contains(found, "ended by: cancelled")
	})
}

// The project of a newer Voight is refused, by a daemon that runs, which keeps its own,
// and by one that starts.
func TestNewerProject(t *testing.T) {
	d := start(t, t.TempDir())
	d.voight(1, "", "send", "http://127.0.0.1:1/mine")
	newer, err := sql.Open("sqlite", filepath.Join(d.home, "projects", "newer.db"))
	if err != nil {
		t.Fatal(err)
	}
	// What makes a file one of Voight is in the first project.
	var id int
	mine, err := sql.Open("sqlite", "file://"+filepath.Join(d.home, "projects", "default.db")+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer mine.Close()
	if err := mine.QueryRow("PRAGMA application_id").Scan(&id); err != nil {
		t.Fatal(err)
	}
	_, err = newer.Exec(fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = 9999", id))
	if err := errors.Join(err, newer.Close()); err != nil {
		t.Fatal(err)
	}

	_, failure := d.voight(1, "", "projects", "open", "newer")
	contains(t, failure, "made by a newer version of Voight", "update Voight")
	out, _ := d.voight(0, "", "search")
	contains(t, out, "/mine")
	d.stop()
	_, failure = d.voight(1, "", "serve", "--listen", "127.0.0.1:0", "--proxy", "off", "--project", "newer")
	contains(t, failure, "newer.db", "update Voight")
	contains(t, start(t, d.home).log.String(), "Project     default")
}

// The page for the owner has every command, and none that is gone.
func TestCommandsAreInTheGuide(t *testing.T) {
	guide, err := os.ReadFile("../../docs/utiliser.md")
	if err != nil {
		t.Fatal(err)
	}
	names := func(text, pattern string) []string {
		var all []string
		for _, found := range regexp.MustCompile(pattern).FindAllStringSubmatch(text, -1) {
			all = append(all, found[1])
		}
		slices.Sort(all)
		return slices.Compact(all)
	}
	real := names(usage, `(?m)^  voight ([a-z]+)`)
	if got := names(string(guide), "(?m)^\\| `voight ([a-z]+)"); len(real) < 10 || !slices.Equal(got, real) {
		t.Errorf("the guide has  %v\nthe program has %v", got, real)
	}
}
