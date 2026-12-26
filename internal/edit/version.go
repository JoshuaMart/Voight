package edit

import (
	"bytes"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/JoshuaMart/voight/engine"
)

// connectionHeaders are about a connection of HTTP/1.1, and forbidden in HTTP/2.
var connectionHeaders = []string{"connection", "proxy-connection", "keep-alive", "transfer-encoding", "upgrade"}

// ToHTTP2 returns the listing of a request written in HTTP/1.1, as a browser would
// send it to a target in HTTP/2.
func ToHTTP2(request []byte, scheme, authority string) ([]byte, []Loss, error) {
	d := &draft{}
	r, rest := engine.ParseRequest(request)
	switch {
	case len(rest) > 0:
		return nil, nil, errors.New("bytes follow the request: HTTP/2 has no place for them. Give the request as raw, in the form of HTTP/2")
	case r.AmbiguousFraming() || !r.Complete:
		return nil, nil, errors.New("nothing says where the body ends in HTTP/1.1: give the request as raw, in the form of HTTP/2")
	}
	var fields, trailers []engine.Field
	renamed, host := false, false
	add := func(to []engine.Field, h engine.Header) []engine.Field {
		name, value := h.Name.String(), h.Value.String()
		lower := strings.ToLower(name)
		renamed = renamed || lower != name
		if strings.ContainsAny(value, "\r\n") {
			d.lose(lower, "its value was on several lines: they are one")
			value = strings.Join(strings.FieldsFunc(value, func(c rune) bool { return c == '\r' || c == '\n' }), "")
		}
		return append(to, engine.Field{Name: lower, Value: value})
	}
	for _, h := range r.Headers {
		name := strings.ToLower(h.Name.String())
		switch {
		case name == "host" && !host:
			host, authority = true, h.Value.String()
		case slices.Contains(connectionHeaders, name), name == "te" && !strings.EqualFold(h.Value.String(), "trailers"):
			d.lose(h.Name.String(), "HTTP/2 forbids this header: it is left out")
		case name == "content-length" && h.Value.String() != strconv.Itoa(len(r.Content())):
			d.lose(h.Name.String(), "it did not count the body: it is left out")
		default:
			fields = add(fields, h)
		}
	}
	for _, h := range r.Trailers {
		trailers = add(trailers, h)
	}
	if renamed {
		d.lose("", "the names of the headers are in lower case")
	}
	head := []engine.Field{
		{Name: ":method", Value: r.Method.String()}, {Name: ":scheme", Value: scheme},
		{Name: ":authority", Value: authority}, {Name: ":path", Value: r.Target.String()},
	}
	return engine.List(append(head, fields...), trailers, r.Content()), d.losses, nil
}

// ToHTTP1 writes in HTTP/1.1 the request of a listing.
func ToHTTP1(listing []byte, scheme string) ([]byte, []Loss, error) {
	d := &draft{}
	r := engine.ParseListedRequest(listing, true)
	all, trailers := r.Fields()
	known := map[string]string{}
	var fields []engine.Field
	cookies, crumbs := -1, 0
	counted := false // a length is there
	for _, f := range all {
		if strings.HasPrefix(f.Name, ":") {
			_, repeated := known[f.Name]
			switch {
			case repeated:
				d.lose(f.Name, "it was repeated: only the first one is used")
			case f.Name == ":method" || f.Name == ":path" || f.Name == ":authority":
				known[f.Name] = f.Value
			case f.Name == ":scheme":
				if known[f.Name] = f.Value; f.Value != scheme {
					d.lose(f.Name, "HTTP/1.1 does not send it, and it was not that of the target")
				}
			default:
				d.lose(f.Name, "HTTP/1.1 has no such pseudo-header: it is left out")
			}
			continue
		}
		if strings.EqualFold(f.Name, "cookie") {
			if crumbs++; crumbs > 1 {
				fields[cookies].Value += "; " + f.Value
				continue
			}
			cookies = len(fields)
		}
		counted = counted || strings.EqualFold(f.Name, "content-length") || strings.EqualFold(f.Name, "transfer-encoding")
		if strings.ContainsAny(f.Name+f.Value, "\r\n") {
			d.lose(f.Name, "it has a line break, which starts another line in HTTP/1.1")
		}
		fields = append(fields, f)
	}
	if crumbs > 1 {
		d.lose("cookie", "its %d fields are one header", crumbs)
	}
	if len(trailers) > 0 {
		d.lose("", "the trailers are left out")
	}
	if strings.ContainsAny(known[":method"]+known[":path"], " \r\n") {
		d.lose("", "the method or the path has a blank, which cuts the request line in HTTP/1.1")
	}
	if authority, given := known[":authority"]; given && !slices.ContainsFunc(fields, func(f engine.Field) bool {
		return strings.EqualFold(f.Name, "host") && f.Value == authority
	}) {
		fields = slices.Insert(fields, 0, engine.Field{Name: "Host", Value: authority})
	}
	method := known[":method"]
	if !counted && len(r.Body.Bytes) == 0 && slices.Contains([]string{"POST", "PUT", "PATCH"}, method) {
		fields = append(fields, engine.Field{Name: "Content-Length", Value: "0"})
	}
	return engine.BuildRequest(method, known[":path"], fields, bytes.Clone(r.Body.Bytes)), d.losses, nil
}
