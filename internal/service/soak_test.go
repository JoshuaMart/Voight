package service

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/proxy"
)

// A measure is what the process holds once all is quiet.
type measure struct {
	goroutines, files int
	heap              uint64
}

func quiet(t *testing.T, s *Service) measure {
	t.Helper()
	var m measure
	// A system may lose the reset of a client that vanishes. The probes of TCP find
	// it out, after 15 seconds of silence.
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		s.project.traffic.mu.Lock()
		open := len(s.project.traffic.routes)
		s.project.traffic.mu.Unlock()
		if open == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d connections stay open", open)
		}
	}
	time.Sleep(500 * time.Millisecond) // the last goroutines end
	runtime.GC()
	runtime.GC()
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	m.heap, m.goroutines = memory.HeapAlloc, runtime.NumGoroutine()
	files, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	m.files = len(files)
	return m
}

// Minutes of traffic of all kinds leave nothing behind. VOIGHT_SOAK is how long,
// such as 3m.
func TestSoak(t *testing.T) {
	duration, err := time.ParseDuration(os.Getenv("VOIGHT_SOAK"))
	if err != nil {
		t.Skip("VOIGHT_SOAK is not set")
	}
	s, address := withProxy(t)
	configure(t, s, ConfigureRequest{Allowed: &[]string{"127.0.0.1"}, AddRules: []proxy.Rule{
		{On: "request", Part: "header", Action: "add", Name: "X-Rule", With: "1"},
		{On: "response", Part: "body", Action: "replace", Find: "0123", With: "3210", If: proxy.When{Path: "/ruled"}},
	}})
	plain, secured, modern := newSite(t, false, false), newSite(t, true, false), newSite(t, true, true)
	port := func(s *site) string { return s.url[strings.LastIndexByte(s.url, ':')+1:] }

	var requests, failures atomic.Int64
	one := func() {
		conn, err := net.Dial("tcp", address)
		if err != nil {
			failures.Add(1)
			time.Sleep(100 * time.Millisecond)
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(30 * time.Second))
		if rand.IntN(3) == 0 { // a browser that vanishes
			defer conn.(*net.TCPConn).SetLinger(0)
		}
		site, prefix, host := plain, plain.url, "127.0.0.1"
		if rand.IntN(10) == 0 {
			host = "localhost" // out of the scope
			prefix = strings.Replace(prefix, "127.0.0.1", host, 1)
		}
		if rand.IntN(2) == 0 {
			site, prefix = secured, ""
			fmt.Fprintf(conn, "CONNECT %s:%s HTTP/1.1\r\n\r\n", host, port(site))
			if rand.IntN(20) == 0 {
				return // opened in advance for nothing
			}
			if _, err := io.ReadFull(conn, make([]byte, len("HTTP/1.1 200 Connection established\r\n\r\n"))); err != nil {
				failures.Add(1)
				return
			}
			conn = tls.Client(conn, &tls.Config{InsecureSkipVerify: true})
		}
		r := bufio.NewReader(conn)
		for range 1 + rand.IntN(30) {
			requests.Add(1)
			body := strings.Repeat("0123456789", rand.IntN(5000))
			path := []string{"/chunked", "/gzip", "/hash", "/hash", "/echo/ruled", "/status/404", "/item/1"}[rand.IntN(7)]
			switch rand.IntN(60) {
			case 0: // a download given up
				fmt.Fprintf(conn, "GET %s/large HTTP/1.1\r\nHost: a\r\n\r\n", prefix)
				io.CopyN(io.Discard, r, 1<<20)
				return
			case 1:
				fmt.Fprintf(conn, "GET %s/endless HTTP/1.1\r\nHost: a\r\n\r\n", prefix)
				io.CopyN(io.Discard, r, 100_000)
				return
			case 2: // an upload given up
				fmt.Fprintf(conn, "POST %s/hash HTTP/1.1\r\nHost: a\r\nContent-Length: 100000\r\n\r\n%s", prefix, body)
				return
			case 3:
				if prefix != "" {
					continue // a browser opens a tunnel for it
				}
				fmt.Fprintf(conn, "GET /socket HTTP/1.1\r\nHost: a\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
				for range 20 {
					conn.Write([]byte("\x81\x85\x00\x00\x00\x00hello"))
				}
				io.CopyN(io.Discard, r, 200)
				return
			}
			fmt.Fprintf(conn, "POST %s%s HTTP/1.1\r\nHost: a\r\nContent-Length: %d\r\n\r\n%s", prefix, path, len(body), body)
			if err := skipResponse(r); err != nil {
				t.Errorf("%s: %v", path, err)
				failures.Add(1)
				return
			}
		}
	}
	// several uses HTTP/2, with several streams at once.
	several := func() {
		conn, err := net.Dial("tcp", address)
		if err != nil {
			failures.Add(1)
			time.Sleep(100 * time.Millisecond)
			return
		}
		defer conn.Close()
		if rand.IntN(3) == 0 {
			defer conn.(*net.TCPConn).SetLinger(0)
		}
		fmt.Fprintf(conn, "CONNECT 127.0.0.1:%s HTTP/1.1\r\n\r\n", port(modern))
		if _, err := io.ReadFull(conn, make([]byte, len("HTTP/1.1 200 Connection established\r\n\r\n"))); err != nil {
			failures.Add(1)
			return
		}
		session := engine.NewSession(tls.Client(conn, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2"}}), engine.SessionOptions{Client: true})
		defer session.Close()
		var streams sync.WaitGroup
		defer streams.Wait()
		for range 1 + rand.IntN(30) {
			body := strings.Repeat("0123456789", rand.IntN(5000))
			path := []string{"/chunked", "/gzip", "/hash", "/hash", "/echo/ruled", "/status/404", "/item/1"}[rand.IntN(7)]
			end := rand.IntN(40)
			switch end {
			case 0:
				path = "/large"
			case 1:
				path = "/endless"
			}
			requests.Add(1)
			st, err := session.Open(nil, engine.RequestFields("POST", "https", "a", path, nil, nil), false)
			if err != nil {
				t.Errorf("%s: %v", path, err)
				failures.Add(1)
				return
			}
			st.SetReadDeadline(time.Now().Add(30 * time.Second))
			streams.Go(func() {
				io.WriteString(st, body)
				if end == 2 { // an upload given up
					st.Reset(8)
					return
				}
				st.End(nil)
				_, err := st.ReadHead()
				if end < 2 {
					io.CopyN(io.Discard, st, 100_000)
					st.Reset(8)
					return
				}
				if err == nil {
					_, err = io.Copy(io.Discard, st)
				}
				if err != nil {
					t.Errorf("%s: %v", path, err)
					failures.Add(1)
				}
			})
		}
	}
	const parts = 6
	var all []measure
	for part := range parts {
		ctx, cancel := context.WithTimeout(t.Context(), duration/parts)
		var wg sync.WaitGroup
		for range 32 {
			wg.Go(func() {
				for ctx.Err() == nil {
					if rand.IntN(3) == 0 {
						several()
					} else {
						one()
					}
					time.Sleep(20 * time.Millisecond) // the ports of this machine are few
				}
			})
		}
		wg.Wait()
		cancel()
		plain.forget()
		secured.forget()
		modern.forget()
		all = append(all, quiet(t, s))
		t.Logf("part %d: %d requests, %+v", part+1, requests.Load(), all[part])
	}
	// The first part fills the caches.
	first, last := all[1], all[parts-1]
	if last.goroutines > first.goroutines+5 || last.files > first.files+5 || last.heap > first.heap+first.heap/2+8<<20 {
		t.Errorf("from %+v to %+v", first, last)
	}
	if n := failures.Load(); n > 0 {
		t.Errorf("%d failures", n)
	}
	if r := s.Recording(); r.Failing != "" || r.Missed > 0 {
		t.Errorf("got %+v", r)
	}
}

func (s *site) forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = nil
}

// skipResponse reads a response to its end.
func skipResponse(r *bufio.Reader) error {
	length := 0
	chunked := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return err
		}
		fmt.Sscanf(line, "Content-Length: %d", &length)
		chunked = chunked || strings.HasPrefix(line, "Transfer-Encoding: chunked")
		if line == "\r\n" {
			break
		}
	}
	for chunked {
		line, err := r.ReadString('\n')
		if err != nil {
			return err
		}
		size := 0
		if _, err := fmt.Sscanf(line, "%x", &size); err != nil {
			return err
		}
		if _, err := io.CopyN(io.Discard, r, int64(size)+2); err != nil {
			return err
		}
		chunked = size > 0
	}
	_, err := io.CopyN(io.Discard, r, int64(length))
	return err
}
