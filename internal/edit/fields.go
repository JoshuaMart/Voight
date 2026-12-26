package edit

import (
	"bytes"
	"fmt"
	"slices"

	"github.com/JoshuaMart/voight/internal/jsonpath"
)

// A Field is a named value of a request, as it is written there. Part is as in an
// [Edit].
type Field struct {
	Part, Name string
	Value      []byte
}

// String names the place, for a reader.
func (f *Field) String() string {
	if f.Name == "" {
		return f.Part
	}
	return f.Part + " " + f.Name
}

const (
	// maxFields bounds the values read in a body, and fieldDepth how far those of a JSON
	// body are in one another.
	maxFields  = 5000
	fieldDepth = 30
)

// Fields returns the path, the parameters, the headers, the cookies and the values of
// the body of a request. A body that is not made of fields is one, and so is one that
// has too many.
func Fields(raw []byte, listing bool) []Field {
	d := &draft{raw: raw, listing: listing}
	r := d.parse()
	path, query, _ := bytes.Cut(r.Target.Bytes, []byte("?"))
	all := append([]Field{{partPath, "", path}}, formFields(partQuery, query)...)
	for _, h := range r.Headers {
		if !bytes.EqualFold(h.Name.Bytes, []byte("Cookie")) {
			all = append(all, Field{partHeader, h.Name.String(), h.Value.Bytes})
			continue
		}
		for _, c := range splitCookies(h.Value.Bytes) {
			all = append(all, Field{partCookie, c.name, c.value})
		}
	}
	return append(all, r.bodyFields()...)
}

func formFields(part string, text []byte) (all []Field) {
	for pair := range bytes.SplitSeq(text, []byte("&")) {
		if len(pair) == 0 {
			continue
		}
		name, value, _ := bytes.Cut(pair, []byte("="))
		all = append(all, Field{part, string(decodeQuery(name)), value})
	}
	return all
}

func (r *request) bodyFields() []Field {
	content, err := r.content()
	if err != nil {
		return []Field{{partBody, "", r.Body.Bytes}}
	}
	content = append(slices.Clip(content), r.rest...)
	if len(content) == 0 {
		return nil
	}
	whole := []Field{{partBody, "", content}}
	var all []Field
	switch r.kind(content) {
	case kindForm:
		all = formFields(partForm, content)
	case kindMultipart:
		parts, err := parseMultipart(content, r.contentType())
		if err != nil {
			return whole
		}
		for _, p := range parts {
			all = append(all, Field{partForm, p.name, content[p.start:p.end]})
		}
	case kindJSON:
		places, err := jsonpath.Find(content, nil)
		if err != nil {
			return whole
		}
		var read func(p jsonpath.Place, path []jsonpath.Step) bool
		read = func(p jsonpath.Place, path []jsonpath.Step) bool {
			children, err := jsonpath.Children(content, p)
			if err != nil || len(path) > fieldDepth || len(all) > maxFields {
				return false
			}
			if value := content[p.Start:p.End]; len(children) == 0 {
				all = append(all, Field{partJSON, jsonpath.String(path), value})
				return true
			}
			for i, c := range children {
				step := jsonpath.Step{Name: c.Name, Index: -1}
				if content[p.Start] == '[' {
					step = jsonpath.Step{Index: i}
				}
				if !read(c.Place, append(slices.Clip(path), step)) {
					return false
				}
			}
			return true
		}
		if !read(places[0], nil) {
			return whole
		}
	default:
		return whole
	}
	if len(all) > maxFields {
		return whole
	}
	return all
}

// Locate names the first field of a request that has a text, or returns nothing.
func Locate(fields []Field, text string) string {
	for _, f := range fields {
		at := bytes.Index(f.Value, []byte(text))
		switch {
		case at >= 0 && f.Part == partBody:
			return fmt.Sprintf("body at offset %d", at)
		case at >= 0:
			return f.String()
		case bytes.Contains([]byte(f.Name), []byte(text)):
			return "the name of a " + f.Part + " field"
		}
	}
	return ""
}

// A cookiePair is a cookie in a header.
type cookiePair struct {
	name  string
	value []byte
}

// splitCookies reads the cookies of a header as [draft.cookie] does.
func splitCookies(text []byte) (all []cookiePair) {
	for segment := range bytes.SplitSeq(text, []byte(";")) {
		if name, value := splitCookie(segment); name != "" || len(value) > 0 {
			all = append(all, cookiePair{name, value})
		}
	}
	return all
}

func splitCookie(segment []byte) (name string, value []byte) {
	segment = bytes.Trim(segment, " \t")
	before, value, assigned := bytes.Cut(segment, []byte("="))
	if !assigned {
		return string(segment), nil
	}
	return string(bytes.TrimRight(before, " \t")), value
}
