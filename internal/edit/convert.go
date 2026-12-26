package edit

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/jsonpath"
)

// The formats of a body.
const (
	kindForm      = "form"
	kindJSON      = "json"
	kindMultipart = "multipart"
	kindXML       = "xml"
)

func (r *request) contentType() string {
	if types := r.Lookup("Content-Type"); len(types) > 0 {
		return types[0].Value.String()
	}
	return ""
}

// kind tells the format of the body, empty when nothing says it.
func (r *request) kind(content []byte) string {
	full := strings.ToLower(r.contentType())
	name, _, _ := strings.Cut(full, ";")
	switch name = strings.TrimSpace(name); {
	case strings.HasSuffix(name, "json"):
		return kindJSON
	case name == "application/x-www-form-urlencoded":
		return kindForm
	case strings.HasPrefix(name, "multipart/"):
		return kindMultipart
	case strings.HasSuffix(name, "xml"):
		return kindXML
	case name != "" && name != "text/plain":
		return ""
	}
	switch start := bytes.TrimLeft(content, " \t\r\n"); {
	case len(start) == 0:
		return ""
	case start[0] == '{' || start[0] == '[':
		return kindJSON
	case start[0] == '<':
		return kindXML
	case bytes.IndexByte(start, '=') > 0:
		return kindForm
	}
	return ""
}

func (d *draft) convert(e Edit) error {
	r := d.parse()
	content, err := r.content()
	if err != nil {
		return err
	}
	kind := r.kind(content)
	switch to := e.To; {
	case strings.EqualFold(to, "POST"):
		return d.toPost(r, content)
	case strings.EqualFold(to, "GET"):
		return d.toGet(r, content, kind, e)
	case to != kindForm && to != kindJSON && to != kindMultipart && to != kindXML:
		return fmt.Errorf(`"to" is "GET", "POST", "form", "json", "multipart" or "xml", not %q`, to)
	case len(content) == 0:
		return errors.New("the request has no body to convert")
	case kind == "":
		return fmt.Errorf("the format of the body is not known: its Content-Type is %q", r.contentType())
	case kind == to:
		return fmt.Errorf("the body is already in this format: %s", to)
	}
	var body []byte
	contentType := ""
	if e.To == kindForm || e.To == kindMultipart {
		fields, err := d.flat(kind, content, r.contentType(), e)
		if err != nil {
			return err
		}
		if e.To == kindMultipart {
			body, contentType = writeMultipart(fields)
		} else if body, err = d.writeForm(fields); err != nil {
			return err
		} else {
			contentType = "application/x-www-form-urlencoded"
		}
	} else {
		tree, err := d.read(kind, content, r.contentType(), e)
		if err != nil {
			return err
		}
		if e.To == kindJSON {
			contentType = "application/json"
			body, err = d.writeJSON(nil, tree, "", e.Types && kind != kindJSON)
		} else {
			contentType = "application/xml"
			body, err = d.writeXML(tree)
		}
		if err != nil {
			return err
		}
	}
	if err := d.setContentType(r, contentType); err != nil {
		return err
	}
	encodings := map[string]string{kindForm: "u", kindJSON: "j", kindXML: "x"}
	d.setBody(r, remark(body, e.Mark, encodings[e.To], true))
	return d.save(r)
}

func (d *draft) setContentType(r *request, value string) error {
	switch types := r.Lookup("Content-Type"); {
	case len(types) > 1:
		return fmt.Errorf("%d headers are named Content-Type: remove the others first", len(types))
	case len(types) == 0:
		d.addHeader(r, "Content-Type", value, false)
	default:
		h := types[0]
		r.patch.Replace(engine.Part{Offset: h.Name.End(), Bytes: slices.Concat(h.Separator.Bytes, h.Value.Bytes)}, []byte(": "+value))
	}
	return nil
}

// toPost moves the query to a form.
func (d *draft) toPost(r *request, content []byte) error {
	if len(content) > 0 {
		return errors.New("the request has a body already: set the method instead")
	}
	path, query, _ := bytes.Cut(r.Target.Bytes, []byte("?"))
	r.patch.Replace(r.Method, []byte("POST"))
	r.patch.Replace(engine.Part{Offset: r.Target.Offset + len(path), Bytes: r.Target.Bytes[len(path):]}, nil)
	if err := d.setContentType(r, "application/x-www-form-urlencoded"); err != nil {
		return err
	}
	if len(query) == 0 && !d.listing && !d.framed && len(r.Lookup("Content-Length"))+len(r.Lookup("Transfer-Encoding")) == 0 {
		r.patch.AddHeader("Content-Length", "0")
	} else {
		d.setBody(r, query)
	}
	return d.save(r)
}

// toGet moves the fields of the body to the end of the query.
func (d *draft) toGet(r *request, content []byte, kind string, e Edit) error {
	fields := content
	if len(content) > 0 && kind != kindForm {
		if kind == "" {
			return fmt.Errorf("the format of the body is not known: its Content-Type is %q", r.contentType())
		}
		all, err := d.flat(kind, content, r.contentType(), e)
		if err != nil {
			return err
		}
		if fields, err = d.writeForm(all); err != nil {
			return err
		}
		fields = remark(fields, e.Mark, "u", true)
	} else if fields = encodeEnds(content); len(fields) != len(content) {
		d.lose("", "the body has blanks, line breaks, control characters or #, which would end the URL: they are encoded")
	}
	r.patch.Replace(r.Method, []byte("GET"))
	if len(fields) > 0 {
		before := "?"
		if at := bytes.IndexByte(r.Target.Bytes, '?'); at >= 0 {
			before = "&"
			if last := r.Target.Bytes[len(r.Target.Bytes)-1]; last == '?' || last == '&' {
				before = ""
			}
		}
		r.patch.Replace(engine.Part{Offset: r.Target.End()}, append([]byte(before), fields...))
	}
	for _, name := range []string{"Content-Type", "Content-Length", "Transfer-Encoding"} {
		for _, h := range r.Lookup(name) {
			r.patch.Replace(h.Line, nil)
		}
	}
	r.patch.Replace(r.Body, nil)
	return d.save(r)
}

// A node is a value of a body, whatever its format. The members of an object keep
// their order and their duplicates.
type node struct {
	kind     nodeKind
	name     string  // in an object
	text     string  // of a string, or the digits of a number
	children []*node // of an object or an array
	file     *file   // for a string that was a file
}

type file struct{ name, contentType string }

type nodeKind int

const (
	object nodeKind = iota
	array
	text
	number
	boolean
	null
)

// maxDepth bounds nested values.
const maxDepth = 500

func (n *node) nested() bool { return n.kind == object || n.kind == array }

func (d *draft) read(kind string, content []byte, contentType string, e Edit) (*node, error) {
	switch kind {
	case kindJSON:
		return d.readJSON(content)
	case kindXML:
		return d.readXML(content)
	}
	fields, err := d.fields(kind, content, contentType)
	if err != nil {
		return nil, err
	}
	var nodes []*node
	for _, f := range fields {
		nodes = append(nodes, &node{kind: text, name: f.name, text: f.value, file: f.file})
	}
	return d.group(nodes, e.Nested), nil
}

// flat returns the fields of a body for a format that has nothing else. Those of
// another such format stay as they are: their names, their order, and those that
// come twice.
func (d *draft) flat(kind string, content []byte, contentType string, e Edit) ([]field, error) {
	if kind == kindForm || kind == kindMultipart {
		return d.fields(kind, content, contentType)
	}
	tree, err := d.read(kind, content, contentType, e)
	if err != nil {
		return nil, err
	}
	return d.flatten(tree, e.Dots), nil
}

// fields reads a form or a multipart body.
func (d *draft) fields(kind string, content []byte, contentType string) (fields []field, err error) {
	if kind == kindMultipart {
		parts, err := parseMultipart(content, contentType)
		for _, p := range parts {
			fields = append(fields, field{name: p.name, value: string(content[p.start:p.end]), file: p.file})
		}
		return fields, err
	}
	for pair := range bytes.SplitSeq(content, []byte("&")) {
		if len(pair) == 0 {
			continue
		}
		name, value, assigned := bytes.Cut(pair, []byte("="))
		f := field{name: string(decodeQuery(name)), value: string(decodeQuery(value))}
		if !assigned {
			d.lose(f.name, "it had no = sign: it is an empty value")
		}
		fields = append(fields, f)
	}
	return fields, nil
}

// group makes one value of the fields of a form: those with the same name are an
// array.
func (d *draft) group(fields []*node, nested bool) *node {
	root := &node{kind: object}
	for _, f := range fields {
		if name := f.name; strings.ContainsAny(name, "[.") {
			if nested && root.insert(f, splitName(name)) {
				d.lose(name, "its name is read as a path")
				continue
			}
			if nested {
				d.lose(name, "its name cannot be read as a path beside the other fields: it is kept as a plain name")
			} else {
				d.lose(name, `its name is kept as it is: "nested" makes objects of it`)
			}
		}
		at := slices.IndexFunc(root.children, func(c *node) bool { return c.name == f.name })
		switch {
		case at < 0:
			root.children = append(root.children, f)
		case root.children[at].kind == array:
			root.children[at].children = append(root.children[at].children, f)
		default:
			d.lose(f.name, "the fields with this name are an array")
			root.children[at] = &node{kind: array, name: f.name, children: []*node{root.children[at], f}}
		}
	}
	return root
}

// splitName reads a[b][], a[0] or a.b.
func splitName(name string) []string {
	first, rest, _ := strings.Cut(name, "[")
	parts := strings.Split(first, ".")
	for rest != "" {
		inside, after, closed := strings.Cut(rest, "]")
		if !closed || after != "" && after[0] != '[' && after[0] != '.' {
			return nil
		}
		parts = append(parts, inside)
		if dotted, found := strings.CutPrefix(after, "."); found {
			more := splitName(dotted)
			if more == nil {
				return nil
			}
			return append(parts, more...)
		}
		rest = strings.TrimPrefix(after, "[")
	}
	if slices.Contains(parts[:1], "") || len(parts) > maxDepth {
		return nil
	}
	return parts
}

var digits = regexp.MustCompile(`^[0-9]{1,9}$`)

func isIndex(part string) bool { return part == "" || digits.MatchString(part) }

// insert puts a field at a path, and reports whether it fits with what is there.
func (n *node) insert(f *node, path []string) bool {
	if len(path) < 2 {
		return false
	}
	// Nothing changes until all is known to fit.
	at := n
	for i, part := range path {
		if at.kind == array && !isIndex(part) || at.kind != array && at.kind != object {
			return false
		}
		next := at.child(part)
		if next == nil {
			break
		}
		if i == len(path)-1 {
			return false // taken
		}
		at = next
	}
	at = n
	for i, part := range path {
		if i == len(path)-1 {
			f.name = part
			at.children = append(at.children, f)
			return true
		}
		next := at.child(part)
		if next == nil {
			next = &node{kind: object, name: part}
			if isIndex(path[i+1]) {
				next.kind = array
			}
			at.children = append(at.children, next)
		}
		at = next
	}
	return true
}

// child finds the one that a path names. In an array, [] is always a new one.
func (n *node) child(part string) *node {
	if n.kind == array && part == "" {
		return nil
	}
	for _, c := range n.children {
		if c.name == part {
			return c
		}
	}
	return nil
}

// A field is a value with a flat name.
type field struct {
	name, value string
	file        *file
}

// flatten names nested values after their path.
func (d *draft) flatten(root *node, dots bool) []field {
	var all []field
	var add func(n *node, name string, depth int)
	untyped := 0
	inside := func(name, part string) string {
		switch {
		case name == "":
			return part
		case dots:
			return name + "." + part
		}
		return name + "[" + part + "]"
	}
	add = func(n *node, name string, depth int) {
		switch n.kind {
		case object, array:
			if len(n.children) == 0 {
				d.lose(name, "it is empty, and has no field")
				return
			}
			if depth > 0 {
				d.lose(name, "it was nested: its values are fields named after their path")
			}
			simple := !slices.ContainsFunc(n.children, (*node).nested)
			for i, c := range n.children {
				switch {
				case n.kind == object:
					add(c, inside(name, c.name), depth+1)
				case simple && !dots && name != "":
					add(c, name+"[]", depth+1)
				default:
					add(c, inside(name, fmt.Sprint(i)), depth+1)
				}
			}
			return
		case null:
			d.lose(name, "null is an empty value")
		case number, boolean:
			untyped++
		}
		if name == "" {
			d.lose("", "the value had no name")
		}
		all = append(all, field{name: name, value: n.text, file: n.file})
	}
	add(root, "", 0)
	if untyped > 0 {
		d.lose("", "%d numbers or booleans are plain text", untyped)
	}
	return all
}

func (d *draft) writeForm(fields []field) ([]byte, error) {
	var b []byte
	for i, f := range fields {
		d.dropFile(f.name, f.file)
		if i > 0 {
			b = append(b, '&')
		}
		b = append(append(append(b, encodeQuery([]byte(f.name))...), '='), encodeQuery([]byte(f.value))...)
	}
	if len(b) == 0 {
		return nil, errors.New("the body has no value to put in a form")
	}
	return b, nil
}

func (d *draft) dropFile(path string, f *file) {
	if f != nil && f.name != "" {
		d.lose(path, "the name of the file, %q, is dropped", f.name)
	}
}

// readable returns a text for a format that only holds valid characters.
func (d *draft) readable(n *node, path string, holds func(string) bool) string {
	d.dropFile(path, n.file)
	if holds(n.text) {
		return n.text
	}
	d.lose(path, "it is in base64: the format cannot hold its bytes")
	return base64.StdEncoding.EncodeToString([]byte(n.text))
}

func pathOf(path string, part string) string {
	if path == "" {
		return part
	}
	return path + "." + part
}

// typeOf reads the content type of a multipart body.
func boundary(contentType string) (string, error) {
	_, params, err := mime.ParseMediaType(contentType)
	if params["boundary"] == "" {
		return "", fmt.Errorf("the Content-Type %q has no boundary: %w", contentType, errors.Join(err, errNoBoundary))
	}
	return params["boundary"], nil
}

var errNoBoundary = errors.New("nothing separates the parts")

func (d *draft) readJSON(content []byte) (*node, error) {
	places, err := jsonpath.Find(content, nil)
	if err != nil {
		return nil, err
	}
	return d.readValue(content, places[0], "", 0)
}

func (d *draft) readValue(document []byte, p jsonpath.Place, path string, depth int) (*node, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("the body has more than %d nested values, at offset %d", maxDepth, p.Start)
	}
	value := document[p.Start:p.End]
	switch value[0] {
	case '{', '[':
		children, err := jsonpath.Children(document, p)
		if err != nil {
			return nil, err
		}
		n := &node{kind: object}
		if value[0] == '[' {
			n.kind = array
		}
		for i, c := range children {
			part := c.Name
			if n.kind == array {
				part = fmt.Sprint(i)
			}
			child, err := d.readValue(document, c.Place, pathOf(path, part), depth+1)
			if err != nil {
				return nil, err
			}
			child.name = c.Name
			n.children = append(n.children, child)
		}
		return n, nil
	case '"':
		s, err := unquote(value)
		if err != nil {
			d.lose(path, "it was not valid Unicode: its characters are replaced")
		}
		return &node{kind: text, text: s}, nil
	case 't', 'f':
		return &node{kind: boolean, text: string(value)}, nil
	case 'n':
		return &node{kind: null}, nil
	}
	return &node{kind: number, text: string(value)}, nil
}

var jsonNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?$`)

func (d *draft) writeJSON(b []byte, n *node, path string, types bool) ([]byte, error) {
	var err error
	switch n.kind {
	case object, array:
		opening, closing := byte('{'), byte('}')
		if n.kind == array {
			opening, closing = '[', ']'
		}
		b = append(b, opening)
		for i, c := range n.children {
			if i > 0 {
				b = append(b, ',')
			}
			part := c.name
			if n.kind == object {
				if b, err = quote(b, c.name); err != nil {
					return nil, err
				}
				b = append(b, ':')
			} else {
				part = fmt.Sprint(i)
			}
			if b, err = d.writeJSON(b, c, pathOf(path, part), types); err != nil {
				return nil, err
			}
		}
		return append(b, closing), nil
	case null:
		return append(b, "null"...), nil
	case number, boolean:
		return append(b, n.text...), nil
	}
	if types && n.file == nil && (n.text == "true" || n.text == "false" || jsonNumber.MatchString(n.text)) {
		return append(b, n.text...), nil
	}
	return quote(b, d.readable(n, path, utf8.ValidString))
}
