// Package compare says what differs between two bodies: by path for JSON, by the
// text for HTML, else by line. It never guesses what is noise: that is what
// differs between two sends of the same request, which the caller gives.
package compare

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"

	"github.com/JoshuaMart/voight/internal/jsonpath"
)

// How two bodies were compared.
const (
	ByPath   = "json"
	ByText   = "text"   // that of an HTML page, then its markup
	ByMarkup = "markup" // that of an HTML page whose text is the same
	ByLine   = "lines"
	ByByte   = "bytes"
	Unlike   = "unlike" // nothing in common, so nothing to list
)

// A Difference is a place where the second body is not like the first one.
type Difference struct {
	// Where is a JSON path, a line of the first body or of its text, or "markup line" for a
	// tag, a script, a style, or a comment on that line of the first body. In a long line, it
	// has the byte too, from 1.
	Where string `json:"where"`
	// Before and After are what is there, with "..." where they were cut. An
	// absent one was added or removed.
	Before *string `json:"before,omitzero"`
	After  *string `json:"after,omitzero"`

	path []jsonpath.Step
	// The lines, and where they start in the first body. A JSON value has itself.
	start       int
	first, then []line
	from        *places // of the first body
}

// InMarkup is true for what the text of a page does not show.
func (d *Difference) InMarkup() bool { return d.from != nil && d.from.markup }

// Sides are what differs, whole.
func (d *Difference) Sides() (before, after string) {
	return join(d.first), join(d.then)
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
		one, two := split(first), split(second)
		text, markup := byLine(whole(one.text), whole(two.text), &places{}), byLine(one.markup, two.markup, &one.at)
		r.How = ByMarkup
		if len(text) > 0 {
			r.How = ByText
		}
		if r.Differences = append(text, markup...); len(r.Differences) > 0 {
			return r
		}
		// Only blanks, or the way a character is written.
	} else {
		r.How = ByLine
	}
	before, after := strings.Split(string(first), "\n"), strings.Split(string(second), "\n")
	one, at := inParts(before)
	two, _ := inParts(after)
	r.Differences = byLine(one, two, at)
	if len(r.Differences) == 1 && r.Differences[0].whole(len(one)) {
		if len(before)+len(after) > fewLines {
			r.How, r.Differences = Unlike, nil
		} else {
			r.Differences = byLine(whole(before), whole(after), &places{})
		}
	}
	return r
}

// A line is one of a body, or a part of a long one.
type line struct {
	text string
	more bool // the line goes on in the next part
}

// whole makes lines that are not cut.
func whole(texts []string) []line {
	all := make([]line, len(texts))
	for i, text := range texts {
		all[i].text = text
	}
	return all
}

func join(lines []line) string {
	var b strings.Builder
	for i, l := range lines {
		b.WriteString(l.text)
		if !l.more && i < len(lines)-1 {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// places say where the lines of a body are. A body whose lines are all whole needs none.
type places struct {
	markup bool
	at     []int // the number of each one, from 1
	column []int // where a part starts in its line, from 1, or 0 for a whole line
}

// longLine is from where a line is cut to compare its parts: a script that a tool wrote on
// one line would else differ as a whole.
const longLine = 500

// inParts cuts the long lines after each character that ends something in a script, a style
// or data, so that the same text is cut at the same places in both bodies.
func inParts(texts []string) ([]line, *places) {
	at := &places{}
	var all []line
	for i, text := range texts {
		all = at.add(all, text, i+1)
	}
	return all, at
}

// add gives a line to a list, in parts when it is long.
func (p *places) add(all []line, text string, number int) []line {
	if len(text) <= longLine {
		p.at, p.column = append(p.at, number), append(p.column, 0)
		return append(all, line{text: text})
	}
	for from := 0; from < len(text); {
		end := strings.IndexAny(text[from:], ";,{}")
		if end++; end == 0 {
			end = len(text) - from
		}
		p.at, p.column = append(p.at, number), append(p.column, from+1)
		from += end
		all = append(all, line{text[from-end : from], from < len(text)})
	}
	return all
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

// SameKind reports whether the places of one mean something in the other.
func (r Result) SameKind(other Result) bool {
	page := func(how string) bool { return how == ByText || how == ByMarkup }
	return r.How == other.How || page(r.How) && page(other.How)
}

// number is a number in a text, with what may come and go with it. The digits inside a word
// are those of a token.
var number = regexp.MustCompile(`[-+]?\b[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]+)?`)

// Numbers splits the differences: those where only numbers changed, line by line, and the
// rest.
func (r Result) Numbers() (numbers, rest Result) {
	plain := func(s string) string { return strings.Join(strings.Fields(number.ReplaceAllString(s, "0")), " ") }
	numbers, rest = r, r
	numbers.Differences, rest.Differences = nil, nil
	for _, d := range r.Differences {
		if d.Before == nil || d.After == nil || !d.even() {
			rest.Differences = append(rest.Differences, d)
			continue
		}
		for i := range d.first {
			one, to := d, &rest
			if len(d.first) > 1 {
				one = lines(d.start+i, d.first[i:i+1], d.then[i:i+1], d.from)
			}
			if plain(d.first[i].text) == plain(d.then[i].text) {
				to = &numbers
			}
			to.Differences = append(to.Differences, one)
		}
	}
	return numbers, rest
}

// Without takes out what also differs between two sends of the original, and
// says where that was. What is around it stays: a document that went away is not
// the time that it had.
func (r Result) Without(noise Result) (Result, []string) {
	if !r.SameKind(noise) {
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
	noise = slices.DeleteFunc(slices.Clone(noise), func(n Difference) bool { return n.InMarkup() != d.InMarkup() })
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
		part := lines(from, d.first[from-d.start:to-d.start], d.then[from-d.start:to-d.start], d.from)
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
			one, two := string(c.before.Text(a.Start, a.End)), string(c.after.Text(b.Start, b.End))
			before, after := around(one, two)
			c.add(path, &before, &after)
			d := &c.all[len(c.all)-1]
			d.first, d.then = []line{{text: one}}, []line{{text: two}}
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

// pieces are the two sides of a page: the text that is read, one line for each piece, and
// the rest, which is its tags, comments, and the lines of its scripts and styles.
type pieces struct {
	text   []string
	markup []line
	at     places // of the markup
}

func split(page []byte) *pieces {
	p := &pieces{at: places{markup: true}}
	tag := func(raw string, number int) {
		p.markup = append(p.markup, line{text: raw})
		p.at.at, p.at.column = append(p.at.at, number), append(p.at.column, 0)
	}
	z := html.NewTokenizer(bytes.NewReader(page))
	hidden, number := "", 1
	for {
		kind := z.Next()
		raw := string(z.Raw()) // before the name of the tag, which is put in lower case there
		first := number
		number += strings.Count(raw, "\n")
		switch kind {
		case html.ErrorToken:
			if raw != "" { // a tag without its end
				tag(raw, first)
			}
			return p
		case html.TextToken:
			if hidden != "" {
				for i, one := range strings.Split(raw, "\n") {
					if one = strings.TrimSpace(one); one != "" {
						p.markup = p.at.add(p.markup, one, first+i)
					}
				}
			} else if text := strings.Join(strings.Fields(string(z.Text())), " "); text != "" {
				p.text = append(p.text, text)
			}
			continue
		case html.StartTagToken:
			if name, _ := z.TagName(); string(name) == "script" || string(name) == "style" {
				hidden = string(name)
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); string(name) == hidden {
				hidden = ""
			}
		}
		tag(raw, first)
	}
}

// byLine compares two lists of lines. from says where those of the first one are.
func byLine(a, b []line, from *places) []Difference {
	start, end := 0, 0
	for start < min(len(a), len(b)) && a[start] == b[start] {
		start++
	}
	for end < min(len(a), len(b))-start && a[len(a)-1-end] == b[len(b)-1-end] {
		end++
	}
	var all []Difference
	for _, h := range hunks(a[start:len(a)-end], b[start:len(b)-end]) {
		all = append(all, lines(start+h.a0, a[start+h.a0:start+h.a1], b[start+h.b0:start+h.b1], from))
	}
	return all
}

// lines is the difference between lines of the first body, from start, and those
// that take their place.
func lines(start int, first, then []line, at *places) Difference {
	what, where := "line", "before"
	if at.markup {
		what = "markup line"
	}
	if at.markup && start >= len(at.at) {
		where = "after" // the last one
	}
	place := func(i int) (number, column int) {
		switch last := len(at.at) - 1; {
		case i <= last:
			return at.at[i], at.column[i]
		case last < 0 && !at.markup:
			return i + 1, 0
		case last < 0:
			return 1, 0
		case at.markup:
			return at.at[last], at.column[last]
		default:
			return at.at[last] + 1, 0
		}
	}
	from, column := place(start)
	to, _ := place(max(start, start+len(first)-1))
	one := fmt.Sprintf("%s %d", what, from)
	if column > 0 {
		one += fmt.Sprintf(", byte %d", column)
	}
	d := Difference{start: start, first: first, then: then, from: at, Where: one}
	if to > from {
		d.Where = fmt.Sprintf("%ss %d to %d", what, from, to)
	}
	before, after := join(first), join(then)
	switch {
	case len(first) == 0:
		after = cut(after, 0)
		d.Where = where + " " + one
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
func hunks[Line comparable](a, b []Line) []hunk {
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
