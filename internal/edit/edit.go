// Package edit changes a request on its bytes: what an edit does not name stays
// as it was. It also rewrites a body in another format, and says what is lost.
package edit

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"

	"encoding/json/jsontext"

	"github.com/JoshuaMart/voight/engine"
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
