package engine_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/http2"

	"github.com/JoshuaMart/voight/engine"
)

// wire returns the two ends of a TCP connection.
func wire(t *testing.T) (ours, theirs net.Conn) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ours, err = net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	theirs, err = listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	return ours, theirs
}

// pair returns the two ends of a connection of HTTP/2.
func pair(t *testing.T, server engine.SessionOptions) (client, peer *engine.Session) {
	t.Helper()
	return pairOver(t, server, func(conn net.Conn) net.Conn { return conn })
}

// pairOver does the same with something around the connection of the server.
func pairOver(t *testing.T, server engine.SessionOptions, around func(net.Conn) net.Conn) (client, peer *engine.Session) {
	t.Helper()
	checkLeaks(t)
	ours, theirs := wire(t)
	client, peer = engine.NewSession(ours, engine.SessionOptions{Client: true}), engine.NewSession(around(theirs), server)
	t.Cleanup(func() { client.Close(); peer.Close() })
	if err := client.Settled(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	return client, peer
}

func accept(t *testing.T, s *engine.Session) (*engine.Stream, engine.StreamHead) {
	t.Helper()
	st, err := s.Accept()
	if err != nil {
		t.Fatal(err)
	}
	head, err := st.ReadHead()
	if err != nil {
		t.Fatal(err)
	}
	return st, head
}

func status(code string) []engine.Field { return []engine.Field{{Name: ":status", Value: code}} }

func TestSession(t *testing.T) {
	client, server := pair(t, engine.SessionOptions{})
	fields := append(fieldsOf("POST", "/a"), engine.Field{Name: "X", Value: "\r\n"}, engine.Field{Name: "cookie", Value: "a"}, engine.Field{Name: "cookie", Value: "b"})
	st, err := client.Open(nil, fields, false)
	if err != nil {
		t.Fatal(err)
	}
	other, head := accept(t, server)
	if fmt.Sprint(head.Fields) != fmt.Sprint(fields) || head.End || other.ID() != 1 {
		t.Errorf("the head came as %q", head.Fields)
	}
	// Both ways at once, one piece after the other.
	for _, piece := range []string{"one", "two"} {
		io.WriteString(st, piece)
		equal(t, "request piece", readPiece(t, other), piece)
	}
	other.WriteHead(status("103"), false)
	other.WriteHead(status("200"), false)
	io.WriteString(other, "early")
	for _, want := range []string{"103", "200"} {
		if head, err := st.ReadHead(); err != nil || head.Fields[0].Value != want {
			t.Errorf("got the head %v: %v", head.Fields, err)
		}
	}
	equal(t, "response piece", readPiece(t, st), "early")
	st.End([]engine.Field{{Name: "sum", Value: "1"}})
	if _, err := other.Read(make([]byte, 1)); err != io.EOF || len(other.Trailers()) != 1 {
		t.Errorf("the request ends with %v and %v", err, other.Trailers())
	}
	other.End([]engine.Field{{Name: "grpc-status", Value: "0"}})
	if _, err := st.Read(make([]byte, 1)); err != io.EOF || len(st.Trailers()) != 1 {
		t.Errorf("the response ends with %v and %v", err, st.Trailers())
	}
	if len(client.OpenStreams())+len(server.OpenStreams()) != 0 {
		t.Errorf("streams are left: %v and %v", client.OpenStreams(), server.OpenStreams())
	}
}

func readPiece(t *testing.T, r io.Reader) string {
	t.Helper()
	buf := make([]byte, 100)
	n, err := r.Read(buf)
	if err != nil {
		t.Errorf("read: %v", err)
	}
	return string(buf[:n])
}

// A stream that nobody reads holds its peer, and not the others.
func TestSessionWindows(t *testing.T) {
	client, server := pair(t, engine.SessionOptions{})
	slow, _ := client.Open(nil, fieldsOf("GET", "/slow"), true)
	big := bytes.Repeat([]byte("0123456789abcdef"), 1<<18) // 4 MB
	var wg sync.WaitGroup
	defer wg.Wait()
	st, _ := accept(t, server)
	wg.Go(func() {
		st.WriteHead(status("200"), false)
		st.Write(big)
		st.End(nil)
	})
	for slow.Buffered() < 1<<20 {
		time.Sleep(time.Millisecond)
	}
	fast, _ := client.Open(nil, fieldsOf("GET", "/fast"), true)
	st2, _ := accept(t, server)
	wg.Go(func() {
		st2.WriteHead(status("200"), false)
		st2.Write(big)
		st2.End(nil)
	})
	if got, err := io.ReadAll(fast); err != nil || !bytes.Equal(got, big) {
		t.Errorf("got %d bytes: %v", len(got), err)
	}
	equal(t, "held", slow.Buffered(), 1<<20)
	if got, err := io.ReadAll(slow); err != nil || !bytes.Equal(got, big) {
		t.Errorf("got %d bytes from the slow one: %v", len(got), err)
	}
}

func TestSessionResets(t *testing.T) {
	client, server := pair(t, engine.SessionOptions{MaxStreams: 2})
	a, _ := client.Open(nil, fieldsOf("GET", "/a"), true)
	other, _ := accept(t, server)
	other.WriteHead(status("200"), false)
	io.WriteString(other, "part")
	a.ReadHead()
	for a.Buffered() < 4 {
		time.Sleep(time.Millisecond)
	}
	other.Reset(uint32(http2.ErrCodeInternal))
	equal(t, "before the reset", readPiece(t, a), "part")
	var reset *engine.StreamError
	if _, err := a.Read(make([]byte, 1)); !errors.As(err, &reset) || reset.Local || reset.Reason != "RST_STREAM INTERNAL_ERROR" {
		t.Errorf("got the error %v", err)
	}
	// A reader and a writer that wait are woken, on both sides.
	b, _ := client.Open(nil, fieldsOf("POST", "/b"), false)
	theirs, _ := accept(t, server)
	failed := make(chan error, 2)
	go func() { _, err := b.ReadHead(); failed <- err }()
	go func() { _, err := b.Write(make([]byte, 4<<20)); failed <- err }()
	for theirs.Buffered() < 1<<20 { // the writer has no room left
		time.Sleep(time.Millisecond)
	}
	b.Reset(uint32(http2.ErrCodeCancel))
	for range 2 {
		if err := <-failed; !errors.As(err, &reset) || !reset.Local {
			t.Errorf("got the error %v", err)
		}
	}
	if got, err := io.ReadAll(theirs); len(got) != 1<<20 || !errors.As(err, &reset) || reset.Local {
		t.Errorf("the other side read %d bytes, then got the error %v", len(got), err)
	}
	// The deadline of a read loses nothing.
	c, _ := client.Open(nil, fieldsOf("GET", "/c"), true)
	theirs, _ = accept(t, server)
	c.SetReadDeadline(time.Now().Add(10 * time.Millisecond))
	if _, err := c.ReadHead(); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("got the error %v", err)
	}
	c.SetReadDeadline(time.Time{})
	theirs.WriteHead(status("200"), true)
	if head, err := c.ReadHead(); err != nil || !head.End {
		t.Errorf("got %v: %v", head, err)
	}
}

func TestSessionLimit(t *testing.T) {
	client, server := pair(t, engine.SessionOptions{MaxStreams: 1})
	client.Open(nil, fieldsOf("GET", "/a"), true)
	first, _ := accept(t, server)
	done := make(chan struct{})
	close(done)
	if _, err := client.Open(done, fieldsOf("GET", "/b"), true); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("a second stream was opened: %v", err)
	}
	opened := make(chan error)
	go func() { _, err := client.Open(nil, fieldsOf("GET", "/b"), true); opened <- err }()
	first.WriteHead(status("204"), true)
	if err := <-opened; err != nil {
		t.Error(err)
	}
	accept(t, server)
	server.Leave(1, uint32(http2.ErrCodeNo), []byte("bye"))
	for client.GoAway() == nil {
		time.Sleep(time.Millisecond)
	}
	if _, err := client.Open(nil, fieldsOf("GET", "/c"), true); !errors.Is(err, engine.ErrNoStream) {
		t.Errorf("a stream was opened after the GOAWAY: %v", err)
	}
}

// A lateConn returns from its writes when the peer already had the time to answer.
type lateConn struct{ net.Conn }

func (c lateConn) Write(p []byte) (int, error) {
	defer time.Sleep(5 * time.Millisecond)
	return c.Conn.Write(p)
}

// A peer at the limit opens its next stream as soon as the last one ends: there is
// room for it by then.
func TestSessionLimitInARow(t *testing.T) {
	for name, end := range map[string]func(*engine.Stream){
		"head":  func(st *engine.Stream) { st.WriteHead(status("204"), true) },
		"body":  func(st *engine.Stream) { st.WriteHead(status("200"), false); st.End(nil) },
		"reset": func(st *engine.Stream) { st.Reset(uint32(http2.ErrCodeCancel)) },
	} {
		t.Run(name, func(t *testing.T) {
			client, server := pairOver(t, engine.SessionOptions{MaxStreams: 1}, func(conn net.Conn) net.Conn { return lateConn{conn} })
			go func() {
				for {
					st, err := server.Accept()
					if err != nil {
						return
					}
					end(st)
				}
			}()
			for i := range 20 {
				st, err := client.Open(nil, fieldsOf("GET", "/"), true)
				if err != nil {
					t.Fatal(err)
				}
				_, err = st.ReadHead()
				if err == nil {
					_, err = io.ReadAll(st)
				}
				var reset *engine.StreamError
				if errors.As(err, &reset) && reset.Code == uint32(http2.ErrCodeRefusedStream) {
					t.Fatalf("stream %d was refused", i+1)
				}
			}
		})
	}
}

// The other side of these is the implementation of golang.org/x/net.
func TestSessionWithServer(t *testing.T) {
	checkLeaks(t)
	site := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Trailer", "X-Sum")
		fmt.Fprintf(w, "%s %s %d %s", r.Proto, r.Host, len(body), r.Header.Get("Cookie"))
		w.Header().Set("X-Sum", "done")
	}))
	site.EnableHTTP2 = true
	site.StartTLS()
	defer site.Close()
	address := site.Listener.Addr().(*net.TCPAddr)
	target := engine.Target{Scheme: engine.SchemeHTTPS, Host: "127.0.0.1", Port: address.Port, TLS: engine.TLSConfig("127.0.0.1")}
	target.TLS.NextProtos = []string{"h2"}
	conn, err := engine.Dial(context.Background(), dial, target)
	if err != nil {
		t.Fatal(err)
	}
	s := conn.Session()
	defer s.Close()
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			st, err := s.Open(nil, fieldsOf("POST", "/", engine.Field{Name: "cookie", Value: "a=1"}, engine.Field{Name: "cookie", Value: "b=2"}), false)
			if err != nil {
				t.Error(err)
				return
			}
			st.Write(make([]byte, i*10_000))
			st.End(nil)
			st.ReadHead()
			got, err := io.ReadAll(st)
			if want := fmt.Sprintf("HTTP/2.0 lab.test %d a=1; b=2", i*10_000); err != nil || string(got) != want {
				t.Errorf("got %q, want %q: %v", got, want, err)
			}
			if len(st.Trailers()) != 1 {
				t.Errorf("got the trailers %v", st.Trailers())
			}
		})
	}
	wg.Wait()
}

func TestSessionWithClient(t *testing.T) {
	checkLeaks(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	defer listener.Close()
	serve := func(conn net.Conn) {
		s := engine.NewSession(conn, engine.SessionOptions{})
		defer s.Close()
		for {
			st, err := s.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				st.ReadHead()
				st.WriteHead(status("200"), false)
				io.Copy(st, st)
				st.End(nil)
			})
		}
	}
	wg.Go(func() {
		for { // the client may open more than one, and use the last
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			wg.Go(func() { serve(conn) })
		}
	})
	transport := &http2.Transport{AllowHTTP: true, DialTLSContext: func(ctx context.Context, network, address string, _ *tls.Config) (net.Conn, error) {
		return dial(ctx, network, address)
	}}
	defer transport.CloseIdleConnections()
	var clients sync.WaitGroup
	for i := range 50 {
		clients.Go(func() {
			body := strings.Repeat("x", i*20_000)
			resp, err := (&http.Client{Transport: transport}).Post("http://"+listener.Addr().String()+"/", "", strings.NewReader(body))
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			if got, err := io.ReadAll(resp.Body); err != nil || string(got) != body {
				t.Errorf("got %d bytes, want %d: %v", len(got), len(body), err)
			}
		})
	}
	clients.Wait()
}

// A connection that closes in the middle of an answer is not the end of the answer.
func TestSessionCutInABody(t *testing.T) {
	client, server := pair(t, engine.SessionOptions{})
	st, err := client.Open(nil, []engine.Field{{Name: ":method", Value: "GET"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	far, err := server.Accept()
	if err != nil {
		t.Fatal(err)
	}
	far.WriteHead([]engine.Field{{Name: ":status", Value: "200"}}, false)
	far.Write([]byte("half"))
	if _, err := st.ReadHead(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(st, make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	server.Close()
	if n, err := st.Read(make([]byte, 10)); n > 0 || err == nil || err == io.EOF {
		t.Errorf("got %d, %v", n, err)
	}
	<-st.Cut()
	if st.Err() == nil {
		t.Error("nothing says why")
	}
	if _, err := client.Accept(); err == nil || client.Err() == nil {
		t.Error("the session goes on")
	}
	if _, err := client.Open(nil, nil, true); err == nil {
		t.Error("a stream was opened on a closed connection")
	}
}

// A number can be taken before the request is known to leave.
func TestSessionReserve(t *testing.T) {
	limit := func(streams uint32) http2.Setting {
		return http2.Setting{ID: http2.SettingMaxConcurrentStreams, Val: streams}
	}
	s, p := greeted(t, engine.SessionOptions{Client: true}, limit(2))
	if err := s.Settled(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	one, err := s.Reserve(nil)
	if err != nil {
		t.Fatal(err)
	}
	two, err := s.Reserve(nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	close(done)
	if _, err := s.Reserve(done); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("a third one: got %v", err)
	}
	get := []engine.Field{{Name: ":method", Value: "GET"}}
	one.Reset(8) // the peer knows nothing of it
	var reset *engine.StreamError
	if err := one.Start(get, true); !errors.As(err, &reset) {
		t.Errorf("a stream that was reset starts: %v", err)
	}
	if err := two.Start(get, true); err != nil {
		t.Fatal(err)
	}
	equal(t, "first frame", p.next().String(), `HEADERS 3 ":method"="GET" end`)

	// A place that the peer adds goes to who waits for one.
	if _, err := s.Reserve(nil); err != nil {
		t.Fatal(err)
	}
	third := make(chan error, 1)
	go func() { _, err := s.Reserve(nil); third <- err }()
	time.Sleep(10 * time.Millisecond) // it waits
	p.framer.WriteSettings(limit(3))
	if err := <-third; err != nil {
		t.Error(err)
	}

	p.framer.WriteGoAway(3, http2.ErrCodeNo, nil)
	away, err := s.NextGoAway(nil)
	if err != nil || away.Last != 3 || away.Number() != 0 {
		t.Errorf("got %+v, %v", away, err)
	}
	p.Close()
	if _, err := s.NextGoAway(away); err == nil {
		t.Error("another one came")
	}
}

// Whatever a peer sends, both ends of a session stop when it does, and nothing else
// happens.
func FuzzPeer(f *testing.F) {
	frames := func(all ...engine.Frame) (raw []byte) {
		for _, frame := range all {
			raw = frame.Append(raw)
		}
		return raw
	}
	settings := engine.Frame{Type: engine.FrameSettings}
	head := engine.Frame{Type: engine.FrameHeaders, Flags: engine.FlagEndHeaders, Stream: 1, Fields: status("200")}
	f.Add(frames(settings, head, engine.Frame{Type: engine.FrameData, Flags: engine.FlagEndStream, Stream: 1, Payload: []byte("hello")}))
	f.Add(frames(settings, engine.Frame{Type: engine.FrameHeaders, Stream: 1, Fields: status("100")}, engine.Frame{Type: engine.FrameContinuation, Flags: engine.FlagEndHeaders, Stream: 1}, engine.Frame{Type: engine.FrameRSTStream, Stream: 1, Payload: []byte{0, 0, 0, 8}}))
	f.Add(frames(settings, engine.Frame{Type: engine.FrameGoAway, Payload: []byte{0, 0, 0, 0, 0, 0, 0, 11, 'x'}}, engine.Frame{Type: engine.FramePing, Payload: make([]byte, 8)}, engine.Frame{Type: engine.FrameWindowUpdate, Payload: []byte{127, 255, 255, 255}}))
	f.Add([]byte(engine.Preface + "\x00\x00\x06\x04\x00\x00\x00\x00\x00\x00\x03\x00\x00\x00\x00"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		for _, client := range []bool{true, false} {
			ours, theirs := net.Pipe()
			read := make(chan struct{})
			go func() {
				defer close(read)
				io.Copy(io.Discard, theirs)
			}()
			s := engine.NewSession(ours, engine.SessionOptions{Client: client})
			said := make(chan struct{})
			go func() {
				defer close(said)
				if !client {
					io.WriteString(theirs, engine.Preface)
				}
				theirs.Write(raw)
				theirs.Close()
			}()
			var readers sync.WaitGroup
			drain := func(st *engine.Stream) {
				for {
					if _, err := st.ReadHead(); err != nil {
						break
					}
				}
				for range 1000 {
					if _, err := st.Read(make([]byte, 4096)); err != nil {
						break
					}
				}
				st.Trailers()
			}
			if client {
				if st, err := s.Open(nil, engine.RequestFields("GET", "https", "a", "/", nil, nil), true); err == nil {
					st.SetReadDeadline(time.Now().Add(20 * time.Second))
					drain(st)
				}
			} else {
				for {
					st, err := s.Accept()
					if err != nil {
						break
					}
					readers.Go(func() { drain(st) })
				}
			}
			readers.Wait()
			<-said
			s.Close()
			<-read
			if s.Err() == nil {
				t.Fatal("the session goes on without a peer")
			}
		}
	})
}
