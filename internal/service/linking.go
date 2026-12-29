package service

import (
	"bytes"
	"encoding/json/v2"
	"path"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

// A textKind is what a response is, for its links.
type textKind int

const (
	noLinks textKind = iota
	isHTML
	isScript
	isXML // a feed, the capabilities of a service, a list of pages
	isMarkdown
	isJSON
)

// textKindOf tells what to read the links of a response as, by its type and its path.
func textKindOf(contentType, target string) textKind {
	kind := strings.ToLower(contentType)
	target, _, _ = strings.Cut(target, "?")
	switch extension := strings.ToLower(path.Ext(target)); {
	case strings.Contains(kind, "html"):
		return isHTML
	case strings.Contains(kind, "javascript"), strings.Contains(kind, "ecmascript"):
		return isScript
	case strings.Contains(kind, "json"):
		return isJSON
	case strings.Contains(kind, "xml"):
		return isXML
	case strings.Contains(kind, "markdown"), strings.Contains(kind, "text/plain") && (extension == ".md" || extension == ".markdown"):
		return isMarkdown
	}
	return noLinks
}

// readLinks reads a response as its kind asks.
func readLinks(content []byte, kind textKind) *document {
	switch kind {
	case isScript:
		return &document{scripts: []docScript{{code: string(content)}}}
	case isXML:
		d := &document{}
		d.readXML(content, false)
		return d
	case isMarkdown:
		return readMarkdown(content)
	case isJSON:
		return readJSON(string(content))
	}
	return readPage(content)
}

// wholeAddress is a text that is an address and nothing else, as in <loc>.
var wholeAddress = regexp.MustCompile(`^https?://[^\s<>"']+$`)

// readXML takes the attributes that hold an address, and the elements that are one. The
// names of the namespaces and of the schemas are no links.
func (d *document) readXML(content []byte, comment bool) {
	z := html.NewTokenizer(bytes.NewReader(content))
	z.AllowCDATA(true)
	for {
		switch z.Next() {
		case html.ErrorToken:
			return
		case html.CommentToken:
			if inside := z.Text(); !comment && bytes.IndexByte(inside, '<') >= 0 {
				d.readXML(bytes.Clone(inside), true)
			}
		case html.TextToken:
			if text := strings.TrimSpace(string(z.Text())); wholeAddress.MatchString(text) {
				d.links = append(d.links, docLink{text, comment})
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			_, attributes := readTag(z)
			z.NextIsNotRawText() // <Title/> is no title of a page
			for _, name := range []string{"href", "src", "xlink:href"} {
				if address := strings.TrimSpace(attributes[name]); address != "" {
					d.links = append(d.links, docLink{address, comment})
				}
			}
		}
	}
}

var (
	// inlined is [text](address "title"), referred is [name]: address, and written is an
	// address in the text.
	inlined  = regexp.MustCompile(`\]\(\s*<?([^\s()<>]+(?:\([^\s()<>]*\)[^\s()<>]*)*)`)
	referred = regexp.MustCompile(`(?m)^ {0,3}\[[^\]\n]+\]:[ \t]*<?([^\s<>]+)`)
	bareText = regexp.MustCompile("https?://[^\\s<>()\\[\\]\"'`]+")
)

// readMarkdown takes the links of a text, and those of the HTML that it may have.
func readMarkdown(content []byte) *document {
	d := readPage(content)
	d.scripts = nil
	known := map[string]bool{}
	for _, l := range d.links {
		known[l.address] = true
	}
	add := func(address string) {
		if !known[address] {
			known[address] = true
			d.links = append(d.links, docLink{address: address})
		}
	}
	for _, form := range []*regexp.Regexp{inlined, referred} {
		for _, found := range form.FindAllSubmatch(content, maxAddresses) {
			add(string(found[1]))
		}
	}
	for _, found := range bareText.FindAll(content, maxAddresses) {
		add(strings.TrimRight(string(found), ".,;:!?*_"))
	}
	return d
}

var (
	// addressed is the name of a value that is an address, even a relative one.
	addressed = regexp.MustCompile(`(?i)(?:^|[^a-z])(?:url|uri|href|link|src|endpoint|action|path)s?$|(?:Url|URL|Uri|URI|Href|Link|Src|Endpoint|Path)s?$`)
	// filled is what a program puts a value in: /users/{id}.
	filled = regexp.MustCompile(`\$?\{([^{}]*)\}`)
)

// maxJSONText bounds a text that may be an address.
const maxJSONText = 2000

// readJSON takes the texts that are addresses, and the names that are paths, as in the
// description of an API. The texts are read one by one: several documents one after the
// other, or one without its end, have theirs too.
func readJSON(content string) *document {
	d := &document{}
	name := "" // of the value, or of the list that has it
	known := map[string]bool{}
	for i := 0; i < len(content); i++ {
		if content[i] != '"' {
			continue
		}
		end, escaped := i+1, false
		for end < len(content) && content[end] != '"' {
			if content[end] == '\\' {
				escaped = true
				end++
			}
			end++
		}
		if end >= len(content) {
			break
		}
		text := content[i+1 : end]
		i = end
		if len(text) > maxJSONText {
			text = ""
		} else if escaped {
			var plain string
			if json.Unmarshal([]byte(`"`+text+`"`), &plain) != nil {
				plain = ""
			}
			text = plain
		}
		next := skipBlank(content, end+1)
		isName := next < len(content) && content[next] == ':'
		if isName {
			name = text
		}
		if text == "" || known[text] || isName && text[0] != '/' {
			continue
		}
		link, found := jsonAddress(text, name)
		if !found {
			continue
		}
		if len(known) == maxAddresses {
			d.left = true
			break
		}
		known[text] = true
		if link {
			d.links = append(d.links, docLink{address: text})
		} else {
			d.texts = append(d.texts, mention{text: filled.ReplaceAllString(text, "${$1}")})
		}
	}
	return d
}

// jsonAddress tells an address from another text. One that has a place for a value, or that
// is relative to something not known, is only a likely one, and no link.
func jsonAddress(text, name string) (link, ok bool) {
	bare := text
	if strings.Contains(text, "{") {
		bare = filled.ReplaceAllString(text, "0")
	}
	if endOfAddress(bare) >= 0 {
		return false, false
	}
	switch {
	case strings.HasPrefix(text, "http://"), strings.HasPrefix(text, "https://"):
		return bare == text, len(text) > len("https://")
	case strings.HasPrefix(text, "/"):
		return bare == text, rooted.MatchString(text) && !system.MatchString(text) && !strings.ContainsAny(bare, "()*")
	case media.MatchString(text), strings.ContainsAny(strings.SplitN(bare, "?", 2)[0], ":,()*@;[]"), strings.HasPrefix(text, "."), !letters.MatchString(bare):
		return false, false
	}
	return false, dynamic.MatchString(bare) || queried.MatchString(bare) || exposed.MatchString(bare) && strings.Contains(bare, "/") || strings.Contains(bare, "/") && addressed.MatchString(name)
}
