package mask

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
)

// commonLength is the length from which a value is no common word.
const commonLength = 12

// secretName is what the names of the cookies that hold a session or a key have.
var secretName = regexp.MustCompile(`(?i)sess|^s?sid$|[._-]sid$|auth|token|jwt|key|secret|csrf|xsrf|forgery|pass|pwd|otp|remember|credential`)

// isCommon reports whether the value of a cookie is a word or a small number, such as
// theme=default or uid=100002. Hidden everywhere, it would take words out of the pages,
// and the identifiers that a test of access control needs.
func isCommon(name, value string) bool {
	if len(value) < MinLength || len(value) >= commonLength || secretName.MatchString(name) {
		return false
	}
	letters, digits := 0, 0
	for _, c := range []byte(value) {
		switch {
		case c >= '0' && c <= '9':
			digits++
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			letters++
		}
	}
	return letters == len(value) || digits == len(value)
}

// learn is [Index.Add] for what a header has.
func (x *Index) learn(name, value string, others ...string) {
	cookie, found := strings.CutPrefix(name, Cookie+".")
	if !found || !isCommon(cookie, value) {
		x.Add(name, value, others...)
		return
	}
	x.mu.RLock()
	declared := slices.Contains(x.cookies, strings.ToLower(cookie))
	x.mu.RUnlock()
	if declared {
		x.Add(name, value, others...)
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	h := x.hash([]byte(value))
	_, secret := x.patterns[h]
	if _, known := x.common[h]; !known && !secret {
		x.common[h] = x.label(name, false)
	}
}

// declare makes secrets of the values of a cookie. It returns true when some of them
// were common words until then.
func (x *Index) declare(name string) (more bool) {
	name = readable(name)
	if !x.watch(&x.cookies, strings.ToLower(name)) {
		return false
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	for _, id := range x.common {
		more = more || strings.EqualFold(x.labels[id].name, Cookie+"."+name)
	}
	return more
}

// words returns the places of the common words in the headers of the cookies that a text
// shows.
func (x *Index) words(text []byte) (all []span) {
	if len(x.common) == 0 {
		return nil
	}
	within := false // a header that the next line may go on with
	for at := 0; at < len(text); {
		end := len(text)
		if i := bytes.IndexAny(text[at:], "\r\n"); i >= 0 {
			end = at + i
		}
		start, line := at, text[at:end]
		if at = end + 1; end+1 < len(text) && text[end] == '\r' && text[end+1] == '\n' {
			at++
		}
		folded := len(line) > 0 && (line[0] == ' ' || line[0] == '\t')
		if !within || !folded {
			name, _, found := bytes.Cut(line[:min(len(line), maxName)], []byte(":"))
			start += len(name) + 1
			name = bytes.TrimSpace(name)
			within = found && (bytes.EqualFold(name, []byte(Cookie)) || bytes.EqualFold(name, []byte(SetCookie)))
		}
		if !within {
			continue
		}
		for start < end {
			pair := text[start:end]
			if i := bytes.IndexByte(pair, ';'); i >= 0 {
				pair = pair[:i]
			}
			if i := bytes.IndexByte(pair, '='); i >= 0 {
				value := bytes.TrimSpace(pair[i+1:])
				if id, known := x.common[x.hash(value)]; known {
					from := start + i + 1 + bytes.Index(pair[i+1:], value)
					all = append(all, span{start: from, end: from + len(value), label: id})
				}
			}
			start += len(pair) + 1
		}
	}
	return all
}

// Field is [Index.String] for the value of a header that is shown without its name.
func (x *Index) Field(name, value string) string {
	if !strings.EqualFold(name, Cookie) && !strings.EqualFold(name, SetCookie) {
		return x.String(value)
	}
	const start = Cookie + ": "
	return strings.TrimPrefix(x.String(start+value), start)
}
