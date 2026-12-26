package edit

import (
	"bytes"
	"fmt"
	"slices"

	"github.com/JoshuaMart/voight/engine"
)

// A cookie is what stands between two semicolons of a Cookie header, and may be nothing.
// Its places are in the value of the header.
type cookie struct {
	name       string
	start, end int  // without the spaces around
	value      span // what follows the =
	assigned   bool // it has an =
	from, to   int  // from one semicolon to the next
}

func (c cookie) empty() bool { return c.name == "" && c.value.start == c.value.end }

// cookiesOf is the only reader of cookies here: what is shown, edited, and replaced for an
// account are then the same ones.
func cookiesOf(text []byte) (all []cookie) {
	for from := 0; from <= len(text); {
		to := len(text)
		if at := bytes.IndexByte(text[from:], ';'); at >= 0 {
			to = from + at
		}
		part := text[from:to]
		c := cookie{from: from, to: to, start: to - len(bytes.TrimLeft(part, " \t"))}
		c.end = max(c.start, from+len(bytes.TrimRight(part, " \t")))
		name := text[c.start:c.end]
		if at := bytes.IndexByte(name, '='); at >= 0 {
			c.assigned, c.value = true, span{c.start + at + 1, c.end}
			name = bytes.TrimRight(name[:at], " \t")
		}
		c.name = string(name)
		all = append(all, c)
		from = to + 1
	}
	return all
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
	type place struct {
		header int
		cookie
	}
	var found []place
	var names []string
	for i, h := range headers {
		for _, c := range cookiesOf(h.Value.Bytes) {
			if c.name == e.Name {
				found = append(found, place{i, c})
			} else if c.name != "" {
				names = append(names, c.name)
			}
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
		in[found[i].header] = append(in[found[i].header], found[i].cookie)
	}
	for i, cookies := range in {
		h := headers[i]
		text := bytes.Clone(h.Value.Bytes)
		for _, c := range slices.Backward(cookies) {
			switch {
			case e.Op == opSet && c.assigned:
				text = slices.Replace(text, c.value.start, c.value.end, value...)
			case e.Op == opSet:
				text = slices.Insert(text, c.end, append([]byte("="), value...)...)
			default:
				text = without(text, c)
			}
		}
		r.putCookies(h, text, e.Op == opRemove)
	}
	return nil
}

// without takes a cookie out, with the semicolon that follows it, else with the one before.
func without(text []byte, c cookie) []byte {
	if at := bytes.IndexByte(text[c.start:], ';'); at >= 0 {
		next := c.to + 1
		for next < len(text) && text[next] == ' ' {
			next++
		}
		return slices.Delete(text, c.start, min(next, len(text)))
	}
	return text[:max(c.from-1, 0)]
}

// putCookies changes the value of a header, or takes out the line when some were removed
// and none is left.
func (r *request) putCookies(h engine.Header, text []byte, removed bool) {
	if removed && len(bytes.Trim(text, "; ")) == 0 {
		r.patch.Replace(h.Line, nil)
	} else {
		r.patch.Replace(h.Value, text)
	}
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
