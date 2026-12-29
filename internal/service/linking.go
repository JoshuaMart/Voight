package service

import (
	"bytes"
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
		return &document{scripts: []string{string(content)}}
	case isXML:
		d := &document{}
		d.readXML(content, false)
		return d
	case isMarkdown:
		return readMarkdown(content)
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
