package edit

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"

	"encoding/json/jsontext"
)

// Kept stands for the value that is there, in the one that takes its place.
const Kept = "{}"

// A Placed is a value put in place of another, both as the request has them.
type Placed struct {
	Before, After []byte
	// Known is false when the two could not be told from what is around them.
	Known bool
	// Kept is true when [Kept] stood for what was there.
	Kept bool
	// Request is the whole, and At where After is in it, or -1.
	Request []byte
	At      int
}

// Place sets one value, where [Kept] stands for the bytes that are there. framed keeps the
// lengths as they are. With literal, [Kept] is a text like any other.
func Place(request []byte, listing bool, e Edit, framed, literal bool, hide Hider) ([]byte, *Placed, error) {
	if e.Op != opSet || e.All {
		return nil, nil, errors.New("a value is tried in one place")
	}
	var err error
	keeps := false
	if !literal && e.Base64 == nil && (e.Part != partJSON || e.Value.Kind() == '"') {
		text := []byte(e.Value) // a JSON string keeps its escapes
		if !e.quoted() {
			if text, err = e.Text(); err != nil {
				return nil, nil, err
			}
		}
		keeps = bytes.Contains(text, []byte(Kept))
		if keeps && e.Find != "" {
			if e, err = e.keeping([]byte(e.Find)); err != nil {
				return nil, nil, err
			}
		}
	}
	placed, after := &Placed{At: -1, Kept: keeps}, -1 // after is how many bytes follow the value
	if e.Find != "" {
		keeps = false // done
		placed.Before, placed.Known = []byte(e.Find), true
		if placed.After, err = e.Text(); err != nil {
			return nil, nil, err
		}
	} else {
		// A marker in place of the value shows where it is: no other byte changes, since the
		// lengths stay. Every encoding leaves its letters alone.
		marker := []byte(rand.Text())
		probe := e
		probe.Raw, probe.Value, probe.Base64 = true, nil, marker
		shown, err := place(request, listing, probe, true, hide)
		if err != nil {
			return nil, nil, err
		}
		head, tail, found := bytes.Cut(shown, marker)
		if placed.Known = found && bytes.HasSuffix(request, tail); placed.Known {
			if rest := request[:len(request)-len(tail)]; bytes.HasPrefix(rest, head) {
				placed.Before = rest[len(head):]
			} else {
				placed.Known = bytes.HasPrefix(head, rest) // a name without = has no value
			}
		}
		if placed.Known {
			written := e
			if keeps {
				if written, err = e.keeping(marker); err != nil {
					return nil, nil, err
				}
			}
			if shown, err = place(request, listing, written, true, hide); err != nil {
				return nil, nil, err
			}
			after = len(tail)
			if placed.Known = len(shown) >= len(head)+len(tail); placed.Known {
				placed.After = bytes.Clone(shown[len(head) : len(shown)-len(tail)])
			}
		}
		if keeps {
			if !placed.Known {
				return nil, nil, fmt.Errorf("%s cannot stand for what is there, as in a body in chunks: write the value whole", Kept)
			}
			placed.After = bytes.ReplaceAll(placed.After, marker, e.inside(placed.Before))
			e.Raw, e.Value, e.Base64 = true, nil, placed.After
		}
	}
	out, err := place(request, listing, e, framed, hide)
	if err != nil {
		return nil, nil, err
	}
	placed.locate(out)
	if at := len(out) - after - len(placed.After); after >= 0 && placed.Known && at >= 0 && bytes.HasPrefix(out[at:], placed.After) {
		placed.At = at
	}
	return out, placed, nil
}

// locate finds the value in the request that has it.
func (p *Placed) locate(request []byte) {
	if p.Request, p.At = request, -1; p.Known {
		p.At = bytes.Index(request, p.After)
	}
}

// Moved is the same value in the request written again for another version.
func (p *Placed) Moved(request []byte) { p.locate(request) }

// quoted reports whether the value goes as the JSON string that it is.
func (e *Edit) quoted() bool { return e.Part == partJSON && !e.Raw }

// keeping puts a text in place of each [Kept] of the value, and leaves the rest as it is
// written.
func (e Edit) keeping(text []byte) (Edit, error) {
	if e.quoted() {
		e.Value = bytes.ReplaceAll(e.Value, []byte(Kept), text)
		return e, nil
	}
	value, err := e.Text()
	e.Value, e.Base64 = nil, bytes.ReplaceAll(value, []byte(Kept), text)
	return e, err
}

// inside is what is there, as it goes between the quotes of a JSON string.
func (e *Edit) inside(value []byte) []byte {
	if !e.quoted() {
		return value
	}
	if text := jsontext.Value(value); text.Kind() == '"' {
		return bytes.TrimSuffix(bytes.TrimPrefix(value, []byte(`"`)), []byte(`"`))
	}
	return escapeJSON(value)
}

func place(request []byte, listing bool, e Edit, framed bool, hide Hider) ([]byte, error) {
	d := &draft{raw: request, listing: listing, framed: framed, hide: hide}
	err := d.apply(e)
	return d.raw, err
}

// Shown are the ways that a page may write a value of a request: decoded, which comes first,
// escaped for HTML as servers do, the least escaped first, and as it is in the request. The
// same place is the same way for any value, so some are there twice.
func (p *Placed) Shown() (before, after [][]byte) {
	forms := func(value []byte) [][]byte {
		text := value
		if quoted := jsontext.Value(value); quoted.IsValid() && quoted.Kind() == '"' {
			text, _ = jsontext.AppendUnquote(nil, value)
		}
		text = decodeQuery(text)
		all := [][]byte{text}
		for _, escape := range escapes {
			all = append(all, []byte(escape.Replace(string(text))))
		}
		return append(all, value)
	}
	return forms(p.Before), forms(p.After)
}

// escapes are the ways of servers to escape a text for HTML: all of them do it for the
// markup, and each one has its own for the quotes.
var escapes = func() (all []*strings.Replacer) {
	for _, quotes := range [][2]string{
		{`"`, "'"}, {"&quot;", "'"}, {"&#34;", "&#39;"}, {"&quot;", "&#39;"}, {"&quot;", "&#039;"}, {"&quot;", "&#x27;"}, {"&quot;", "&apos;"},
	} {
		all = append(all, strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, quotes[0], "'", quotes[1]))
	}
	return all
}()
