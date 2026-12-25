package edit

import (
	"bytes"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

func unquote(value []byte) (string, error) {
	s, err := jsontext.AppendUnquote(nil, value)
	return string(s), err
}

func quote(b []byte, s string) ([]byte, error) {
	out, err := jsontext.AppendQuote(b, s)
	if err != nil {
		return nil, fmt.Errorf("the name %q is not valid UTF-8, which JSON needs", s)
	}
	return out, nil
}

// rootName is the element around a body that had none.
const rootName = "root"

// predefined are the entities that every document has.
var predefined = map[string]bool{"lt": true, "gt": true, "amp": true, "apos": true, "quot": true}

// readXML reads a document without ever replacing an entity by what it stands
// for: the body may be an attack on its target, and not on us.
func (d *draft) readXML(content []byte) (*node, error) {
	decoder := xml.NewDecoder(bytes.NewReader(content))
	decoder.CharsetReader = func(_ string, input io.Reader) (io.Reader, error) { return input, nil }
	// An entity of the document leaves a mark, taken out below.
	mark := "\uE000" + rand.Text() + "\uE001"
	decoder.Entity = map[string]string{}
	for rest := content; ; {
		at := bytes.IndexByte(rest, '&')
		if at < 0 {
			break
		}
		rest = rest[at+1:]
		if name, _, found := bytes.Cut(rest[:min(len(rest), 200)], []byte(";")); found && !predefined[string(name)] {
			decoder.Entity[string(name)] = mark
		}
	}
	type element struct {
		*node
		name string
		text strings.Builder
	}
	var root *node
	rootElement := ""
	var stack []*element
	lost := map[string]bool{}
	lose := func(path, what string) {
		if !lost[path+what] {
			lost[path+what] = true
			d.lose(path, "%s", what)
		}
	}
	path := func() string {
		var names []string
		for _, e := range stack[min(1, len(stack)):] {
			names = append(names, e.name)
		}
		return strings.Join(names, ".")
	}
	clean := func(s string) string {
		if strings.Contains(s, mark) {
			lose(path(), "an entity is dropped")
			s = strings.ReplaceAll(s, mark, "")
		}
		return s
	}
	for {
		at := decoder.InputOffset()
		token, err := decoder.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("the body is not XML at offset %d: %w", decoder.InputOffset(), err)
		}
		switch t := token.(type) {
		case xml.StartElement:
			name := qualified(t.Name)
			if len(stack) == 0 && root != nil {
				return nil, fmt.Errorf("the body is not XML at offset %d: it has a second root element", at)
			}
			if len(stack) >= maxDepth {
				return nil, fmt.Errorf("the body has more than %d nested elements, at offset %d", maxDepth, at)
			}
			e := &element{node: &node{kind: object}, name: name}
			stack = append(stack, e)
			for _, a := range t.Attr {
				e.children = append(e.children, &node{kind: text, name: "@" + qualified(a.Name), text: clean(a.Value)})
				lose(pathOf(path(), "@"+qualified(a.Name)), "it was an attribute")
			}
		case xml.EndElement:
			if len(stack) == 0 || stack[len(stack)-1].name != qualified(t.Name) {
				return nil, fmt.Errorf("the body is not XML at offset %d: </%s> closes nothing", at, qualified(t.Name))
			}
			e := stack[len(stack)-1]
			done := e.node
			switch content := e.text.String(); {
			case len(e.children) == 0:
				done = &node{kind: text, text: content}
			case strings.TrimSpace(content) != "":
				lose(path(), "its text beside other elements is named #text")
				done.children = append(done.children, &node{kind: text, name: "#text", text: strings.TrimSpace(content)})
			}
			done.repeat()
			if stack = stack[:len(stack)-1]; len(stack) == 0 {
				root, rootElement = done, e.name
				continue
			}
			done.name = e.name
			parent := stack[len(stack)-1]
			parent.children = append(parent.children, done)
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].text.WriteString(clean(string(t)))
			} else if len(bytes.TrimSpace(t)) > 0 {
				return nil, fmt.Errorf("the body is not XML at offset %d: it has text out of the root element", at)
			}
		case xml.Comment:
			lose("", "the comments are dropped")
		case xml.Directive:
			lose("", "the document type is dropped, with its entities")
		}
	}
	if root == nil || len(stack) > 0 {
		return nil, fmt.Errorf("the body is not XML: it ends before its root element does, at offset %d", len(content))
	}
	if rootElement != rootName {
		d.lose("", "the name of the root element, %q, is dropped", rootElement)
	}
	return root, nil
}

// repeat makes an array of the elements with the same name.
func (n *node) repeat() {
	if n.kind != object {
		return
	}
	var children []*node
	places := map[string]int{}
	for _, c := range n.children {
		at, seen := places[c.name]
		if !seen {
			places[c.name] = len(children)
			children = append(children, c)
			continue
		}
		first := children[at]
		if first.kind != array {
			first = &node{kind: array, name: c.name, children: []*node{first}}
			children[at] = first
		}
		first.children = append(first.children, c)
	}
	n.children = children
}

func qualified(n xml.Name) string {
	if n.Space != "" {
		return n.Space + ":" + n.Local
	}
	return n.Local
}

func (d *draft) writeXML(root *node) ([]byte, error) {
	d.lose("", "the types are plain text, and the document is in an element named %s", rootName)
	b := []byte(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	if root.kind == array {
		d.lose("", "the items of the array are elements named item")
		root = &node{kind: object, children: []*node{{kind: array, name: "item", children: root.children}}}
	}
	return d.writeElement(b, root, rootName, ""), nil
}

func (d *draft) writeElement(b []byte, n *node, name, path string) []byte {
	if n.kind == array {
		if len(n.children) == 0 {
			d.lose(path, "it is an empty array, and has no element")
		}
		for _, c := range n.children {
			if c.kind == array { // two levels need two elements
				c = &node{kind: object, children: []*node{{kind: array, name: "item", children: c.children}}}
			}
			b = d.writeElement(b, c, name, path)
		}
		return b
	}
	b = append(b, "<"+name+">"...)
	switch n.kind {
	case object:
		for _, c := range n.children {
			at := pathOf(path, c.name)
			element := elementName(c.name)
			if element != c.name {
				d.lose(at, "its name is no element name: it is %s", element)
			}
			b = d.writeElement(b, c, element, at)
		}
	case null:
		d.lose(path, "null is an empty element")
	default:
		var out bytes.Buffer
		xml.EscapeText(&out, []byte(d.readable(n, path, isXMLText))) // a buffer cannot fail
		b = append(b, out.Bytes()...)
	}
	return append(b, "</"+name+">"...)
}

func isXMLText(s string) bool {
	return utf8.ValidString(s) && !slices.ContainsFunc([]rune(s), func(r rune) bool {
		return r < ' ' && r != '\t' && r != '\n' && r != '\r' || r == 0xFFFE || r == 0xFFFF
	})
}

// elementName writes a name that any XML parser accepts.
func elementName(name string) string {
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-.", r) {
			return r
		}
		return '_'
	}, name)
	if safe == "" || strings.ContainsRune("0123456789-.", rune(safe[0])) {
		safe = "_" + safe
	}
	return safe
}
