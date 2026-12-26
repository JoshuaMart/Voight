package mask

import (
	"bytes"
	"slices"
	"strings"
)

// maxName is the length up to which the name of a header is looked at.
const maxName = 100

// The kinds of what an identity declares.
const (
	kindCookie = "cookie"
	kindHeader = "header"
	kindToken  = "token"
)

// Own learns a value that an identity declares. Its label has the name of the identity,
// and takes the place of the one that the value had, such as cookie.session. It returns
// true when the names of headers and tokens to look for changed: what was read before
// may have more.
func (x *Index) Own(identity, kind, name, value string) (more bool) {
	if x == nil {
		return false
	}
	add := func(name, value string, others ...string) { x.add(identity+"."+name, value, others, true) }
	lower := strings.ToLower(name)
	switch kind {
	case kindCookie:
		cookie(name+"="+value, add)
		return x.declare(name)
	case kindHeader:
		header(name, value, true, add)
		if !slices.Contains(headers, lower) {
			more = x.watch(&x.headers, lower)
		}
		return more
	}
	add(kindToken+"."+readable(name), strings.TrimSpace(value))
	return x.watch(&x.tokens, lower)
}

func (x *Index) watch(names *[]string, name string) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	if slices.Contains(*names, name) {
		return false
	}
	*names = append(slices.Clone(*names), name) // the others may be reading the list
	return true
}

// parameters learns the values that a text gives to the tokens: in JSON, in a form or a
// query, or in the field of a page.
func (x *Index) parameters(data []byte, names []string) {
	if len(names) == 0 {
		return
	}
	folded := bytes.ToLower(data)
	if len(folded) != len(data) { // the offsets would not be the same
		folded = data
	}
	for _, name := range names {
		for at := 0; ; {
			i := bytes.Index(folded[at:], []byte(name))
			if i < 0 {
				break
			}
			start, end := at+i, at+i+len(name)
			at = end
			if start > 0 && isWord(data[start-1]) || end < len(data) && isWord(data[end]) {
				continue
			}
			value := assigned(data[end:])
			if value == nil {
				value = fieldValue(data, folded, start)
			}
			if looksRandom(value) && !x.knows(value) {
				x.Add(kindToken+"."+readable(name), string(value))
			}
		}
	}
}

// knows tells whether a value is known in another form: that of a page has escapes.
func (x *Index) knows(value []byte) bool {
	for range layers {
		h := x.hash(value)
		x.mu.RLock()
		_, known := x.patterns[h]
		x.mu.RUnlock()
		if known {
			return true
		}
		if value, _ = unescape(value); value == nil {
			return false
		}
	}
	return false
}

func isWord(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

// maxToken bounds the value of a token looked for in a text.
const maxToken = 8 << 10

// assigned reads the value after a name: "name":"value", name=value.
func assigned(rest []byte) []byte {
	rest = bytes.TrimLeft(bytes.TrimPrefix(bytes.TrimPrefix(rest[:min(len(rest), maxToken)], []byte(`\`)), []byte(`"`)), " \t'")
	if len(rest) == 0 || rest[0] != ':' && rest[0] != '=' {
		return nil
	}
	rest = bytes.TrimPrefix(bytes.TrimLeft(rest[1:], " \t"), []byte(`\`))
	if len(rest) > 0 && (rest[0] == '"' || rest[0] == '\'') {
		end := bytes.IndexByte(rest[1:], rest[0])
		if end < 0 {
			return nil
		}
		return bytes.TrimSuffix(rest[1:1+end], []byte(`\`))
	}
	end := bytes.IndexAny(rest, "&;,<>()[]{}\"' \t\r\n")
	if end < 0 {
		return rest
	}
	if rest[end] == '(' {
		return nil // the call of a function
	}
	return rest[:end]
}

// fieldValue reads the value of <input name="name" value="...">, in any order. start is
// where the name is.
func fieldValue(data, folded []byte, start int) []byte {
	const far = 2 << 10
	from := bytes.LastIndexByte(data[max(0, start-far):start], '<')
	to := bytes.IndexByte(data[start:min(len(data), start+maxToken)], '>')
	if from < 0 || to < 0 {
		return nil
	}
	from += max(0, start-far)
	for _, attribute := range []string{" value=", " content="} {
		if i := bytes.Index(folded[from:start+to], []byte(attribute)); i >= 0 {
			return assigned(data[from+i+len(attribute)-1 : start+to])
		}
	}
	return nil
}

// looksRandom tells a token from a word of a program or of a form.
func looksRandom(value []byte) bool {
	if len(value) < MinLength {
		return false
	}
	return len(value) >= 16 && bytes.IndexByte(value, ' ') < 0 || bytes.ContainsAny(value, "0123456789")
}
