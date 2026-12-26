package edit

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/JoshuaMart/voight/engine"
)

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
