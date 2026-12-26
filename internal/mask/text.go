package mask

import (
	"cmp"
	"slices"
)

// A Text is a text without its secrets.
type Text struct {
	Bytes []byte
	spans []hidden
}

// A hidden place has its label at another offset in the masked text.
type hidden struct {
	start, end   int // in the real text
	masked, size int
}

// Offset gives the place in the masked text of an offset in the real one.
func (t *Text) Offset(real int) int {
	at, inside := slices.BinarySearchFunc(t.spans, real, func(h hidden, real int) int {
		switch {
		case real < h.start:
			return 1
		case real >= h.end:
			return -1
		}
		return 0
	})
	if inside {
		return t.spans[at].masked
	}
	if at == 0 {
		return real
	}
	before := t.spans[at-1]
	return before.masked + before.size + real - before.end
}

// Part returns what stands for a part of the real text. A secret that is only partly
// there gives its whole label.
func (t *Text) Part(start, end int) []byte {
	from, to := t.Offset(start), t.Offset(end)
	for _, h := range t.spans {
		if h.start < end && end < h.end {
			to = h.masked + h.size
		}
	}
	return t.Bytes[from:max(from, to)]
}

// Hides reports whether a part of the real text has a byte that is hidden.
func (t *Text) Hides(start, end int) bool {
	at, _ := slices.BinarySearchFunc(t.spans, start, func(h hidden, start int) int { return cmp.Compare(h.end, start+1) })
	return at < len(t.spans) && start < end && t.spans[at].start < end
}

// Changed reports whether something is hidden.
func (t *Text) Changed() bool { return len(t.spans) > 0 }
