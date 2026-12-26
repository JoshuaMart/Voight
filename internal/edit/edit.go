// Package edit changes a request on its bytes: what an edit does not name stays
// as it was. It also rewrites a body in another format, and says what is lost.
package edit

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/jsonpath"
)

// An Edit is one change. They apply in order, each on what the one before left.
type Edit struct {
	// Op is "set", "add", "remove" or "convert".
	Op string `json:"op"`
	// Part is "method", "path", "query", "header", "cookie", "form" for a field of a
	// form, multipart or not, "json" for a value in a JSON body, or "body".
	Part string `json:"part,omitzero"`
	// Name is that of the parameter, the header, the cookie or the field, or the
	// path of the JSON value, such as user.roles[0].
	Name string `json:"name,omitzero"`
	// Index picks one of those with the same name, from 0, and All takes them all.
	Index *int `json:"index,omitzero"`
	All   bool `json:"all,omitzero"`
	// Find keeps the change to this text in a path, a header, or a body.
	Find string `json:"find,omitzero"`
	// Value is a string, or any JSON for a JSON value. Base64 has bytes that are not
	// valid UTF-8.
	Value  jsontext.Value `json:"value,omitzero"`
	Base64 []byte         `json:"base64,omitzero"`
	// Raw puts the value as given, not encoded for its place.
	Raw bool `json:"raw,omitzero"`

	// To is what to convert to: "GET" or "POST", which moves the parameters, or
	// "form", "json", "multipart" or "xml" for the body.
	To string `json:"to,omitzero"`
	// Types gives numbers and booleans of a form their JSON type, and Nested makes
	// objects and arrays of names such as a[b], a[] and a.b.
	Types  bool `json:"types,omitzero"`
	Nested bool `json:"nested,omitzero"`
	// Dots writes nested values as a.b=1 in a form, and not as a[b]=1.
	Dots bool `json:"dots,omitzero"`

	// Mark, from [NewMark], makes the values of the names be encoded like the rest of
	// the value. Without it, they go in as they are.
	Mark string `json:"-"`
}

// A Loss is what a conversion could not keep.
type Loss struct {
	Field string `json:"field,omitzero"`
	What  string `json:"what"`
}

// A Hider tells which parts of a content may not be found.
type Hider func(content []byte) func(start, end int) bool

// Apply returns the request after the edits. hide may be nil. In HTTP/2 listing is
// true, and so is the form of the request, before and after.
func Apply(request []byte, listing bool, edits []Edit, hide Hider) ([]byte, []Loss, error) {
	d := &draft{raw: request, listing: listing, hide: hide}
	// The lengths are the caller's when an edit names them. Those edits come last:
	// a wrong length would hide a part of the body from the others.
	var framing []int
	for i, e := range edits {
		if e.Part == partHeader && isFraming(e.Name) {
			framing = append(framing, i)
		}
	}
	d.framed = len(framing) > 0
	apply := func(i int) error {
		if err := d.apply(edits[i]); err != nil {
			return fmt.Errorf("edit %d: %w", i+1, err)
		}
		return nil
	}
	for i := range edits {
		if !slices.Contains(framing, i) {
			if err := apply(i); err != nil {
				return nil, nil, err
			}
		}
	}
	for _, i := range framing {
		if err := apply(i); err != nil {
			return nil, nil, err
		}
	}
	return d.raw, d.losses, nil
}

const (
	partMethod = "method"
	partPath   = "path"
	partQuery  = "query"
	partHeader = "header"
	partCookie = "cookie"
	partForm   = "form"
	partJSON   = "json"
	partBody   = "body"

	opSet     = "set"
	opAdd     = "add"
	opRemove  = "remove"
	opConvert = "convert"
)

func isFraming(name string) bool {
	return strings.EqualFold(name, "Content-Length") || strings.EqualFold(name, "Transfer-Encoding")
}

// A draft is a request being changed.
type draft struct {
	raw     []byte
	listing bool
	framed  bool
	hide    Hider
	losses  []Loss
}

func (d *draft) lose(field, format string, args ...any) {
	d.losses = append(d.losses, Loss{Field: field, What: fmt.Sprintf(format, args...)})
}

// A request is a draft parsed, with a change to come.
type request struct {
	*engine.Request
	rest  []byte // what follows it, when its length says less than there is
	patch *engine.Patch
}

func (d *draft) parse() *request {
	if d.listing {
		r := engine.ParseListedRequest(d.raw, true)
		return &request{Request: r, patch: r.Patch()}
	}
	r, rest := engine.ParseRequest(d.raw)
	return &request{Request: r, rest: rest, patch: r.Patch()}
}

func (d *draft) save(r *request) error {
	out, err := r.patch.Bytes()
	if errors.Is(err, engine.ErrAmbiguousBody) {
		return errors.New("the lengths of the request contradict each other, so none can follow the body: set Content-Length or Transfer-Encoding too, or send raw bytes")
	}
	if err != nil {
		return err
	}
	d.raw = append(out, r.rest...)
	return nil
}

func (d *draft) apply(e Edit) error {
	if err := e.check(); err != nil {
		return err
	}
	if e.Op == opConvert {
		return d.convert(e)
	}
	r := d.parse()
	var err error
	switch e.Part {
	case partMethod:
		var value []byte
		if value, err = e.token("a method"); err == nil {
			r.patch.Replace(r.Method, value)
		}
	case partPath:
		err = d.path(r, e)
	case partQuery:
		err = d.query(r, e)
	case partHeader:
		err = d.header(r, e)
	case partCookie:
		err = d.cookie(r, e)
	default:
		err = d.body(r, e)
	}
	if err != nil {
		return err
	}
	return d.save(r)
}

func (e *Edit) check() error {
	if e.Op == opConvert {
		if e.To == "" || e.Part != "" || e.Name != "" || e.Find != "" || e.Value != nil || e.Base64 != nil || e.Index != nil || e.All || e.Raw {
			return errors.New(`a conversion has "to", and maybe "types", "nested" or "dots", nothing else`)
		}
		return nil
	}
	named := slices.Contains([]string{partHeader, partCookie, partForm, partJSON}, e.Part)
	known := named || slices.Contains([]string{partMethod, partPath, partQuery, partBody}, e.Part)
	whole := e.Part == partQuery && e.Name == ""
	hasValue := e.Value != nil || e.Base64 != nil
	switch {
	case e.Op != opSet && e.Op != opAdd && e.Op != opRemove:
		return fmt.Errorf(`"op" is "set", "add", "remove" or "convert", not %q`, e.Op)
	case !known:
		return fmt.Errorf(`"part" is "method", "path", "query", "header", "cookie", "form", "json" or "body", not %q`, e.Part)
	case e.To != "" || e.Types || e.Nested || e.Dots:
		return errors.New(`"to", "types", "nested" and "dots" go with a conversion`)
	case named && e.Name == "" && e.Part != partJSON:
		return fmt.Errorf("give the name of the %s", e.Part)
	case !named && !whole && e.Part != partQuery && e.Name != "":
		return fmt.Errorf("a %s has no name", e.Part)
	case (e.Part == partMethod || e.Part == partPath) && e.Op != opSet:
		return fmt.Errorf("a %s is only set", e.Part)
	case e.Op == opRemove && hasValue:
		return errors.New("a value is not removed by its text: give its name")
	case e.Op != opRemove && !hasValue:
		return errors.New("give a value")
	case e.Value != nil && e.Base64 != nil:
		return errors.New(`give "value" or "base64", not both`)
	case e.Index != nil && (e.All || *e.Index < 0):
		return errors.New("give an index from 0, or all")
	case e.Op == opAdd && (e.Index != nil || e.All || e.Find != ""):
		return errors.New("what is added has no index and replaces nothing")
	case e.Find != "" && e.Part != partPath && e.Part != partHeader && e.Part != partBody:
		return errors.New(`"find" goes with a path, a header or a body`)
	}
	return nil
}

// Text returns the value for any place but a JSON one.
func (e *Edit) Text() ([]byte, error) {
	if e.Base64 != nil {
		return e.Base64, nil
	}
	switch e.Value.Kind() {
	case '"':
		return jsontext.AppendUnquote(nil, e.Value)
	case '0':
		return bytes.TrimSpace(e.Value), nil
	}
	return nil, errors.New("the value is a string here, between quotes")
}

// token is a value that ends at a blank.
func (e *Edit) token(what string) ([]byte, error) {
	value, err := e.Text()
	if err == nil && !e.Raw && (len(value) == 0 || bytes.ContainsAny(value, " \t\r\n")) {
		err = fmt.Errorf("%s has no blank and is not empty: add raw to send it as it is", what)
	}
	return value, err
}

// pick returns which of n things with the same name an edit is about.
func (e *Edit) pick(n int, what string) ([]int, error) {
	switch {
	case e.Index != nil && *e.Index >= n:
		return nil, fmt.Errorf("%d %s: the index goes from 0 to %d", n, what, n-1)
	case e.Index != nil:
		return []int{*e.Index}, nil
	case n > 1 && !e.All:
		last := fmt.Sprintf("0 to %d", n-1)
		if n == 2 {
			last = "0 or 1"
		}
		return nil, fmt.Errorf("%d %s; give index %s, or all", n, what, last)
	}
	all := make([]int, n)
	for i := range all {
		all[i] = i
	}
	return all, nil
}

// find returns the places of a text that may be found.
func (d *draft) find(e Edit, content []byte, where string) ([]int, error) {
	hidden := func(int, int) bool { return false }
	if d.hide != nil {
		hidden = d.hide(content)
	}
	var places []int
	for at := 0; ; at += len(e.Find) {
		i := bytes.Index(content[at:], []byte(e.Find))
		if i < 0 {
			break
		}
		if at += i; !hidden(at, at+len(e.Find)) {
			places = append(places, at)
		}
	}
	if len(places) == 0 {
		return nil, fmt.Errorf("%q is not in the %s", e.Find, where)
	}
	picked, err := e.pick(len(places), fmt.Sprintf("places of the %s have %q", where, e.Find))
	for i, p := range picked {
		picked[i] = places[p]
	}
	return picked, err
}

// replaceIn puts a value in place of the text to find.
func (d *draft) replaceIn(r *request, e Edit, content engine.Part, where string, value []byte) error {
	places, err := d.find(e, content.Bytes, where)
	if err != nil {
		return err
	}
	for _, at := range places {
		r.patch.Replace(engine.Part{Offset: content.Offset + at, Bytes: content.Bytes[at : at+len(e.Find)]}, value)
	}
	return nil
}

func (d *draft) path(r *request, e Edit) error {
	value, err := e.Text()
	if err != nil {
		return err
	}
	path := r.Target
	if end := bytes.IndexByte(path.Bytes, '?'); end >= 0 {
		path.Bytes = path.Bytes[:end]
	}
	if !e.Raw {
		if bytes.IndexByte(value, '?') >= 0 {
			return errors.New("a path has no query: set the parameters with the part query, or add raw")
		}
		value = encodePath(value)
	}
	if e.Find != "" {
		return d.replaceIn(r, e, path, partPath, value)
	}
	r.patch.Replace(path, value)
	return nil
}

func (d *draft) query(r *request, e Edit) error {
	path, query, found := bytes.Cut(r.Target.Bytes, []byte("?"))
	at := r.Target.Offset + len(path)
	mark := engine.Part{Offset: at, Bytes: r.Target.Bytes[len(path):]} // the ? included
	if e.Name == "" {
		value, err := []byte(nil), error(nil)
		if e.Op != opRemove {
			if value, err = e.token("a query"); err != nil {
				return err
			}
		}
		switch {
		case e.Op == opRemove && !found:
			return errors.New("the request has no query")
		case e.Op == opRemove:
		case e.Op == opAdd && found:
			value = append(append(bytes.Clone(mark.Bytes), '&'), value...)
		default:
			value = append([]byte("?"), value...)
		}
		r.patch.Replace(mark, value)
		return nil
	}
	if e.Op == opAdd && !found {
		name, value, err := e.pair()
		if err != nil {
			return err
		}
		r.patch.Replace(mark, slices.Concat([]byte("?"), name, []byte("="), value))
		return nil
	}
	changed, err := d.pairs(&e, query, "parameters")
	if err != nil {
		return err
	}
	if len(changed) == 0 && e.Op == opRemove {
		r.patch.Replace(mark, nil)
		return nil
	}
	r.patch.Replace(engine.Part{Offset: at + 1, Bytes: query}, changed)
	return nil
}

// pair writes the name and the value of a parameter or of a field.
func (e *Edit) pair() (name, value []byte, err error) {
	if value, err = e.Text(); err != nil {
		return nil, nil, err
	}
	name = []byte(e.Name)
	if !e.Raw {
		name, value = encodeQuery(remark(name, e.Mark, "u", false)), encodeQuery(remark(value, e.Mark, "u", false))
	}
	return name, value, nil
}

// A span is a range of bytes.
type span struct{ start, end int }

// pairs applies an edit to name=value pairs between ampersands. A name that is a
// piece of a hidden value is not one.
func (d *draft) pairs(e *Edit, all []byte, what string) ([]byte, error) {
	var given, value []byte
	var err error
	if e.Op != opRemove {
		if given, value, err = e.pair(); err != nil {
			return nil, err
		}
	}
	if e.Op == opAdd {
		if len(all) > 0 && all[len(all)-1] != '&' {
			all = append(bytes.Clone(all), '&')
		}
		return slices.Concat(all, given, []byte("="), value), nil
	}
	hidden := func(int, int) bool { return false }
	if d.hide != nil {
		hidden = d.hide(all)
	}
	var found []span
	var names []string
	for start := 0; start <= len(all); {
		end := len(all)
		if i := bytes.IndexByte(all[start:], '&'); i >= 0 {
			end = start + i
		}
		name, _, _ := bytes.Cut(all[start:end], []byte("="))
		if len(name) > 0 && hidden(start, start+len(name)) {
			start = end + 1
			continue
		}
		if string(name) == e.Name || string(decodeQuery(name)) == e.Name {
			found = append(found, span{start, end})
		} else if end > start {
			names = append(names, string(decodeQuery(name)))
		}
		start = end + 1
	}
	if len(found) == 0 {
		return nil, noneNamed(what, e.Name, names)
	}
	picked, err := e.pick(len(found), fmt.Sprintf("%s are named %q", what, e.Name))
	if err != nil {
		return nil, err
	}
	out := bytes.Clone(all)
	for _, i := range slices.Backward(picked) {
		s := found[i]
		if e.Op == opRemove {
			switch { // with one of the ampersands beside
			case s.end < len(out):
				s.end++
			case s.start > 0:
				s.start--
			}
			out = slices.Delete(out, s.start, s.end)
			continue
		}
		if at := bytes.IndexByte(all[s.start:s.end], '='); at >= 0 {
			out = slices.Replace(out, s.start+at+1, s.end, value...)
		} else {
			out = slices.Insert(out, s.end, append([]byte("="), value...)...)
		}
	}
	return out, nil
}

// noneNamed says what there is instead.
func noneNamed(what, name string, names []string) error {
	const most = 20
	slices.Sort(names)
	names = slices.Compact(names)
	there := "there is none"
	if len(names) > most {
		there = fmt.Sprintf("there are %q and %d more", names[:most], len(names)-most)
	} else if len(names) > 0 {
		there = fmt.Sprintf("there are %q", names)
	}
	return fmt.Errorf("none of the %s is named %q: %s", what, name, there)
}

func (d *draft) header(r *request, e Edit) error {
	var value []byte
	var err error
	if e.Op != opRemove {
		if value, err = e.Text(); err != nil {
			return err
		}
		if !e.Raw && bytes.ContainsAny(append([]byte(e.Name), value...), "\r\n") {
			return errors.New("a header has no line break: add raw to send it as it is")
		}
	}
	if e.Op == opAdd {
		d.addHeader(r, e.Name, string(value), e.Raw)
		return nil
	}
	found := r.Lookup(e.Name)
	if d.listing && len(found) == 0 && strings.EqualFold(e.Name, "Host") {
		found = r.Lookup(":authority") // what Host is in HTTP/2
	}
	if len(found) == 0 {
		var names []string
		for _, h := range r.Headers {
			names = append(names, h.Name.String())
		}
		return noneNamed("headers", e.Name, names)
	}
	picked, err := e.pick(len(found), fmt.Sprintf("headers are named %q", e.Name))
	if err != nil {
		return err
	}
	for _, i := range picked {
		h := found[i]
		switch {
		case e.Find != "":
			if e.Op == opRemove {
				value = nil
			}
			one := e
			one.Index, one.All = nil, true
			if err := d.replaceIn(r, one, h.Value, "header "+e.Name, value); err != nil {
				return err
			}
		case e.Op == opRemove:
			r.patch.Replace(h.Line, nil)
		case len(h.Separator.Bytes) == 0: // a line without a colon
			r.patch.Replace(h.Value, append([]byte(": "), value...))
		default:
			r.patch.Replace(h.Value, value)
		}
	}
	return nil
}

// addHeader writes the name in lower case in HTTP/2, which has no other, unless it
// is raw.
func (d *draft) addHeader(r *request, name, value string, raw bool) {
	if d.listing && !raw {
		name = strings.ToLower(name)
	}
	r.patch.AddHeader(name, value)
}

func (d *draft) cookie(r *request, e Edit) error {
	var value []byte
	var err error
	if e.Op != opRemove {
		if value, err = e.Text(); err != nil {
			return err
		}
		if !e.Raw {
			value = encodeCookie(value)
		}
	}
	headers := r.Lookup("Cookie")
	if e.Op == opAdd {
		pair := e.Name + "=" + string(value)
		if len(headers) == 0 {
			d.addHeader(r, "Cookie", pair, false)
			return nil
		}
		r.appendCookies(headers[len(headers)-1], pair)
		return nil
	}
	type cookie struct {
		header   int
		span          // from the start of its name to its end, in the header value
		value    span // what follows the =
		assigned bool // it has an =
		first    bool // of its header
		before   int  // where the one before ends
		after    int  // where the next one starts
	}
	var found []cookie
	var names []string
	for i, h := range headers {
		text := h.Value.Bytes
		for start := 0; start <= len(text); {
			end := len(text)
			if at := bytes.IndexByte(text[start:], ';'); at >= 0 {
				end = start + at
			}
			c := cookie{header: i, first: start == 0, before: start - 1, after: end + 1}
			for c.after < len(text) && text[c.after] == ' ' {
				c.after++
			}
			part := text[start:end]
			c.start = start + len(part) - len(bytes.TrimLeft(part, " \t"))
			c.span.end = max(c.start, start+len(bytes.TrimRight(part, " \t")))
			name := text[c.start:c.span.end]
			if at := bytes.IndexByte(name, '='); at >= 0 {
				c.assigned, c.value = true, span{c.start + at + 1, c.span.end}
				name = bytes.TrimRight(name[:at], " \t")
			}
			if string(name) == e.Name {
				found = append(found, c)
			} else if len(name) > 0 {
				names = append(names, string(name))
			}
			start = end + 1
		}
	}
	if len(found) == 0 {
		return noneNamed("cookies", e.Name, names)
	}
	picked, err := e.pick(len(found), fmt.Sprintf("cookies are named %q", e.Name))
	if err != nil {
		return err
	}
	in := map[int][]cookie{} // by header
	for _, i := range picked {
		in[found[i].header] = append(in[found[i].header], found[i])
	}
	for i, cookies := range in {
		h := headers[i]
		text := bytes.Clone(h.Value.Bytes)
		for _, c := range slices.Backward(cookies) {
			switch {
			case e.Op == opSet && c.assigned:
				text = slices.Replace(text, c.value.start, c.value.end, value...)
			case e.Op == opSet:
				text = slices.Insert(text, c.span.end, append([]byte("="), value...)...)
			case bytes.IndexByte(text[c.start:], ';') >= 0: // with the semicolon that follows
				text = slices.Delete(text, c.start, min(c.after, len(text)))
			case !c.first:
				text = slices.Delete(text, c.before, len(text))
			default:
				text = nil
			}
		}
		if e.Op == opRemove && len(bytes.Trim(text, "; ")) == 0 {
			r.patch.Replace(h.Line, nil)
		} else {
			r.patch.Replace(h.Value, text)
		}
	}
	return nil
}

// appendCookies puts some at the end of a header.
func (r *request) appendCookies(h engine.Header, pairs string) {
	switch {
	case len(h.Separator.Bytes) == 0: // a line without a colon
		pairs = ": " + pairs
	case len(bytes.TrimRight(h.Value.Bytes, "; ")) > 0:
		pairs = "; " + pairs
	}
	r.patch.Replace(engine.Part{Offset: h.Value.End()}, []byte(pairs))
}

// content returns the body to edit, without its chunks.
func (r *request) content() ([]byte, error) {
	for _, h := range r.Lookup("Content-Encoding") {
		if coding := h.Value.String(); !strings.EqualFold(coding, "identity") && coding != "" {
			return nil, fmt.Errorf("the body is compressed with %s: it is only changed as a whole, with raw bytes", coding)
		}
	}
	return r.Content(), nil
}

// setBody replaces the body. The lengths follow, unless an edit names them.
func (d *draft) setBody(r *request, content []byte) {
	if d.framed {
		r.patch.Replace(r.Body, content)
		return
	}
	r.patch.SetBody(content)
}

func (d *draft) body(r *request, e Edit) error {
	content, err := r.content()
	if err != nil {
		return err
	}
	changed := []byte(nil)
	switch e.Part {
	case partBody:
		changed, err = d.wholeBody(content, e)
	case partForm:
		switch kind := r.kind(content); {
		case kind == kindMultipart:
			changed, err = e.multipart(content, r.contentType())
		case kind == kindForm || kind == "" && e.Op == opAdd && len(content) == 0:
			changed, err = d.pairs(&e, content, "fields")
		default:
			return fmt.Errorf("the body is not a form: its Content-Type is %q", r.contentType())
		}
	case partJSON:
		changed, err = e.json(content)
	}
	if err != nil {
		return err
	}
	d.setBody(r, changed)
	return nil
}

func (d *draft) wholeBody(content []byte, e Edit) ([]byte, error) {
	var value []byte
	var err error
	if e.Op != opRemove {
		if value, err = e.Text(); err != nil {
			return nil, err
		}
	}
	switch {
	case e.Op == opAdd:
		return append(bytes.Clone(content), value...), nil
	case e.Op == opRemove && len(content) == 0:
		return nil, errors.New("the request has no body")
	case e.Find == "":
		return value, nil
	}
	places, err := d.find(e, content, partBody)
	if err != nil {
		return nil, err
	}
	out := bytes.Clone(content)
	for _, at := range slices.Backward(places) {
		out = slices.Replace(out, at, at+len(e.Find), value...)
	}
	return out, nil
}

// json changes one value in place. The rest of the document keeps its order, its
// spacing, its duplicate names and its large integers.
func (e *Edit) json(content []byte) ([]byte, error) {
	steps, err := jsonpath.Parse(e.Name)
	if err != nil {
		return nil, err
	}
	var value []byte
	switch {
	case e.Op == opRemove:
	case e.Raw:
		if value, err = e.Text(); err != nil {
			return nil, err
		}
	case e.Base64 != nil:
		value = append(append([]byte{'"'}, escapeJSON(e.Base64)...), '"')
	default:
		value = remark(bytes.TrimSpace(e.Value), e.Mark, "j", false)
	}
	if e.Op == opAdd {
		return addJSON(content, steps, value)
	}
	places, err := jsonpath.Find(content, steps)
	if err != nil {
		return nil, err
	}
	picked, err := e.pick(len(places), fmt.Sprintf("values are at %q", e.Name))
	if err != nil {
		return nil, err
	}
	out := bytes.Clone(content)
	if e.Op == opSet {
		for _, i := range slices.Backward(picked) {
			out = slices.Replace(out, places[i].Start, places[i].End, value...)
		}
		return out, nil
	}
	if len(steps) == 0 {
		return nil, errors.New("the whole document is not removed: remove the body")
	}
	// One at a time: the commas depend on what is left.
	for _, i := range slices.Backward(picked) {
		places, err := jsonpath.Find(out, steps)
		if err != nil {
			return nil, err
		}
		p := places[i]
		switch {
		case p.Before >= 0:
			out = slices.Delete(out, p.Before, p.End)
		case p.After >= 0:
			out = slices.Delete(out, p.From, p.After)
		default:
			out = slices.Delete(out, p.From, p.End)
		}
	}
	return out, nil
}

func addJSON(content []byte, steps []jsonpath.Step, value []byte) ([]byte, error) {
	if len(steps) == 0 {
		return nil, errors.New("give the path of what to add, such as user.role or roles[2]")
	}
	last := steps[len(steps)-1]
	parents, err := jsonpath.Find(content, steps[:len(steps)-1])
	if err != nil {
		return nil, err
	}
	at := jsonpath.String(steps[:len(steps)-1])
	if len(parents) > 1 {
		return nil, fmt.Errorf("%d values are at %q: change the body with find, or send raw bytes", len(parents), at)
	}
	p := parents[0]
	children, err := jsonpath.Children(content, p)
	if err != nil {
		return nil, err
	}
	kind := content[p.Start]
	member := value
	switch {
	case kind == '{' && last.Index < 0:
		name, err := jsontext.AppendQuote(nil, last.Name)
		if err != nil {
			return nil, err
		}
		member = append(append(name, ':'), value...)
	case kind == '[' && last.Index >= 0 && last.Index < len(children):
		start := children[last.Index].From
		return slices.Concat(content[:start], value, []byte(","), content[start:]), nil
	case kind == '[' && last.Index == len(children):
	case kind == '[' && last.Index > len(children):
		return nil, fmt.Errorf("%q is an array of %d items: add [%[2]d]", at, len(children))
	default:
		return nil, fmt.Errorf("%q cannot have %q", at, jsonpath.String(steps[len(steps)-1:]))
	}
	end := p.Start + 1
	if len(children) > 0 {
		end = children[len(children)-1].End
		member = append([]byte(","), member...)
	}
	return slices.Concat(content[:end], member, content[end:]), nil
}
