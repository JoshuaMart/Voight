package service

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/tls"
	_ "embed"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"crypto/sha1"

	"github.com/JoshuaMart/voight/internal/proxy"
)

//go:embed testdata/page.html
var page string

// A site serves the page, and keeps what it receives.
type site struct {
	url    string
	key    string // to give to Chrome, to trust its certificate
	report chan []byte
	got    chan string

	mu       sync.Mutex
	requests []string
}

func newSite(t *testing.T, secure, http2 bool) *site {
	t.Helper()
	s := &site{report: make(chan []byte, 1), got: make(chan string, 10)}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.url = "http://" + listener.Addr().String()
	server := &http.Server{Handler: s, Protocols: new(http.Protocols), ErrorLog: log.New(io.Discard, "", 0)}
	server.Protocols.SetHTTP1(true)
	server.Protocols.SetHTTP2(http2)
	if secure {
		authority, err := proxy.NewAuthority()
		if err != nil {
			t.Fatal(err)
		}
		s.url, s.key = "https://"+listener.Addr().String(), authority.KeyHash()
		server.TLSConfig = &tls.Config{GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if h.ServerName == "" {
				return authority.Leaf("127.0.0.1")
			}
			return authority.Leaf(h.ServerName)
		}}
		go server.ServeTLS(listener, "", "")
	} else {
		go server.Serve(listener)
	}
	t.Cleanup(func() { server.Close() })
	return s
}

func (s *site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.keep(r, body)
	h := w.Header()
	name, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	switch name {
	case "":
		h.Set("Content-Type", "text/html")
		io.WriteString(w, page)
	case "style.css":
		h.Set("Content-Type", "text/css")
		io.WriteString(w, "body { color: rgb(1, 2, 3) }")
	case "script.js":
		h.Set("Content-Type", "text/javascript")
		io.WriteString(w, "window.loaded = 'yes'")
	case "form":
		r.Body = io.NopCloser(bytes.NewReader(body))
		h.Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintf(w, "%q %q", r.FormValue("text"), r.FormValue("b"))
	case "echo":
		fmt.Fprintf(w, "%s %s %s %q %q", r.Method, r.URL.RawQuery, r.URL.EscapedPath(), r.Header.Get("X-Own"), body)
	case "hash":
		fmt.Fprintf(w, "%d %x", len(body), sha256.Sum256(body))
	case "large":
		part := bytes.Repeat([]byte("0123456789abcdef"), 1<<12)
		h.Set("Content-Length", strconv.Itoa(320*len(part)))
		for range 320 {
			w.Write(part)
		}
	case "chunked":
		for i := range 20 {
			fmt.Fprintf(w, "part %d\n", i)
			http.NewResponseController(w).Flush()
		}
	case "gzip":
		h.Set("Content-Encoding", "gzip")
		z := gzip.NewWriter(w)
		io.WriteString(z, strings.Repeat("compressed ", 10_000))
		z.Close()
	case "status":
		status, _ := strconv.Atoi(rest)
		w.WriteHeader(status)
	case "range":
		http.ServeContent(w, r, "a.txt", time.Unix(1e9, 0), strings.NewReader(strings.Repeat("0123456789", 100)))
	case "redirect":
		switch n, _ := strconv.Atoi(rest); {
		case rest == "loop":
			http.Redirect(w, r, "/redirect/loop", http.StatusFound)
		case n == http.StatusTemporaryRedirect:
			http.Redirect(w, r, "/echo", n)
		case n > 0:
			http.Redirect(w, r, fmt.Sprintf("/redirect/%d", n-1), http.StatusFound)
		default:
			io.WriteString(w, "arrived")
		}
	case "cookie":
		http.SetCookie(w, &http.Cookie{Name: "seen", Value: "1", Path: "/"})
		http.SetCookie(w, &http.Cookie{Name: "hidden", Value: "2", Path: "/", HttpOnly: true})
	case "cookies":
		io.WriteString(w, r.Header.Get("Cookie"))
	case "cached":
		h.Set("Cache-Control", "max-age=1000")
		io.WriteString(w, "kept by the browser")
	case "validated":
		h.Set("ETag", `"one"`)
		if r.Header.Get("If-None-Match") == `"one"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		io.WriteString(w, "asked again")
	case "item":
		fmt.Fprintf(w, "item %s", rest)
	case "image":
		h.Set("Content-Type", "image/png")
		png.Encode(w, image.NewGray(image.Rect(0, 0, 7, 3)))
	case "cors":
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Headers", "X-Asks")
		fmt.Fprintf(w, "from another origin %q", body)
	case "cut", "half", "reset":
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		defer conn.Close()
		if name == "half" {
			io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nhalf")
		}
		if tcp, ok := conn.(*net.TCPConn); ok && name == "reset" {
			tcp.SetLinger(0)
		}
	case "endless":
		for r.Context().Err() == nil {
			io.WriteString(w, strings.Repeat("more ", 1000))
			http.NewResponseController(w).Flush()
			time.Sleep(time.Millisecond)
		}
	case "events":
		h.Set("Content-Type", "text/event-stream")
		for i := 1; ; i++ {
			fmt.Fprintf(w, "id: %d\ndata: event\n\n", i)
			http.NewResponseController(w).Flush()
			select {
			case <-s.got:
			case <-r.Context().Done():
				return
			}
		}
	case "got":
		s.got <- r.URL.RawQuery
	case "socket":
		s.socket(w, r)
	case "save":
		h.Set("Content-Disposition", `attachment; filename="saved.txt"`)
		io.WriteString(w, strings.Repeat("saved ", 100_000))
	case "report":
		s.report <- body
	case "beacon", "favicon.ico":
	default:
		http.NotFound(w, r)
	}
}

// keep notes a request, with what its headers say. Both runs must give the same.
func (s *site) keep(r *http.Request, body []byte) {
	if r.URL.Path == "/report" {
		body = nil
	}
	var headers []string
	for name, values := range r.Header {
		value := strings.Join(values, ", ")
		switch name {
		case "Sec-Websocket-Key":
			value = "random"
		case "Content-Type": // the boundary is random, and is in the body
			if kind, _, found := strings.Cut(value, "boundary="); found {
				value, body = kind, nil
			}
		}
		if name == "Content-Length" && r.URL.Path == "/report" {
			continue
		}
		headers = append(headers, name+": "+strings.ReplaceAll(value, r.Host, "HOST"))
	}
	slices.Sort(headers)
	name, _, _ := net.SplitHostPort(r.Host)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, fmt.Sprintf("%s %s %s %x\n  %s", r.Method, name, r.RequestURI, sha256.Sum256(body), strings.Join(headers, "\n  ")))
}

// received returns the requests of the page, sorted.
func (s *site) received() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var all []string
	for _, r := range s.requests {
		if !strings.Contains(r, " /favicon.ico ") {
			all = append(all, r)
		}
	}
	slices.Sort(all)
	return all
}

// socket sends back the frames that it receives, still compressed: they refer to
// the same words on the way back.
func (s *site) socket(w http.ResponseWriter, r *http.Request) {
	conn, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	accept := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	extension := ""
	if strings.Contains(r.Header.Get("Sec-WebSocket-Extensions"), "permessage-deflate") {
		extension = "Sec-WebSocket-Extensions: permessage-deflate\r\n"
	}
	fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n%s\r\n", base64.StdEncoding.EncodeToString(accept[:]), extension)
	for {
		head := make([]byte, 2)
		if _, err := io.ReadFull(buffered, head); err != nil {
			return
		}
		out := []byte{head[0], head[1] & 0x7f}
		size := int(out[1])
		if extra := map[int]int{126: 2, 127: 8}[size]; extra > 0 {
			length := make([]byte, extra)
			io.ReadFull(buffered, length)
			out, size = append(out, length...), 0
			for _, b := range length {
				size = size<<8 | int(b)
			}
		}
		payload := make([]byte, 4+size)
		if _, err := io.ReadFull(buffered, payload); err != nil {
			return
		}
		for i := range size {
			payload[4+i] ^= payload[i&3]
		}
		conn.Write(append(out, payload[4:]...))
		if head[0]&0x0f == 8 {
			return
		}
	}
}

// visit opens the page in Chrome, with a new profile, and returns its report and
// the file that it saved.
func visitWithChrome(t *testing.T, chrome string, s *site, flags ...string) (report map[string]jsontext.Value, saved string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	profile, downloads := t.TempDir(), t.TempDir()
	command := exec.CommandContext(ctx, chrome, append([]string{
		"--headless=new", "--user-data-dir=" + profile, "--no-first-run", "--no-default-browser-check", "--disable-gpu", "--no-sandbox",
		"--disable-background-networking", "--disable-component-update", "--disable-sync", "--disable-default-apps", "--disable-domain-reliability",
		"--disable-features=OptimizationHints,MediaRouter,Translate", "--password-store=basic", "--use-mock-keychain",
		// Without the proxy, no other machine can be reached.
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1, EXCLUDE localhost", "--remote-debugging-pipe",
	}, flags...)...)
	fromTest, toChrome, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	fromChrome, toTest, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	command.ExtraFiles = []*os.File{fromTest, toTest}
	var output bytes.Buffer
	command.Stderr = &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	fromTest.Close()
	toTest.Close()
	defer func() {
		cancel()
		command.Wait()
		toChrome.Close()
		fromChrome.Close()
	}()
	answers := bufio.NewReader(fromChrome)
	call := func(method string, parameters any) {
		t.Helper()
		content, _ := json.Marshal(map[string]any{"id": 1, "method": method, "params": parameters})
		toChrome.Write(append(content, 0))
		for {
			answer, err := answers.ReadBytes(0)
			if err != nil {
				t.Fatalf("%s: %v\n%s", method, err, &output)
			}
			if bytes.HasPrefix(answer, []byte(`{"id":1`)) {
				if bytes.Contains(answer, []byte(`"error"`)) {
					t.Fatalf("%s: %s", method, answer)
				}
				return
			}
		}
	}
	call("Browser.setDownloadBehavior", map[string]any{"behavior": "allow", "downloadPath": downloads})
	call("Target.createTarget", map[string]any{"url": s.url + "/"})
	go io.Copy(io.Discard, answers)
	select {
	case content := <-s.report:
		if err := json.Unmarshal(content, &report); err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatalf("the page gave no report\n%s\n%s", strings.Join(s.received(), "\n"), &output)
	}
	for deadline := time.Now().Add(20 * time.Second); saved == "" && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		content, _ := os.ReadFile(filepath.Join(downloads, "saved.txt"))
		saved = string(content)
	}
	return report, saved
}

// onlyHere is a service that reaches this machine alone: a browser calls its
// maker through the proxy that it is given.
type onlyHere struct {
	*Service
	mu    sync.Mutex
	other []string
}

func (o *onlyHere) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, _, _ := net.SplitHostPort(address)
	if host != "127.0.0.1" && host != "localhost" {
		o.mu.Lock()
		o.other = append(o.other, address)
		o.mu.Unlock()
		return nil, errors.New("this test only reaches this machine")
	}
	return o.Service.Dial(ctx, network, address)
}

// A real browser does the same through the proxy and without it, for its page and
// for the server. VOIGHT_CHROME is the path of Chrome: nothing is installed.
func TestChrome(t *testing.T) {
	chrome := os.Getenv("VOIGHT_CHROME")
	if chrome == "" {
		t.Skip("VOIGHT_CHROME is not set")
	}
	for name, how := range map[string]struct{ secure, http2 bool }{"http": {}, "https": {secure: true}, "https with HTTP/2": {secure: true, http2: true}} {
		t.Run(name, func(t *testing.T) {
			plain := newSite(t, how.secure, how.http2)
			direct, saved := visitWithChrome(t, chrome, plain, "--ignore-certificate-errors-spki-list="+plain.key)

			through := newSite(t, how.secure, how.http2)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			authority, err := proxy.NewAuthority()
			if err != nil {
				t.Fatal(err)
			}
			s, err := New(Options{Dir: t.TempDir(), Own: []netip.AddrPort{netip.MustParseAddrPort(listener.Addr().String())}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Open("test", MayCreate); err != nil {
				t.Fatal(err)
			}
			configure(t, s, ConfigureRequest{Allowed: &[]string{"127.0.0.1"}})
			backend := &onlyHere{Service: s}
			p := proxy.New(backend, authority)
			go p.Serve(listener)
			trusted := authority.KeyHash()
			if through.key != "" {
				trusted += "," + through.key // localhost is out of the scope
			}
			proxied, savedToo := visitWithChrome(t, chrome, through,
				"--proxy-server=http://"+listener.Addr().String(), "--proxy-bypass-list=<-loopback>", "--ignore-certificate-errors-spki-list="+trusted)

			port := func(s *site) string { return s.url[strings.LastIndexByte(s.url, ':')+1:] }
			for step, want := range direct {
				got := strings.ReplaceAll(string(proxied[step]), port(through), port(plain))
				if got != string(want) {
					t.Errorf("%s: got %.1000s\nwithout the proxy: %.1000s", step, got, want)
				}
				if strings.Contains(string(want), "failed: ") {
					t.Errorf("%s: %s", step, want)
				}
			}
			if len(direct) < 30 || saved != strings.Repeat("saved ", 100_000) || savedToo != saved {
				t.Errorf("%d steps, files of %d and %d bytes", len(direct), len(saved), len(savedToo))
			}
			a, b := plain.received(), through.received()
			if !how.secure {
				// A browser writes Proxy-Connection in its place, which is for the proxy.
				for i := range a {
					a[i] = strings.Replace(a[i], "  Connection: keep-alive\n", "", 1)
				}
			}
			for i := range max(len(a), len(b)) {
				if i >= len(a) || i >= len(b) || a[i] != strings.ReplaceAll(b[i], port(through), port(plain)) {
					t.Errorf("the server saw %d requests, %d without the proxy; the first that differs: got\n%s\nwant\n%s", len(b), len(a), slices.Concat(b, make([]string, i+1))[i], slices.Concat(a, make([]string, i+1))[i])
					break
				}
			}

			inScope := 0
			for _, r := range b {
				if strings.Contains(r, " 127.0.0.1 ") {
					inScope++
				}
			}
			result, err := s.Search(t.Context(), Owner, SearchRequest{Host: "127.0.0.1", Limit: 1000})
			if err != nil {
				t.Fatal(err)
			}
			recorded := 0
			for _, e := range result.Exchanges {
				if e.Path != "/favicon.ico" && e.NotSent == "" {
					recorded++
				}
			}
			inHTTP2 := 0
			for _, e := range result.Exchanges {
				if e.Protocol == "h2" {
					inHTTP2++
				} else if how.http2 && e.Path != "/socket" && e.Path != "/status/403" {
					t.Errorf("not in HTTP/2: %+v", e)
				}
			}
			// Chrome opens a connection in HTTP/1.1 for a WebSocket: one is refused with a
			// 403.
			if how.http2 != (inHTTP2 > 0) {
				t.Errorf("%d of %d exchanges are in HTTP/2", inHTTP2, len(result.Exchanges))
			}
			if recorded != inScope {
				t.Errorf("%d exchanges are recorded, the server saw %d", recorded, inScope)
			}
			if got := search(t, s, SearchRequest{Host: "localhost"}); got != "" {
				t.Errorf("out of the scope and recorded: %s", got)
			}
			if got := search(t, s, SearchRequest{Text: "the same words the same words"}); got == "" {
				t.Error("the messages of the WebSocket are not found")
			}
			found, _ := s.Search(t.Context(), Owner, SearchRequest{Path: "/events"})
			if len(found.Exchanges) != 1 {
				t.Errorf("got %+v", found.Exchanges)
			}
			state := status(t, s)
			if len(state.Ignored) == 0 || state.Ignored[0].Host != "localhost" && len(backend.other) == 0 {
				t.Errorf("got %+v", state.Ignored)
			}
			t.Logf("%d steps, %d requests, %d recorded, %d in HTTP/2; other hosts asked by Chrome and refused: %d", len(direct), len(b), recorded, inHTTP2, len(backend.other))
			for _, problem := range state.Problems {
				t.Logf("problem: %+v", problem)
			}
			stopped := time.Now()
			if err := s.Stop(); err != nil {
				t.Error(err)
			}
			p.Close(errors.New("the end"))
			t.Logf("stopped in %v", time.Since(stopped))
		})
	}
}
