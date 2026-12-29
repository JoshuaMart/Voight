package service

import (
	"bytes"
	"strings"

	"golang.org/x/net/html"
)

// kindField is the value of a field of a page, in the name of a value of an exchange.
const kindField = "field"

// A document is what an HTML text has of links and of forms. It is read tag by tag,
// without making a tree: the text comes from a target, and may be of any shape and size.
type document struct {
	base     string
	links    []docLink
	forms    []docForm
	controls []control
	scripts  []docScript // what the page holds itself, the handlers of its tags included
	// texts are likely addresses that no script has, and left is true when there are more.
	texts []mention
	left  bool
}

type docLink struct {
	address string
	comment bool // it is in a comment of the page
}

type docScript struct {
	code string
	// handler is true for an attribute such as onclick: it has no names of modules.
	handler bool
}

type docForm struct {
	id, method, action, encoding string
	comment                      bool
}

// A control is an input, a select, a text area, a button, or a meta tag with a name, where
// some pages put their token.
type control struct {
	name, kind, value string
	form              int    // in the forms of the page, or -1
	owner             string // the id of the form that it names itself
	unchecked         bool   // a box that a browser would not send
	comment           bool
}

// The kinds of a [control] that are not the type of an input.
const (
	kindMeta     = "meta"
	kindSelect   = "select"
	kindTextarea = "textarea"
)

// maxOption is from where the text of an option is not read on: it may be in as many pieces
// as the page wants.
const maxOption = 1000

// linking are the attributes that hold an address, on any tag.
var linking = []string{"href", "src", "formaction", "data-url", "data-href"}

// handlers are the attributes that hold a script, and that send somebody somewhere.
var handlers = []string{"onclick", "onsubmit", "onchange", "onload"}

func readPage(content []byte) *document {
	d := &document{}
	d.read(content, false)
	forms := map[string]int{}
	for i, f := range d.forms {
		if _, known := forms[f.id]; !known && f.id != "" {
			forms[f.id] = i
		}
	}
	for i := range d.controls {
		if at, known := forms[d.controls[i].owner]; known {
			d.controls[i].form = at
		}
	}
	return d
}

// field returns the values that the page gives to a name, as a browser would send them.
func (d *document) field(name string) (values [][]byte) {
	for _, c := range d.controls {
		if c.name == name && !c.comment && !c.unchecked {
			values = append(values, []byte(c.value))
		}
	}
	return values
}

func (d *document) read(content []byte, comment bool) {
	form := -1
	// The text area or the select whose content comes, or -1. A select has the value of its
	// first option, unless another one is selected.
	filled, options, selected, reading := -1, 0, false, false
	script := false
	link := func(address string) {
		if address = strings.TrimSpace(address); address != "" {
			d.links = append(d.links, docLink{address, comment})
		}
	}
	z := html.NewTokenizer(bytes.NewReader(content))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return
		case html.CommentToken:
			if inside := z.Text(); !comment && bytes.IndexByte(inside, '<') >= 0 {
				d.read(bytes.Clone(inside), true)
			}
		case html.TextToken:
			if script {
				d.scripts = append(d.scripts, docScript{code: string(z.Text())})
				script = false
			}
			if filled < 0 {
				continue
			}
			if c := &d.controls[filled]; c.kind == kindTextarea {
				text := string(z.Text())
				c.value += strings.TrimPrefix(strings.TrimPrefix(text, "\r"), "\n") // HTML drops the first line end
			} else if reading && len(c.value) < maxOption {
				c.value = strings.TrimSpace(c.value + string(z.Text()))
			}
		case html.EndTagToken:
			switch name, _ := z.TagName(); string(name) {
			case "form":
				form = -1
			case kindSelect, kindTextarea:
				filled, reading = -1, false
			case "option":
				reading = false
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			tag, attributes := readTag(z)
			script = false
			for _, name := range handlers {
				if code := attributes[name]; code != "" && !comment {
					d.scripts = append(d.scripts, docScript{code, true})
				}
			}
			has := func(name string) bool { _, has := attributes[name]; return has }
			if tag != "base" {
				for _, name := range linking {
					link(attributes[name])
				}
			}
			add := func(kind string) {
				if attributes["name"] == "" {
					return
				}
				d.controls = append(d.controls, control{
					name: attributes["name"], kind: kind, value: attributes["value"], form: form, owner: attributes["form"], comment: comment,
				})
			}
			switch tag {
			case "noscript", "noframes", "noembed":
				z.NextIsNotRawText() // what a browser without scripts sees is a part of the page too
			case "base":
				if d.base == "" && !comment {
					d.base = attributes["href"]
				}
			case "form":
				d.forms = append(d.forms, docForm{
					id: attributes["id"], method: strings.ToUpper(attributes["method"]), action: attributes["action"], encoding: attributes["enctype"], comment: comment,
				})
				form = len(d.forms) - 1
			case "object":
				link(attributes["data"])
			case "script":
				script = attributes["src"] == "" && attributes["type"] != "application/ld+json" && !comment
			case "meta":
				if to := attributes["content"]; strings.EqualFold(attributes["http-equiv"], "refresh") {
					if at := strings.Index(strings.ToLower(to), "url="); at >= 0 {
						link(strings.Trim(to[at+len("url="):], ` '"`))
					}
				} else if name := attributes["name"]; name != "" {
					d.controls = append(d.controls, control{name: name, kind: kindMeta, value: to, form: -1, comment: comment})
				}
			case "input", "button":
				kind := strings.ToLower(attributes["type"])
				if kind == "" {
					kind = map[string]string{"input": "text", "button": "submit"}[tag]
				}
				before := len(d.controls)
				if add(kind); len(d.controls) > before && (kind == "radio" || kind == "checkbox") {
					c := &d.controls[before]
					if c.unchecked = !has("checked"); !has("value") {
						c.value = "on"
					}
				}
			case kindSelect, kindTextarea:
				delete(attributes, "value")
				before := len(d.controls)
				if add(tag); len(d.controls) > before {
					filled, options, selected, reading = before, 0, false, false
				}
			case "option":
				// A menu that goes somewhere has addresses for values.
				if to := strings.TrimSpace(attributes["value"]); len(to) > 1 && (to[0] == '/' || strings.HasPrefix(to, "http://") || strings.HasPrefix(to, "https://")) {
					link(to)
				}
				if filled < 0 || d.controls[filled].kind != kindSelect {
					continue
				}
				reading = false
				if options++; selected || options > 1 && !has("selected") {
					continue
				}
				selected = has("selected")
				d.controls[filled].value, reading = attributes["value"], !has("value")
			}
		}
	}
}

// readTag returns the name of a tag and its attributes, the first one of each name.
func readTag(z *html.Tokenizer) (tag string, attributes map[string]string) {
	name, more := z.TagName()
	tag, attributes = string(name), map[string]string{}
	for more {
		var key, value []byte
		key, value, more = z.TagAttr()
		if _, known := attributes[string(key)]; !known {
			attributes[string(key)] = string(value)
		}
	}
	return tag, attributes
}
