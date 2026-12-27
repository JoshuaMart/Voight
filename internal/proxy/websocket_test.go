package proxy

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/JoshuaMart/voight/engine"
)

// frame writes a WebSocket frame. first is its first byte.
func frame(first byte, masked bool, payload string) []byte {
	out := []byte{first}
	bit := byte(0)
	if masked {
		bit = 0x80
	}
	switch n := len(payload); {
	case n < 126:
		out = append(out, bit|byte(n))
	case n < 1<<16:
		out = binary.BigEndian.AppendUint16(append(out, bit|126), uint16(n))
	default:
		out = binary.BigEndian.AppendUint64(append(out, bit|127), uint64(n))
	}
	if !masked {
		return append(out, payload...)
	}
	mask := [4]byte{1, 2, 3, 4}
	out = append(out, mask[:]...)
	for i := range len(payload) {
		out = append(out, payload[i]^mask[i&3])
	}
	return out
}

// deflater writes compressed messages, each referring to those before.
type deflater struct {
	b bytes.Buffer
	w *flate.Writer
}

func (d *deflater) message(s string) string {
	if d.w == nil {
		d.w, _ = flate.NewWriter(&d.b, 9)
	}
	d.b.Reset()
	d.w.Write([]byte(s))
	d.w.Flush()
	return strings.TrimSuffix(d.b.String(), "\x00\x00\xff\xff")
}

func readers(t *testing.T, extensions string) (out, in *messageReader, b *budget, log *[]string) {
	t.Helper()
	raw := "HTTP/1.1 101 Switching\r\nUpgrade: WebSocket\r\n"
	if extensions != "" {
		raw += "Sec-WebSocket-Extensions: " + extensions + "\r\n"
	}
	resp, _ := engine.ParseResponse([]byte(raw+"\r\n"), "GET")
	if !isWebSocket(resp) {
		t.Fatal("not a WebSocket")
	}
	b, log = new(budget), new([]string)
	b.left.Store(1 << 30)
	out, in = newMessageReaders(resp, b, func(outgoing bool, opcode int, data []byte, size int64, problem string) {
		s := string(data)
		if len(s) > 50 {
			s = s[:50] + "..."
		}
		*log = append(*log, fmt.Sprintf("%v %d %q %d/%d %s", outgoing, opcode, s, len(data), size, problem))
	})
	return out, in, b, log
}

func TestMessages(t *testing.T) {
	var stream []byte
	for _, f := range [][]byte{
		frame(0x81, true, "hello"),
		frame(0x82, true, strings.Repeat("x", 300)),
		frame(0x01, true, "one "), frame(0x89, true, "ping"), frame(0x00, true, "two "), frame(0x80, true, "three"),
		frame(0x81, true, ""),
		frame(0x82, true, strings.Repeat("y", 70_000)),
		frame(0x80, true, "lost"), // continues nothing
		frame(0x01, true, "cut"), frame(0x81, true, "new"),
		frame(0x88, true, "\x03\xe8bye"),
	} {
		stream = append(stream, f...)
	}
	want := []string{
		`true 1 "hello" 5/5 `, `true 2 "` + strings.Repeat("x", 50) + `..." 300/300 `, `true 9 "ping" 4/4 `, `true 1 "one two three" 13/13 `,
		`true 1 "" 0/0 `, `true 2 "` + strings.Repeat("y", 50) + `..." 70000/70000 `, `true 0 "lost" 4/4 `,
		`true 1 "cut" 3/3 another message starts before its end`, `true 1 "new" 3/3 `, `true 8 "\x03\xe8bye" 5/5 `,
	}
	for _, piece := range []int{1, 7, 1 << 20} {
		out, _, b, log := readers(t, "")
		for rest := stream; len(rest) > 0; {
			n := min(piece, len(rest))
			out.feed(rest[:n])
			rest = rest[n:]
		}
		out.close()
		if got := strings.Join(*log, "\n"); got != strings.Join(want, "\n") {
			t.Errorf("in pieces of %d:\n%s", piece, got)
		}
		if b.left.Load() != 1<<30 {
			t.Error("memory is not given back")
		}
	}
}

func TestCompressedMessages(t *testing.T) {
	var d deflater
	first, second := d.message("the same words again and again"), d.message("the same words again and again")
	if len(second) >= len(first) {
		t.Fatal("the second message does not refer to the first one")
	}
	_, in, _, log := readers(t, "permessage-deflate; client_no_context_takeover")
	in.feed(frame(0xc1, false, first))
	in.feed(frame(0x41, false, second[:3]))
	in.feed(frame(0x80, false, second[3:]))
	in.feed(frame(0x81, false, "plain"))
	for i, want := range []string{`false 1 "the same words again and again" 30/30 `, `false 1 "the same words again and again" 30/30 `, `false 1 "plain" 5/5 `} {
		if (*log)[i] != want {
			t.Errorf("got %s", (*log)[i])
		}
	}

	// A message may refer to one that is not the last, and as far as the window goes.
	var far deflater
	noise := make([]byte, 30<<10)
	for i, random := 0, rand.New(rand.NewPCG(1, 2)); i < len(noise); i++ {
		noise[i] = byte(random.Uint32())
	}
	unique := "0a1b2c3d4e5f6g7h8i9j"
	out, _, _, log := readers(t, "permessage-deflate")
	for _, text := range []string{unique, "between", string(noise), unique} {
		out.feed(frame(0xc1, true, far.message(text)))
	}
	if got := (*log)[3]; got != fmt.Sprintf("true 1 %q 20/20 ", unique) {
		t.Errorf("got %s", got)
	}

	// Without memory of the messages before, each one stands alone, and one that cannot
	// be read takes no other with it.
	out, in, _, log = readers(t, "permessage-deflate; client_no_context_takeover; server_no_context_takeover")
	for _, r := range []*messageReader{out, in} {
		r.feed(frame(0xc1, false, "\xff\xff\xff"))
		r.feed(frame(0xc1, false, first))
	}
	if (*log)[1] != `true 1 "the same words again and again" 30/30 ` || (*log)[3] != `false 1 "the same words again and again" 30/30 ` {
		t.Errorf("got %q", *log)
	}

	// One that cannot be read is kept as it came, and so are those that follow.
	_, in, _, log = readers(t, "permessage-deflate")
	in.feed(frame(0xc1, false, "\xff\xff\xff"))
	in.feed(frame(0xc1, false, first))
	if !strings.Contains((*log)[0], `"\xff\xff\xff" 3/3 compressed`) || !strings.Contains((*log)[1], "earlier message") {
		t.Errorf("got %q", *log)
	}

	_, in, _, log = readers(t, "")
	in.feed(frame(0xc1, false, first))
	if !strings.Contains((*log)[0], "did not agree") {
		t.Errorf("got %q", *log)
	}
}

// What a peer sends costs a bounded memory, whatever it announces.
func TestLargeMessages(t *testing.T) {
	_, in, b, log := readers(t, "permessage-deflate")
	chunk := strings.Repeat("z", 1<<20)
	in.feed(frame(0x02, false, chunk))
	for range 14 {
		in.feed(frame(0x00, false, chunk))
	}
	if used := 1<<30 - b.left.Load(); used != maxMessage {
		t.Errorf("%d bytes are taken", used)
	}
	in.feed(frame(0x80, false, "end"))
	if want := fmt.Sprintf("%d/%d", maxMessage, 15<<20+3); !strings.Contains((*log)[0], want) {
		t.Errorf("got %s", (*log)[0])
	}

	var d deflater
	in.feed(frame(0xc2, false, d.message(strings.Repeat("\x00", maxInflated+1))))
	if !strings.Contains((*log)[1], "larger than 32 MB") {
		t.Errorf("got %s", (*log)[1])
	}

	b.left.Store(10) // the other connections hold the rest
	in.feed(frame(0x82, false, "twenty bytes are here"))
	in.feed(frame(0x82, false, "seven"))
	if !strings.Contains((*log)[2], `"" 0/21`) || !strings.Contains((*log)[3], `"seven" 5/5`) || b.left.Load() != 10 {
		t.Errorf("got %q, %d left", (*log)[2:], b.left.Load())
	}
}

func TestMessagesFromNoise(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for range 3000 {
		_, in, b, _ := readers(t, "permessage-deflate")
		noise := make([]byte, random.IntN(200))
		for i := range noise {
			noise[i] = byte(random.Uint32())
		}
		for rest := noise; len(rest) > 0; {
			n := 1 + random.IntN(len(rest))
			in.feed(rest[:n])
			rest = rest[n:]
		}
		in.close()
		if b.left.Load() != 1<<30 {
			t.Fatalf("memory is not given back after %x", noise)
		}
	}
}
