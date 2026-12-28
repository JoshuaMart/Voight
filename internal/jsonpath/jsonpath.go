// Package jsonpath finds values in a JSON document by a path such as
// user.roles[0] or ["a.b"].c, with their place in the bytes. It accepts what
// parsers disagree on, such as duplicate names, and gives every match.
package jsonpath

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// A Step is the name of a member, or the index of an item when Index is not
// negative.
type Step struct {
	Name  string
	Index int
}

// Parse reads a path. An empty one, or $, is the whole document. A name may start
// with $, as $where does.
func Parse(path string) ([]Step, error) {
	var steps []Step
	rest := path
	if after, marked := strings.CutPrefix(path, "$"); marked && (after == "" || after[0] == '.' || after[0] == '[') {
		rest = after
	}
	rest = strings.TrimPrefix(rest, ".")
	for rest != "" {
		malformed := fmt.Errorf("the JSON path is malformed at %q", rest)
		switch {
		case strings.HasPrefix(rest, `["`):
			quoted, err := strconv.QuotedPrefix(rest[1:])
			if err != nil || !strings.HasPrefix(rest[1+len(quoted):], "]") {
				return nil, malformed
			}
			name, _ := strconv.Unquote(quoted)
			steps, rest = append(steps, Step{Name: name, Index: -1}), rest[len(quoted)+2:]
		case rest[0] == '[':
			digits, after, found := strings.Cut(rest[1:], "]")
			n, err := strconv.ParseUint(digits, 10, 31)
			if !found || err != nil {
				return nil, malformed
			}
			steps, rest = append(steps, Step{Index: int(n)}), after
		default:
			end := strings.IndexAny(rest, ".[")
			if end < 0 {
				end = len(rest)
			}
			if end == 0 {
				return nil, malformed
			}
			steps, rest = append(steps, Step{Name: rest[:end], Index: -1}), rest[end:]
		}
		rest = strings.TrimPrefix(rest, ".")
	}
	return steps, nil
}

// String writes steps as a path that [Parse] reads.
func String(steps []Step) string {
	var b strings.Builder
	for _, s := range steps {
		switch {
		case s.Index >= 0:
			fmt.Fprintf(&b, "[%d]", s.Index)
		case s.Name == "" || strings.ContainsAny(s.Name, ".[]\"$ \t\r\n"):
			b.WriteString("[" + strconv.Quote(s.Name) + "]")
		default:
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			b.WriteString(s.Name)
		}
	}
	if b.Len() == 0 {
		return "$"
	}
	return b.String()
}

// A Place is where a value is.
type Place struct {
	// Start and End hold the value. From is where its member starts, the name
	// included, and equals Start for an item.
	From, Start, End int
	// Before is the end of the value before it in the same object or array, and
	// After the start of the next member. They are negative when there is none.
	Before, After int
}

// lenient accepts what a target may.
var lenient = []jsontext.Options{jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)}

// Check reports why a document is not JSON, with the offset.
func Check(document []byte) error {
	d := jsontext.NewDecoder(bytes.NewBuffer(document), lenient...)
	if _, err := d.ReadValue(); err != nil {
		return syntax(err)
	}
	if rest := bytes.TrimLeft(document[d.InputOffset():], " \t\r\n"); len(rest) > 0 {
		return fmt.Errorf("the body is not JSON: more data after the value, at offset %d", len(document)-len(rest))
	}
	return nil
}

func syntax(err error) error {
	var bad *jsontext.SyntacticError
	if errors.As(err, &bad) {
		return fmt.Errorf("the body is not JSON at offset %d: %w", bad.ByteOffset, bad.Err)
	}
	return fmt.Errorf("the body is not JSON: %w", err)
}

// Find returns every value at a path. An object with a name several times has
// several. The error says how far the path goes.
func Find(document []byte, steps []Step) ([]Place, error) {
	if err := Check(document); err != nil {
		return nil, err
	}
	start := len(document) - len(bytes.TrimLeft(document, " \t\r\n"))
	all := []Place{{From: start, Start: start, End: len(bytes.TrimRight(document, " \t\r\n")), Before: -1, After: -1}}
	for i, step := range steps {
		var next []Place
		var problem error
		for _, p := range all {
			children, err := Children(document, p)
			if err == nil {
				children, err = step.pick(document[p.Start], children)
			}
			if err != nil {
				problem = fmt.Errorf("%w, after %q", err, String(steps[:i]))
			}
			for _, c := range children {
				next = append(next, c.Place)
			}
		}
		if len(next) == 0 {
			return nil, problem
		}
		all = next
	}
	return all, nil
}

func (s Step) pick(kind byte, children []Child) ([]Child, error) {
	switch {
	case kind != '{' && kind != '[':
		return nil, errors.New("not an object nor an array")
	case kind == '{' && s.Index >= 0:
		return nil, errors.New("an object, not an array")
	case kind == '[' && s.Index < 0:
		return nil, errors.New("an array: give an index such as [0]")
	case kind == '[' && s.Index >= len(children):
		return nil, fmt.Errorf("an array of %d items", len(children))
	case kind == '[':
		return children[s.Index : s.Index+1], nil
	}
	var found []Child
	for _, c := range children {
		if c.Name == s.Name {
			found = append(found, c)
		}
	}
	if len(found) == 0 {
		return nil, &NoField{Name: s.Name, Children: children}
	}
	return found, nil
}

// A NoField is the error of a name that an object has not. Its text does not give the
// names that are there: they may be secrets, which only the caller knows.
type NoField struct {
	Name     string
	Children []Child
}

func (e *NoField) Error() string { return "no field named " + strconv.Quote(e.Name) }

// A Child is a member of an object, or an item of an array, without a name.
type Child struct {
	Name string
	Place
}

// Children returns those of the value at a place, in their order. A value that is
// neither an object nor an array has none.
func Children(document []byte, p Place) ([]Child, error) {
	value := document[p.Start:p.End]
	if len(value) == 0 || value[0] != '{' && value[0] != '[' {
		return nil, nil
	}
	d := jsontext.NewDecoder(bytes.NewBuffer(value), lenient...)
	if _, err := d.ReadToken(); err != nil {
		return nil, syntax(err)
	}
	var all []Child
	read := func() (raw []byte, start, end int, err error) {
		raw, err = d.ReadValue()
		end = p.Start + int(d.InputOffset())
		return raw, end - len(raw), end, err
	}
	for before := -1; d.PeekKind() != '}' && d.PeekKind() != ']'; {
		var c Child
		raw, start, end, err := read()
		if err != nil {
			return nil, syntax(err)
		}
		c.Place = Place{From: start, Start: start, End: end, Before: before, After: -1}
		if value[0] == '{' {
			name, _ := jsontext.AppendUnquote(nil, raw) // the best it can, for invalid text
			c.Name = string(name)
			if _, c.Start, c.End, err = read(); err != nil {
				return nil, syntax(err)
			}
		}
		if len(all) > 0 {
			all[len(all)-1].After = c.From
		}
		before = c.End
		all = append(all, c)
	}
	return all, nil
}
