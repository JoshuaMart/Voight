package sitemap

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// A Kind is what stands at a place of a [Template].
type Kind string

const (
	// Literal is a segment that is always the same.
	Literal Kind = ""
	// ID, UUID, ULID and Hex are identifiers, known by their shape.
	ID   Kind = "id"
	UUID Kind = "uuid"
	ULID Kind = "ulid"
	Hex  Kind = "hex"
	// Slug is any value: many were seen there, or the owner said so.
	Slug Kind = "slug"
	// Each is only in a [Fix]: any value, and each one has its own route.
	Each Kind = "each"
)

// A Segment is what stands between two slashes of a path.
type Segment struct {
	Kind Kind
	// Text is the segment itself, or what follows an identifier: ".pdf" in
	// /invoices/12.pdf.
	Text string
}

// String writes the segment as a reader sees it, such as {id}.
func (s Segment) String() string {
	if s.Kind == Literal {
		return s.Text
	}
	return "{" + string(s.Kind) + "}" + s.Text
}

// A Template is a path whose values have been replaced by what they are. The first
// segment is what comes before the first slash, nothing most of the time.
type Template []Segment

func (t Template) String() string {
	parts := make([]string, len(t))
	for i, s := range t {
		parts[i] = s.String()
	}
	return strings.Join(parts, "/")
}

// written is a template in JSON. A path may have a segment that reads {id}, so the places
// of the values are apart.
type written struct {
	Path   string       `json:"path"`
	Values map[int]Kind `json:"values,omitempty"`
}

// MarshalJSON implements [json.Marshaler].
func (t Template) MarshalJSON() ([]byte, error) {
	w := written{Path: t.String(), Values: map[int]Kind{}}
	for i, s := range t {
		if s.Kind != Literal {
			w.Values[i] = s.Kind
		}
	}
	return json.Marshal(w, json.Deterministic(true))
}

// UnmarshalJSON implements [json.Unmarshaler].
func (t *Template) UnmarshalJSON(data []byte) error {
	var w written
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	*t = nil
	for i, text := range strings.Split(w.Path, "/") {
		s := Segment{Text: text}
		if kind := w.Values[i]; kind != Literal {
			rest, found := strings.CutPrefix(text, Segment{Kind: kind}.String())
			if !found {
				return fmt.Errorf("%q does not have a value at %d", w.Path, i)
			}
			s = Segment{Kind: kind, Text: rest}
		}
		*t = append(*t, s)
	}
	return nil
}

// key tells two templates apart. A path may have a segment written {id} too.
func (t Template) key() string {
	var b strings.Builder
	for _, s := range t {
		b.WriteString(string(s.Kind))
		b.WriteByte(0)
		b.WriteString(s.Text)
		b.WriteByte('/')
	}
	return b.String()
}

// Path returns where the path of a target starts and ends in it: without the query,
// nor the scheme and the host of an absolute URL.
func Path(target string) (start, end int) {
	if end = strings.IndexByte(target, '?'); end < 0 {
		end = len(target)
	}
	if strings.HasPrefix(target, "/") {
		return 0, end
	}
	if scheme := strings.Index(target[:end], "://"); scheme >= 0 {
		start = scheme + len("://")
		if slash := strings.IndexByte(target[start:end], '/'); slash >= 0 {
			return start + slash, end
		}
		return end, end
	}
	return 0, end
}

func segments(target string) []string {
	start, end := Path(target)
	return strings.Split(target[start:end], "/")
}

// Shape returns the template of the path of a target by the shapes of its segments alone.
func Shape(target string) (t Template) {
	for _, s := range segments(target) {
		t = append(t, read(s))
	}
	return t
}

var (
	digits = regexp.MustCompile(`^[0-9]+$`)
	uuid   = regexp.MustCompile(`^[0-9a-fA-F]{8}-(?:[0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12}$`)
	// A ULID starts with 7 at most, and has no I, L, O nor U.
	ulid = regexp.MustCompile(`^[0-7][0-9A-HJKMNP-TV-Za-hjkmnp-tv-z]{25}$`)
	// Shorter ones may be words or versions, such as "facade" or "20a4".
	hex       = regexp.MustCompile(`^[0-9a-fA-F]{16,}$`)
	extension = regexp.MustCompile(`^(.+)(\.[A-Za-z][A-Za-z0-9]{0,4})$`)
	// word is a segment that names something rather than identifies it.
	word = regexp.MustCompile(`^[A-Za-z][A-Za-z_-]*$`)
)

func shapeOf(s string) Kind {
	switch {
	case digits.MatchString(s):
		return ID
	case uuid.MatchString(s):
		return UUID
	case !strings.ContainsAny(s, "0123456789"):
		return Literal
	case hex.MatchString(s):
		return Hex
	case ulid.MatchString(s):
		return ULID
	}
	return Literal
}

// read types a segment by its shape alone.
func read(s string) Segment {
	if kind := shapeOf(s); kind != Literal {
		return Segment{Kind: kind}
	}
	if parts := extension.FindStringSubmatch(s); parts != nil {
		if kind := shapeOf(parts[1]); kind != Literal {
			return Segment{Kind: kind, Text: parts[2]}
		}
	}
	return Segment{Text: s}
}

// takes reports whether a segment of a path can stand at the place of s.
func (s Segment) takes(text string) bool {
	switch s.Kind {
	case Literal:
		return s.Text == text
	case Slug, Each:
		return text != ""
	}
	return read(text) == s
}

// A Fix is a correction of the owner: the paths that its template takes have this route,
// whatever was computed.
type Fix struct {
	ID int `json:"id"`
	Origin
	Template Template `json:"template"`
}

// apply returns the template of a path under the fix, or nil when it is not concerned.
func (f *Fix) apply(origin Origin, path []string) Template {
	if f.Origin != origin || len(f.Template) != len(path) {
		return nil
	}
	t := make(Template, len(path))
	for i, s := range f.Template {
		if !s.takes(path[i]) {
			return nil
		}
		if t[i] = s; s.Kind == Each {
			t[i] = Segment{Text: path[i]}
		}
	}
	return t
}

// Covers reports whether every path of another fix is one of this fix.
func (f *Fix) Covers(other *Fix) bool {
	if f.Origin != other.Origin || len(f.Template) != len(other.Template) {
		return false
	}
	for i, s := range f.Template {
		if o := other.Template[i]; s.Kind != Slug && s.Kind != Each && s != o {
			return false
		}
	}
	return true
}

// literals is how precise a fix is: the most precise one wins.
func (f *Fix) literals() (n int) {
	for _, s := range f.Template {
		if s.Kind == Literal {
			n++
		}
	}
	return n
}

// Merge returns the template of a [Fix] that makes one route of several: what differs
// becomes a parameter.
func Merge(routes []*Route) (Template, error) {
	if len(routes) < 2 {
		return nil, errors.New("give two routes or more to merge, each by one of its exchanges")
	}
	first := routes[0]
	merged, different := append(Template{}, first.Template...), false
	for _, r := range routes[1:] {
		if r.Origin != first.Origin {
			return nil, errors.New("routes of two servers are not merged")
		}
		if len(r.Template) != len(merged) {
			return nil, errors.New("only paths with as many segments are merged")
		}
		for i, s := range r.Template {
			if s == merged[i] {
				continue
			}
			if s == (Segment{}) || merged[i] == (Segment{}) {
				return nil, errors.New("a path that ends with a slash is not merged with one that does not")
			}
			merged[i], different = Segment{Kind: Slug}, true
		}
	}
	if !different {
		return nil, errors.New("these have one path already: a route is of one path and one method")
	}
	return merged, nil
}

// Split returns the template of a [Fix] that takes the path of an exchange out of its
// route, or that gives its own route to each path of it. It is nil when the path has no
// parameter. An identifier next to a value stays one: /users/me/orders/12 leaves
// /users/{slug}/orders/{id} for /users/me/orders/{id}.
func (v *View) Split(id int64, all bool) Template {
	at, known := find(v.calls, id)
	if !known {
		return nil
	}
	r, path := v.Routes[v.of[at]], segments(v.calls[at].Target)
	if len(path) != len(r.Template) {
		return nil
	}
	values, split := false, append(Template{}, r.Template...)
	for _, s := range split {
		values = values || s.Kind == Slug
	}
	different := false
	for i, s := range split {
		if s.Kind == Literal || values && s.Kind != Slug {
			continue
		}
		if split[i], different = (Segment{Text: path[i]}), true; all {
			split[i] = Segment{Kind: Each}
		}
	}
	if !different {
		return nil
	}
	return split
}
