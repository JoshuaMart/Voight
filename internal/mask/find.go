package mask

import (
	"math/bits"
	"strings"
)

const scatter = 0x9E3779B97F4A7C15

// The hash of a text is a polynomial, so that the hash of any part of a text comes
// from those of its beginnings.
const prime = 1<<61 - 1

func multiply(a, b uint64) uint64 {
	high, low := bits.Mul64(a, b)
	return reduce(low&prime + (low>>61 | high<<3))
}

func reduce(n uint64) uint64 {
	if n >= prime {
		n -= prime
	}
	return n
}

func (x *Index) next(h uint64, c byte) uint64 { return reduce(multiply(h, x.base) + uint64(c) + 1) }

func (x *Index) hash(text []byte) uint64 {
	h := uint64(0)
	for _, c := range text {
		h = x.next(h, c)
	}
	return h
}

func (x *Index) power(n int) uint64 {
	result, base := uint64(1), x.base
	for ; n > 0; n >>= 1 {
		if n&1 == 1 {
			result = multiply(result, base)
		}
		base = multiply(base, base)
	}
	return result
}

// hashes gives the hash of any part of a text. It keeps one of its beginnings in
// 64, made at the first question: most texts have none.
type hashes struct {
	index  *Index
	text   []byte
	starts []uint64
}

const every = 64

func (h *hashes) start(end int) uint64 {
	if h.starts == nil {
		h.starts = make([]uint64, 0, len(h.text)/every+1)
		sum := uint64(0)
		for i, c := range h.text {
			if i%every == 0 {
				h.starts = append(h.starts, sum)
			}
			sum = h.index.next(sum, c)
		}
		if len(h.text)%every == 0 {
			h.starts = append(h.starts, sum)
		}
	}
	sum := h.starts[end/every]
	for _, c := range h.text[end/every*every : end] {
		sum = h.index.next(sum, c)
	}
	return sum
}

// A span is a place to hide.
type span struct {
	start, end int
	label      int32
}

// find returns the places of the patterns in a text. When its end was cut, what
// may be the start of a pattern there is one too.
func (x *Index) find(text []byte, cut bool) (all []span) {
	h := hashes{index: x, text: text}
	whole := len(text)
	if cut {
		whole -= unfinished(text)
	}
	start := uint64(0)
	for i, c := range text {
		start = (start<<8 | uint64(c)) & (1<<(8*MinLength) - 1)
		bit := start * scatter >> x.shift
		if x.filter[bit/64]&(1<<(bit%64)) == 0 || i < MinLength-1 {
			continue
		}
		at := i - MinLength + 1
		lengths := x.starts[start]
		if len(lengths) == 0 {
			continue
		}
		if cut && at+lengths[0].n > whole {
			all = append(all, span{start: at, end: len(text), label: -1})
		}
		before := uint64(0)
		for j, l := range lengths {
			if at+l.n > len(text) {
				continue
			}
			if j == 0 || before == 0 {
				before = h.start(at)
			}
			sum := reduce(h.start(at+l.n) + prime - multiply(before, l.power))
			p, known := x.patterns[sum]
			if !known {
				continue
			}
			s := span{start: at, end: at + l.n, label: p.label}
			if p.left && s.start > 0 && isBase64(text[s.start-1]) {
				s.start--
			}
			if p.right && s.end < len(text) && isBase64(text[s.end]) {
				s.end++
			}
			all = append(all, s)
			break
		}
	}
	return all
}

func isBase64(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("+/-_", c) >= 0
}
