package engine_test

import (
	"encoding/binary"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/http2"

	"github.com/JoshuaMart/voight/engine"
)

// A segment is what a TCP packet to a port carried.
type segment struct {
	sequence uint32
	size     int
}

// capture returns the segments with content that go to a port on the loopback,
// until stop is called. It needs the right to capture, as root has in a container.
func capture(t *testing.T, port int) (stop func() []segment) {
	t.Helper()
	const everything = 0x0300 // ETH_P_ALL, in the order of the network
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_DGRAM, everything)
	if err != nil {
		t.Skipf("the packets cannot be captured here: %v", err)
	}
	syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &syscall.Timeval{Usec: 50_000})
	syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_RCVBUF, 4<<20)
	quit, all := make(chan struct{}), make(chan []segment)
	go func() {
		var found []segment
		buf := make([]byte, 1<<17)
		for {
			n, from, err := syscall.Recvfrom(fd, buf, 0)
			if err != nil {
				select {
				case <-quit:
					syscall.Close(fd)
					all <- found
					return
				default:
					continue
				}
			}
			// The loopback shows each packet twice: as it leaves, and as it comes.
			if link, ok := from.(*syscall.SockaddrLinklayer); !ok || link.Pkttype == syscall.PACKET_OUTGOING {
				continue
			}
			p := buf[:n]
			if n < 40 || p[0]>>4 != 4 || p[9] != syscall.IPPROTO_TCP {
				continue
			}
			p = p[:binary.BigEndian.Uint16(p[2:])]
			tcp := p[int(p[0]&15)*4:]
			content := tcp[int(tcp[12]>>4)*4:]
			if int(binary.BigEndian.Uint16(tcp[2:])) == port && len(content) > 0 {
				found = append(found, segment{binary.BigEndian.Uint32(tcp[4:]), len(content)})
			}
		}
	}()
	return func() []segment {
		time.Sleep(100 * time.Millisecond)
		close(quit)
		return <-all
	}
}

// What leaves the machine at the release is one packet, and it has the ends of
// thirty requests.
func TestOnePacket(t *testing.T) {
	const requests = 30
	p := newStreamPeer(t, engine.SchemeHTTPS, (*streamPeer).serve, http2.Setting{ID: http2.SettingMaxConcurrentStreams, Val: 100})
	stop := capture(t, p.target.Port)
	var steps []engine.Step
	for range requests {
		steps = append(steps, engine.Submit{Fields: fieldsOf("POST", "/coupon"), Body: []byte("code=A"), Hold: true})
	}
	// Nothing else is sent after the release: the last packet with content is its own,
	// but for the word that TLS says at the close.
	c := streams(t, p.target, append(steps, engine.Release{}, read(requests), engine.Sleep{Duration: 50 * time.Millisecond})...)
	segments := stop()
	size := c.Steps[requests].Writes[0].Len
	var ends []segment
	for _, s := range segments {
		if s.size >= size && s.size <= size+29 {
			ends = append(ends, s)
		}
	}
	t.Logf("%d packets went to the target; the ends of %d requests are %d bytes, in packets of %v", len(segments), requests, size, ends)
	if len(ends) != 1 || c.Steps[requests+1].Responses != requests {
		t.Errorf("got %v, and %d responses", segments, c.Steps[requests+1].Responses)
	}
	if last := segments[len(segments)-2:]; last[0] != ends[0] && last[1] != ends[0] {
		t.Errorf("the ends are not the last packet: %v", segments)
	}
}
