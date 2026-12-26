// Package mask hides the secrets of a project in what an agent reads.
//
// An [Index] learns the values of the headers that authenticate, then replaces
// them wherever they are, as they are or encoded. It keeps no value: only hashes,
// with a key made for each index.
package mask

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"math/bits"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// MinLength is the length from which a value is masked. A shorter one would match
// everywhere.
const MinLength = 6

// layers is how many times the escapes of a text are undone.
const layers = 4

// labelStart begins every label.
const labelStart = "[secret:"

// Label matches what takes the place of a secret.
var Label = regexp.MustCompile(`\[secret:[A-Za-z0-9_.#-]*\]`)

// An Index is the secrets of a project. A nil one knows none and changes nothing.
//
// A pattern is a value, or the part of its base64 form that does not depend on
// what is around it. A text is read as it is, and with its escapes undone, so that
// no pattern is needed for %2F, \u002f or &#47;. Those that this shows are undone
// too: a page has JSON in JSON, and a URL has another one.
type Index struct {
	base uint64 // of the hash, random

	mu sync.RWMutex
	// filter has a bit for each of the first MinLength bytes of a pattern. It
	// answers "no" for most of the places of a text.
	filter []uint64
	shift  int
	// starts has the lengths of the patterns that begin with the same bytes, the
	// longest first.
	starts   map[uint64][]length
	patterns map[uint64]pattern // by hash
	// common has the labels of the common words, by hash: they are hidden in the headers
	// of the cookies only.
	common  map[uint64]int32
	labels  []label
	numbers map[string]int // how many labels each name has
	// headers and tokens are the names, in lower case, that an identity declares: what
	// they hold is a secret everywhere, whoever it belongs to.
	headers, tokens []string
	// cookies are the names of those that an identity declares: none of their values is
	// a common word.
	cookies []string
}

type length struct {
	n     int
	power uint64 // base to the power n
}

type pattern struct {
	label int32
	// left and right are true when the byte before or after depends on the value
	// too, which base64 does.
	left, right bool
}

type label struct {
	name   string
	number int
	owned  bool // it is that of an identity
}

func (l label) String() string {
	if l.number == 1 {
		return labelStart + l.name + "]"
	}
	return labelStart + l.name + "#" + strconv.Itoa(l.number) + "]"
}

// New returns an index that knows nothing yet.
func New() *Index {
	return &Index{
		base: 1<<32 + rand.Uint64N(prime-1<<33), filter: make([]uint64, 1<<10), shift: 64 - 16,
		starts: map[uint64][]length{}, patterns: map[uint64]pattern{}, common: map[uint64]int32{}, numbers: map[string]int{},
	}
}

// Empty reports whether nothing is known.
func (x *Index) Empty() bool {
	if x == nil {
		return true
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	return len(x.patterns)+len(x.common) == 0
}

// The names of the headers whose values are secret, in lower case.
const (
	Cookie             = "cookie"
	SetCookie          = "set-cookie"
	Authorization      = "authorization"
	ProxyAuthorization = "proxy-authorization"
)

var headers = []string{Cookie, SetCookie, Authorization, ProxyAuthorization}

// Head learns the secrets of the head of a message. It reads the lines and not
// what a parser made of them: a malformed head has secrets too.
func (x *Index) Head(data []byte) { x.lines(data, false) }

// Content learns the headers that any other text shows, such as a request that a
// target sends back. A sentence about cookies is not one: the values have to look
// like some.
func (x *Index) Content(data []byte) { x.lines(data, true) }

func (x *Index) lines(data []byte, strict bool) {
	if x == nil {
		return
	}
	x.mu.RLock()
	watched, tokens := x.headers, x.tokens
	x.mu.RUnlock()
	x.parameters(data, tokens)
	for len(data) > 0 {
		end := bytes.IndexAny(data, "\r\n")
		if end < 0 {
			end = len(data)
		}
		line := bytes.TrimLeft(data[:end], " \t")
		data = data[min(end+1, len(data)):]
		if len(line) == 0 || len(watched) == 0 && (len(line) < len(Cookie) || !strings.ContainsRune("csapCSAP", rune(line[0]))) {
			continue
		}
		name, value, found := bytes.Cut(line[:min(len(line), 64<<10)], []byte(":"))
		if !found || len(name) > maxName {
			continue
		}
		lower := strings.ToLower(string(bytes.TrimSpace(name)))
		if !slices.Contains(headers, lower) && !slices.Contains(watched, lower) {
			continue
		}
		// A folded header goes on with the next lines.
		value = slices.Clone(value)
		for !strict {
			rest := bytes.TrimPrefix(data, []byte("\n"))
			if len(rest) == 0 || rest[0] != ' ' && rest[0] != '\t' {
				break
			}
			end := bytes.IndexAny(rest, "\r\n")
			if end < 0 {
				end = len(rest)
			}
			value, data = append(value, rest[:end]...), rest[min(end+1, len(rest)):]
		}
		if strict && !looksReal(lower, value) {
			continue
		}
		x.Header(lower, string(value))
	}
}

func looksReal(name string, value []byte) bool {
	switch name {
	case Cookie, SetCookie:
		return bytes.IndexByte(value, '=') > 0
	case Authorization, ProxyAuthorization:
		return len(bytes.Fields(value)) == 2
	}
	return len(bytes.Fields(value)) == 1
}

// Header learns the secrets of a header, if its name says that it has some.
func (x *Index) Header(name, value string) {
	if x == nil {
		return
	}
	x.mu.RLock()
	watched := slices.Contains(x.headers, strings.ToLower(name))
	x.mu.RUnlock()
	header(name, value, watched, x.learn)
}

// header gives to add the secrets of a header with their labels. One that no standard
// makes secret has some when it is watched.
func header(name, value string, watched bool, add func(name, value string, others ...string)) {
	value = strings.TrimSpace(value)
	switch name = strings.ToLower(name); name {
	case Cookie:
		for pair := range strings.SplitSeq(value, ";") {
			cookie(pair, add)
		}
	case SetCookie:
		pair, _, _ := strings.Cut(value, ";")
		cookie(pair, add)
	case Authorization, ProxyAuthorization:
		scheme, credentials, found := strings.Cut(value, " ")
		if credentials = strings.TrimSpace(credentials); !found || credentials == "" {
			add(name, value)
			return
		}
		pair, err := base64.StdEncoding.DecodeString(credentials)
		if !strings.EqualFold(scheme, "Basic") || err != nil {
			add(name, credentials)
			return
		}
		add(name, credentials, string(pair))
		_, password, _ := strings.Cut(string(pair), ":")
		add(name+".password", password)
	default:
		if !watched {
			return
		}
		// "Token abc" has a scheme too, which is no secret.
		if fields := strings.Fields(value); len(fields) == 2 {
			value = fields[1]
		}
		add("header."+readable(name), value)
	}
}

func cookie(pair string, add func(name, value string, others ...string)) {
	name, value, found := strings.Cut(strings.TrimSpace(pair), "=")
	if !found {
		add(Cookie, name)
		return
	}
	add(Cookie+"."+readable(strings.TrimSpace(name)), strings.TrimSpace(value))
}

// readable writes the name of a cookie, which the target chose, in a label.
func readable(name string) string {
	const most = 40
	name = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-.", r) {
			return r
		}
		return '_'
	}, name)
	return name[:min(len(name), most)]
}

// Add learns a value under a name, with others that say the same, and the forms
// that a page gives them. The
// second value of a name gets the number 2, and so on: two sessions can be told
// apart without being read.
func (x *Index) Add(name, value string, others ...string) { x.add(name, value, others, false) }

func (x *Index) add(name, value string, others []string, owned bool) {
	named := strings.HasPrefix(value, "{{") && strings.HasSuffix(value, "}}") // the name of a secret, to replace
	if x == nil || len(value) < MinLength || strings.Contains(value, labelStart[:MinLength]) || named {
		return
	}
	first := x.hash([]byte(value))
	x.mu.RLock()
	p, known := x.patterns[first]
	settled := known && (!owned || x.labels[p.label].owned)
	x.mu.RUnlock()
	if settled {
		return
	}
	if known {
		x.mu.Lock()
		defer x.mu.Unlock()
		x.own(p.label, name)
		return
	}
	forms := []string{value}
	add := func(form string) {
		if len(form) >= MinLength && !slices.Contains(forms, form) {
			forms = append(forms, form)
		}
	}
	for _, other := range others {
		add(other)
	}
	if len(value) > 1 && value[0] == '"' && value[len(value)-1] == '"' {
		add(value[1 : len(value)-1])
	}
	for _, form := range slices.Clone(forms) {
		plain, _ := unescape([]byte(form))
		for range layers {
			if plain == nil {
				break
			}
			add(string(plain))
			plain, _ = unescape(plain)
		}
	}
	for _, form := range slices.Clone(forms) {
		add(strings.ReplaceAll(form, " ", "+")) // in a form
		add(strings.ReplaceAll(form, "+", " "))
	}

	x.mu.Lock()
	defer x.mu.Unlock()
	if _, known := x.patterns[first]; known {
		return
	}
	id, known := x.common[first]
	if !known {
		id = x.label(name, owned)
	} else if owned {
		x.own(id, name)
	}
	delete(x.common, first)
	for _, form := range forms {
		x.put([]byte(form), pattern{label: id})
		for before := range 3 {
			text, left, right := encoded(form, before)
			x.put([]byte(text), pattern{label: id, left: left, right: right})
			if strings.ContainsAny(text, "+/") {
				x.put([]byte(strings.NewReplacer("+", "-", "/", "_").Replace(text)), pattern{label: id, left: left, right: right})
			}
		}
	}
}

// label makes a label, and own gives one the name that an identity has for its value,
// unless it is that of another one already.
func (x *Index) label(name string, owned bool) int32 {
	x.numbers[name]++
	x.labels = append(x.labels, label{name: name, number: x.numbers[name], owned: owned})
	return int32(len(x.labels) - 1)
}

func (x *Index) own(id int32, name string) {
	if l := &x.labels[id]; !l.owned {
		x.numbers[name]++
		*l = label{name: name, number: x.numbers[name], owned: true}
	}
}

// encoded returns the characters of the base64 form of a longer text that only
// depend on value, when value starts after a number of bytes, modulo 3. left and
// right are true when the character beside them depends on it too.
func encoded(value string, before int) (text string, left, right bool) {
	all := base64.RawStdEncoding.EncodeToString([]byte(strings.Repeat("\x00", before) + value))
	from, to := (before*8+5)/6, (before+len(value))*8/6
	return all[from:to], before > 0, (before+len(value))%3 != 0
}

func (x *Index) put(text []byte, p pattern) {
	h := x.hash(text)
	if _, known := x.patterns[h]; known || len(text) < MinLength {
		return
	}
	x.patterns[h] = p
	if len(x.patterns)*16 > len(x.filter)*64 {
		x.shift--
		x.filter = make([]uint64, 2*len(x.filter))
		for start := range x.starts {
			x.mark(start)
		}
	}
	start := uint64(0)
	for _, c := range text[:MinLength] {
		start = start<<8 | uint64(c)
	}
	x.mark(start)
	lengths := x.starts[start]
	at, known := slices.BinarySearchFunc(lengths, len(text), func(l length, n int) int { return n - l.n })
	if !known {
		x.starts[start] = slices.Insert(lengths, at, length{n: len(text), power: x.power(len(text))})
	}
}

func (x *Index) mark(start uint64) {
	bit := start * scatter >> x.shift
	x.filter[bit/64] |= 1 << (bit % 64)
}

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
		if cut && at+lengths[0].n > len(text) {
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

// Mask replaces the secrets of a text with their labels. cut tells that the end of
// the text is missing, and maybe that of a secret with it. The text itself does
// not change.
func (x *Index) Mask(text []byte, cut bool) *Text {
	spans := x.spans(text, cut)
	if len(spans) == 0 {
		return &Text{Bytes: text}
	}
	t := &Text{Bytes: make([]byte, 0, len(text)+32*len(spans))}
	at := 0
	for _, s := range spans {
		t.Bytes = append(t.Bytes, text[at:s.start]...)
		name := labelStart + "cut]"
		if s.label >= 0 {
			x.mu.RLock()
			name = x.labels[s.label].String()
			x.mu.RUnlock()
		}
		t.spans = append(t.spans, hidden{start: s.start, end: s.end, masked: len(t.Bytes), size: len(name)})
		t.Bytes = append(t.Bytes, name...)
		at = s.end
	}
	t.Bytes = append(t.Bytes, text[at:]...)
	return t
}

// String is [Index.Mask] for a short text that is whole.
func (x *Index) String(s string) string {
	if x == nil || len(s) < MinLength {
		return s
	}
	return string(x.Mask([]byte(s), false).Bytes)
}

// Blank replaces each byte of a secret with a star, so that every offset stays
// right. It returns the text itself when nothing is hidden.
func (x *Index) Blank(text []byte, cut bool) []byte {
	spans := x.spans(text, cut)
	if len(spans) == 0 {
		return text
	}
	text = slices.Clone(text)
	for _, s := range spans {
		copy(text[s.start:s.end], bytes.Repeat([]byte("*"), s.end-s.start))
	}
	return text
}

// spans returns the places to hide, in order. Those that overlap make one, with
// the label of the longest.
func (x *Index) spans(text []byte, cut bool) []span {
	if x == nil || len(text) < MinLength {
		return nil
	}
	x.mu.RLock()
	all := append(x.find(text, cut), x.words(text)...)
	var undone []places
	for plain := text; len(undone) < layers; {
		next, moved := unescape(plain)
		if next == nil {
			break
		}
		undone, plain = append(undone, moved), next
		for _, s := range x.find(plain, cut) {
			for _, moved := range slices.Backward(undone) {
				s.start, s.end = moved.real(s.start, s.end)
			}
			all = append(all, s)
		}
	}
	x.mu.RUnlock()
	slices.SortFunc(all, func(a, b span) int { return a.start - b.start })
	merged := all[:0]
	longest := 0
	for _, s := range all {
		last := len(merged) - 1
		if last < 0 || s.start >= merged[last].end {
			merged, longest = append(merged, s), s.end-s.start
			continue
		}
		if n := s.end - s.start; s.label >= 0 && (n > longest || merged[last].label < 0) {
			merged[last].label, longest = s.label, n
		}
		merged[last].end = max(merged[last].end, s.end)
	}
	return merged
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
