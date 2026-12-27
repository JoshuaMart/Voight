package edit

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"mime"
	"slices"
	"strings"
)

// A part is a field of a multipart body, with its place.
type part struct {
	name       string
	file       *file
	start, end int // of its content
	// from is the start of the delimiter before the part, and to that of the next
	// one.
	from, to int
}

// parseMultipart finds the parts of a body. It is less strict than the standard
// library, since the body may be made on purpose, and keeps the offsets.
func parseMultipart(content []byte, contentType string) ([]part, error) {
	mark, err := boundary(contentType)
	if err != nil {
		return nil, err
	}
	delimiter := []byte("--" + mark)
	// next finds a delimiter at the start of a line. before includes the line
	// ending, which belongs to it.
	next := func(from int) (before, after int, last bool) {
		for at := from; ; {
			i := bytes.Index(content[at:], delimiter)
			if i < 0 {
				return -1, -1, false
			}
			i += at
			at = i + len(delimiter)
			if i > 0 && content[i-1] != '\n' {
				continue
			}
			before = i
			if i > from && content[before-1] == '\n' {
				if before--; before > from && content[before-1] == '\r' {
					before--
				}
			}
			rest := content[at:]
			last = bytes.HasPrefix(rest, []byte("--"))
			end := bytes.IndexByte(rest, '\n')
			if last || end < 0 {
				return before, len(content), true
			}
			if len(bytes.Trim(rest[:end], " \t\r")) > 0 {
				continue // a longer boundary
			}
			return before, at + end + 1, false
		}
	}
	before, after, last := next(0)
	if before < 0 {
		return nil, fmt.Errorf("the body is not multipart: the boundary %q is not there, from offset 0", mark)
	}
	var parts []part
	for !last {
		p := part{from: before}
		head, size := partHead(content[after:])
		if size < 0 {
			return nil, fmt.Errorf("the body is not multipart: a part has no end of its headers, at offset %d", after)
		}
		p.start = after + size
		p.name, p.file = disposition(head)
		if before, after, last = next(p.start); before < 0 {
			return nil, fmt.Errorf("the body is not multipart: the part at offset %d has no end", p.start)
		}
		p.end, p.to = max(before, p.start), before
		parts = append(parts, p)
	}
	return parts, nil
}

// partHead returns the headers of a part, and their size with the blank line.
func partHead(data []byte) (lines []string, size int) {
	for at := 0; ; {
		end := bytes.IndexByte(data[at:], '\n')
		if end < 0 {
			return nil, -1
		}
		line := strings.TrimRight(string(data[at:at+end]), "\r")
		if at += end + 1; line == "" {
			return lines, at
		}
		lines = append(lines, line)
	}
}

func disposition(lines []string) (name string, f *file) {
	contentType := ""
	for _, line := range lines {
		header, value, _ := strings.Cut(line, ":")
		switch value = strings.TrimSpace(value); strings.ToLower(strings.TrimSpace(header)) {
		case "content-type":
			contentType = value
		case "content-disposition":
			params := parameters(value)
			name = unescapeName(params["name"])
			if filename, found := params["filename"]; found {
				f = &file{name: unescapeName(filename)}
			}
		}
	}
	if f != nil {
		f.contentType = contentType
	}
	return name, f
}

// parameters reads those of a Content-Disposition. Servers accept more than the standard,
// such as name=a[]: what it refuses is read as they do, and the first of a name counts.
func parameters(value string) map[string]string {
	if _, all, err := mime.ParseMediaType(value); err == nil {
		return all
	}
	all := map[string]string{}
	_, rest, _ := strings.Cut(value, ";")
	for rest != "" {
		name, after, found := strings.Cut(rest, "=")
		if !found {
			break
		}
		name = strings.ToLower(strings.TrimSpace(name[strings.LastIndexByte(name, ';')+1:]))
		var text string
		if quoted, is := strings.CutPrefix(strings.TrimLeft(after, " \t"), `"`); is {
			text, rest = quotedText(quoted)
			_, rest, _ = strings.Cut(rest, ";")
		} else {
			text, rest, _ = strings.Cut(after, ";")
			text = strings.TrimSpace(text)
		}
		if _, known := all[name]; !known {
			all[name] = text
		}
	}
	return all
}

// quotedText reads a text until its closing quote, and returns what follows.
func quotedText(s string) (text, rest string) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '"':
			return b.String(), s[i+1:]
		case s[i] == '\\' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\'):
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String(), ""
}

// The browsers write these three in a name, and nothing else.
var (
	escapeName   = strings.NewReplacer(`"`, "%22", "\r", "%0D", "\n", "%0A").Replace
	unescapeName = strings.NewReplacer("%22", `"`, "%0D", "\r", "%0A", "\n").Replace
)

func writePart(b []byte, mark string, f field) []byte {
	b = append(b, "--"+mark+"\r\nContent-Disposition: form-data; name=\""+escapeName(f.name)+"\""...)
	if f.file != nil {
		b = append(b, "; filename=\""+escapeName(f.file.name)+"\""...)
		if f.file.contentType != "" {
			b = append(b, "\r\nContent-Type: "+f.file.contentType...)
		}
	}
	return append(append(append(b, "\r\n\r\n"...), f.value...), "\r\n"...)
}

func writeMultipart(fields []field) (body []byte, contentType string) {
	mark := ""
	for used := true; used; {
		mark = "----voight" + rand.Text()
		used = slices.ContainsFunc(fields, func(f field) bool { return strings.Contains(f.name+f.value, mark) })
	}
	for _, f := range fields {
		body = writePart(body, mark, f)
	}
	return append(body, "--"+mark+"--\r\n"...), "multipart/form-data; boundary=" + mark
}

// multipart changes a field in place.
func (e *Edit) multipart(content []byte, contentType string) ([]byte, error) {
	parts, err := parseMultipart(content, contentType)
	if err != nil {
		return nil, err
	}
	var value []byte
	if e.Op != opRemove {
		if value, err = e.Text(); err != nil {
			return nil, err
		}
	}
	mark, _ := boundary(contentType)
	if bytes.Contains(value, []byte(mark)) && !e.Raw {
		return nil, errors.New("the value has the boundary of the body: add raw to send it as it is")
	}
	if e.Op == opAdd {
		at := bytes.Index(content, []byte("--"+mark)) // where the first part would be
		if len(parts) > 0 {
			at = parts[len(parts)-1].to
			if at < len(content) && content[at] != '-' { // after the line ending
				at += bytes.IndexByte(content[at:], '\n') + 1
			}
		}
		return slices.Concat(content[:at], writePart(nil, mark, field{name: e.Name, value: string(value)}), content[at:]), nil
	}
	var found []part
	var names []string
	for _, p := range parts {
		if p.name == e.Name {
			found = append(found, p)
		} else {
			names = append(names, p.name)
		}
	}
	if len(found) == 0 {
		return nil, noneNamed("fields", e.Name, names)
	}
	picked, err := e.pick(len(found), fmt.Sprintf("fields are named %q", e.Name))
	if err != nil {
		return nil, err
	}
	out := bytes.Clone(content)
	for _, i := range slices.Backward(picked) {
		p := found[i]
		// A part without content may leave no line ending to the delimiter that follows.
		bare := content[p.to] == '-'
		if e.Op == opSet {
			text := value
			if bare && len(value) > 0 {
				text = append(slices.Clip(value), lineEnding(content[:p.start])...)
			}
			out = slices.Replace(out, p.start, p.end, text...)
		} else {
			from, to := p.from, p.to
			if bare && from > 0 {
				from += bytes.IndexByte(content[from:], '-') // it keeps that of this one
			}
			if from == 0 && to < len(content) && content[to] != '-' {
				to += bytes.IndexByte(content[to:], '\n') + 1 // nothing is before the first one
			}
			out = slices.Delete(out, from, to)
		}
	}
	return out, nil
}

// lineEnding is that of a text that ends with one.
func lineEnding(text []byte) string {
	if bytes.HasSuffix(text, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}
