package edit

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"

	"encoding/json/jsontext"

	"github.com/JoshuaMart/voight/internal/jsonpath"
)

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
