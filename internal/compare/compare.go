// Package compare says what differs between two bodies: by path for JSON, by the
// text for HTML, else by line. It never guesses what is noise: that is what
// differs between two sends of the same request, which the caller gives.
package compare

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"

	"github.com/JoshuaMart/voight/internal/jsonpath"
)

// How two bodies were compared.
const (
	ByPath   = "json"
	ByText   = "text"   // that of an HTML page
	ByMarkup = "markup" // that of an HTML page whose text is the same
	ByLine   = "lines"
	ByByte   = "bytes"
	Unlike   = "unlike" // nothing in common, so nothing to list
)

// A Difference is a place where the second body is not like the first one.
type Difference struct {
	// Where is a JSON path, or a line of the first body.
	Where string `json:"where"`
	// Before and After are what is there, with "..." where they were cut. An
	// absent one was added or removed.
	Before *string `json:"before,omitzero"`
	After  *string `json:"after,omitzero"`

	path []jsonpath.Step
	// The lines, and where they start in the first body.
	start       int
	first, then []string
}

// A Result is all that differs.
type Result struct {
	How         string
	Differences []Difference
	// Offset is the first byte of the second body that differs, or -1.
	Offset int
}

// A Body is a content with its type.
type Body struct {
	Content []byte
	Type    string
	// Cut is true when its end is missing.
	Cut bool
}

// A Mask gives what the reader may see of a body.
type Mask func(Body) View

// A View is a body as the reader sees it. What is hidden is found in the whole
// body: a part alone does not tell that it is a piece of a secret.
type View struct {
	// Text returns a part, without what is hidden.
	Text func(start, end int) []byte
	// Hides reports whether a part has something hidden.
	Hides func(start, end int) bool
}

// Bodies compares two bodies.
func Bodies(a, b Body, mask Mask) Result {
	r := Result{Offset: firstDifference(a.Content, b.Content)}
	switch {
	case r.Offset < 0:
		r.How = ByByte
		return r
	case jsonpath.Check(a.Content) == nil && jsonpath.Check(b.Content) == nil:
		r.How = ByPath
		c := comparison{a: a.Content, b: b.Content, before: mask(a), after: mask(b)}
		first, _ := jsonpath.Find(a.Content, nil)
		second, _ := jsonpath.Find(b.Content, nil)
		c.values(nil, first[0], second[0], 0)
		r.Differences = c.all
		return r
	case isBinary(a.Content) || isBinary(b.Content):
		r.How = ByByte
		return r
	}
	first, second := mask(a).Text(0, len(a.Content)), mask(b).Text(0, len(b.Content))
	if strings.Contains(a.Type, "html") && strings.Contains(b.Type, "html") {
		r.How = ByText
		if r.Differences = byLine(Text(first), Text(second)); len(r.Differences) > 0 {
			return r
		}
		r.How = ByMarkup
	} else {
		r.How = ByLine
	}
	before, after := strings.Split(string(first), "\n"), strings.Split(string(second), "\n")
	r.Differences = byLine(before, after)
	if len(before)+len(after) > fewLines && len(r.Differences) == 1 && r.Differences[0].whole(len(before)) {
		r.How, r.Differences = Unlike, nil
	}
	return r
}

// fewLines are worth showing even when they have nothing in common.
const fewLines = 6

// whole reports whether all the lines were replaced.
func (d *Difference) whole(lines int) bool {
	return d.start == 0 && len(d.first) == lines && d.Before != nil && d.After != nil
}

func isBinary(data []byte) bool { return bytes.IndexByte(data[:min(len(data), 4096)], 0) >= 0 }

func firstDifference(a, b []byte) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	if len(a) == len(b) {
		return -1
	}
	return min(len(a), len(b))
}

// Without takes out what also differs between two sends of the original, and
// says where that was. What is around it stays: a document that went away is not
// the time that it had.
func (r Result) Without(noise Result) (Result, []string) {
	if r.How != noise.How {
		return r, nil
	}
	var kept []Difference
	var masked []string
	for _, d := range r.Differences {
		if r.How != ByPath {
			rest, left := d.withoutLines(noise.Differences)
			kept, masked = append(kept, rest...), append(masked, left...)
			continue
		}
		if slices.ContainsFunc(noise.Differences, func(n Difference) bool {
			return len(d.path) > len(n.path) && under(d.path, n.path) || len(d.path) == len(n.path) && under(d.path, n.path) && d.Like(n)
		}) {
			masked = append(masked, d.Where)
		} else {
			kept = append(kept, d)
		}
	}
	r.Differences = kept
	return r, masked
}

// Like reports whether both say that something changed, was added or was removed.
// A value that changes each time does not explain that it is gone.
func (d Difference) Like(other Difference) bool {
	return (d.Before == nil) == (other.Before == nil) && (d.After == nil) == (other.After == nil)
}

// even is true for lines replaced by as many others: each one has its own.
func (d *Difference) even() bool { return len(d.first) == len(d.then) }

// withoutLines returns what is left of a difference between lines, and where the
// rest was.
func (d Difference) withoutLines(noise []Difference) (kept []Difference, masked []string) {
	end := d.start + len(d.first)
	if !d.even() {
		// Nothing tells which lines are new, unless their number changes by itself.
		if slices.ContainsFunc(noise, func(n Difference) bool {
			return !n.even() && n.start <= d.start && end <= n.start+len(n.first) && (n.After != nil || d.After == nil)
		}) {
			return nil, []string{d.Where}
		}
		return []Difference{d}, nil
	}
	changes := func(line int) bool {
		return slices.ContainsFunc(noise, func(n Difference) bool {
			return n.start <= line && line < n.start+len(n.first) && n.After != nil
		})
	}
	for from := d.start; from < end; {
		to, noisy := from+1, changes(from)
		for to < end && changes(to) == noisy {
			to++
		}
		part := lines(from, d.first[from-d.start:to-d.start], d.then[from-d.start:to-d.start])
		if noisy {
			masked = append(masked, part.Where)
		} else {
			kept = append(kept, part)
		}
		from = to
	}
	return kept, masked
}

func under(path, parent []jsonpath.Step) bool {
	if len(path) < len(parent) {
		return false
	}
	for i := range parent {
		if path[i] != parent[i] {
			return false
		}
	}
	return true
}

type comparison struct {
	a, b          []byte
	before, after View
	all           []Difference
}

// maxDepth is where a value is compared as a whole.
const maxDepth = 100

func (c *comparison) values(path []jsonpath.Step, a, b jsonpath.Place, depth int) {
	first, second := c.a[a.Start:a.End], c.b[b.Start:b.End]
	if bytes.Equal(first, second) {
		return
	}
	var one, two []jsonpath.Child
	leaf := first[0] != second[0] || first[0] != '{' && first[0] != '[' || depth == maxDepth
	if !leaf {
		one, _ = jsonpath.Children(c.a, a)
		two, _ = jsonpath.Children(c.b, b)
		leaf = across(c.before, a, one) || across(c.after, b, two)
	}
	if leaf {
		if !sameValue(first, second) {
			before, after := around(string(c.before.Text(a.Start, a.End)), string(c.after.Text(b.Start, b.End)))
			c.add(path, &before, &after)
		}
		return
	}
	if first[0] == '[' {
		c.items(path, one, two, depth)
		return
	}
	// Members with the same name are compared in their order.
	left := map[string][]jsonpath.Child{}
	for _, m := range two {
		left[m.Name] = append(left[m.Name], m)
	}
	for _, m := range one {
		at := append(path[:len(path):len(path)], jsonpath.Step{Name: m.Name, Index: -1})
		if others := left[m.Name]; len(others) > 0 {
			left[m.Name] = others[1:]
			c.values(at, m.Place, others[0].Place, depth+1)
			continue
		}
		c.one(at, c.before, m.Place, false)
	}
	for _, m := range two {
		if others := left[m.Name]; len(others) > 0 && others[0].Start <= m.Start {
			left[m.Name] = others[1:]
			c.one(append(path[:len(path):len(path)], jsonpath.Step{Name: m.Name, Index: -1}), c.after, m.Place, true)
		}
	}
}

// across reports whether something hidden goes over the edge of a member: the
// value that has them is then shown as a whole.
func across(v View, p jsonpath.Place, children []jsonpath.Child) bool {
	at := p.Start
	for _, c := range children {
		if v.Hides(at, c.Start) {
			return true
		}
		at = c.End
	}
	return v.Hides(at, p.End)
}

// items compares two arrays. Those equal at both ends are set aside, so that one
// more item does not change all the others.
func (c *comparison) items(path []jsonpath.Step, one, two []jsonpath.Child, depth int) {
	same := func(i, j int) bool {
		return sameValue(c.a[one[i].Start:one[i].End], c.b[two[j].Start:two[j].End])
	}
	start, end := 0, 0
	for start < min(len(one), len(two)) && same(start, start) {
		start++
	}
	for end < min(len(one), len(two))-start && same(len(one)-1-end, len(two)-1-end) {
		end++
	}
	for i := start; i < max(len(one), len(two))-end; i++ {
		at := append(path[:len(path):len(path)], jsonpath.Step{Index: i})
		switch {
		case i < len(one)-end && i < len(two)-end:
			c.values(at, one[i].Place, two[i].Place, depth+1)
		case i < len(one)-end:
			c.one(at, c.before, one[i].Place, false)
		default:
			c.one(at, c.after, two[i].Place, true)
		}
	}
}

func (c *comparison) one(path []jsonpath.Step, of View, p jsonpath.Place, added bool) {
	value := cut(string(of.Text(p.Start, p.End)), 0)
	if added {
		c.add(path, nil, &value)
	} else {
		c.add(path, &value, nil)
	}
}

func (c *comparison) add(path []jsonpath.Step, before, after *string) {
	c.all = append(c.all, Difference{Where: jsonpath.String(path), path: path, Before: before, After: after})
}

// sameValue ignores the blanks between values.
func sameValue(a, b []byte) bool {
	return bytes.Equal(a, b) || bytes.Equal(compact(a), compact(b))
}

func compact(value []byte) []byte {
	out := make([]byte, 0, len(value))
	quoted := false
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case quoted && c == '\\' && i+1 < len(value):
			out = append(out, c)
			i++
			c = value[i]
		case c == '"':
			quoted = !quoted
		case !quoted && (c == ' ' || c == '\t' || c == '\r' || c == '\n'):
			continue
		}
		out = append(out, c)
	}
	return out
}

// Text returns the text of a page, one line for each piece.
func Text(page []byte) []string {
	var lines []string
	z := html.NewTokenizer(bytes.NewReader(page))
	hidden := ""
	for {
		switch z.Next() {
		case html.ErrorToken:
			return lines
		case html.StartTagToken:
			if name, _ := z.TagName(); string(name) == "script" || string(name) == "style" {
				hidden = string(name)
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); string(name) == hidden {
				hidden = ""
			}
		case html.TextToken:
			if text := strings.Join(strings.Fields(string(z.Text())), " "); text != "" && hidden == "" {
				lines = append(lines, text)
			}
		}
	}
}

func byLine(a, b []string) []Difference {
	start, end := 0, 0
	for start < min(len(a), len(b)) && a[start] == b[start] {
		start++
	}
	for end < min(len(a), len(b))-start && a[len(a)-1-end] == b[len(b)-1-end] {
		end++
	}
	var all []Difference
	for _, h := range hunks(a[start:len(a)-end], b[start:len(b)-end]) {
		all = append(all, lines(start+h.a0, a[start+h.a0:start+h.a1], b[start+h.b0:start+h.b1]))
	}
	return all
}

// lines is the difference between lines of the first body, from start, and those
// that take their place.
func lines(start int, first, then []string) Difference {
	d := Difference{start: start, first: first, then: then, Where: fmt.Sprintf("line %d", start+1)}
	if len(first) > 1 {
		d.Where = fmt.Sprintf("lines %d to %d", start+1, start+len(first))
	}
	before, after := strings.Join(first, "\n"), strings.Join(then, "\n")
	switch {
	case len(first) == 0:
		after = cut(after, 0)
		d.Where = fmt.Sprintf("before line %d", start+1)
		d.After = &after
	case len(then) == 0:
		before = cut(before, 0)
		d.Before = &before
	default:
		before, after = around(before, after)
		d.Before, d.After = &before, &after
	}
	return d
}

const (
	// shown is how much of a value is given, and context how much of what is the
	// same comes before what differs.
	shown   = 160
	context = 30
)

// around cuts two values that differ to the place where they do.
func around(a, b string) (string, string) {
	from := firstDifference([]byte(a), []byte(b))
	if from < 0 || len(a) <= shown && len(b) <= shown {
		from = 0
	}
	from = max(0, from-context)
	return cut(a, from), cut(b, from)
}

func cut(s string, from int) string {
	for from > 0 && from < len(s) && !utf8.RuneStart(s[from]) {
		from--
	}
	from = min(from, len(s))
	before, after := "", ""
	if from > 0 {
		before = "..."
	}
	s = s[from:]
	if len(s) > shown {
		end := shown
		for end > 1 && !utf8.RuneStart(s[end]) {
			end--
		}
		after = fmt.Sprintf("...(%d more bytes)", len(s)-end)
		s = s[:end]
	}
	return before + s + after
}

// A hunk is lines of a replaced by lines of b.
type hunk struct{ a0, a1, b0, b1 int }

// maxEdits bounds the search of the smallest difference. Past it, the whole is
// one difference.
const maxEdits = 1000

// hunks finds the smallest difference between two lists of lines, with the
// algorithm of Myers.
func hunks(a, b []string) []hunk {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	if len(a) == 0 || len(b) == 0 {
		return []hunk{{0, len(a), 0, len(b)}}
	}
	limit := min(len(a)+len(b), maxEdits)
	furthest := make([]int, 2*limit+3)
	var trace [][]int
	found := -1
search:
	for d := 0; d <= limit; d++ {
		trace = append(trace, append([]int(nil), furthest[limit+1-d:limit+2+d]...))
		for k := -d; k <= d; k += 2 {
			x := 0
			if k == -d || k != d && furthest[limit+k] < furthest[limit+2+k] {
				x = furthest[limit+2+k]
			} else {
				x = furthest[limit+k] + 1
			}
			for x < len(a) && x-k >= 0 && x-k < len(b) && a[x] == b[x-k] {
				x++
			}
			furthest[limit+1+k] = x
			if x >= len(a) && x-k >= len(b) {
				found = d
				break search
			}
		}
	}
	if found < 0 {
		return []hunk{{0, len(a), 0, len(b)}}
	}
	// Back from the end, each step is one line of a or of b.
	var all []hunk
	add := func(a0, a1, b0, b1 int) {
		if n := len(all); n > 0 && all[n-1].a0 == a1 && all[n-1].b0 == b1 {
			all[n-1].a0, all[n-1].b0 = a0, b0
			return
		}
		all = append(all, hunk{a0, a1, b0, b1})
	}
	x, y := len(a), len(b)
	for d := found; d > 0; d-- {
		// trace[d] is what was known before the step d: the diagonals from -d to d.
		at := func(k int) int { return trace[d][k+d] }
		k := x - y
		var before int
		if k == -d || k != d && at(k-1) < at(k+1) {
			before = k + 1
		} else {
			before = k - 1
		}
		fromX := at(before)
		fromY := fromX - before
		if before == k+1 {
			add(fromX, fromX, fromY, fromY+1)
		} else {
			add(fromX, fromX+1, fromY, fromY)
		}
		x, y = fromX, fromY
	}
	for i, j := 0, len(all)-1; i < j; i, j = i+1, j-1 {
		all[i], all[j] = all[j], all[i]
	}
	return all
}
