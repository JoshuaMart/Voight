package service

import (
	"slices"
	"strings"
)

// browserHeaders is the word that stands for the headers of a browser in the setting. It
// is what a project has until the owner gives another list.
const browserHeaders = "default"

// browser are the headers of Chrome that change what a site answers. Its Sec-Fetch and
// sec-ch-ua are left out: they tell how a page made the request, which would be false for
// a call of an API. The version is to be raised now and then.
var browser = []Field{
	{Name: "User-Agent", Value: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/159.0.0.0 Safari/537.36"},
	{Name: "Accept", Value: "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8"},
	{Name: "Accept-Encoding", Value: "gzip, deflate, br, zstd"},
	{Name: "Accept-Language", Value: "en-US,en;q=0.9"},
}

// notByDefault are the headers that no setting may add to every request: Voight writes
// the first ones from the request, and the others are those of an identity, which keeps
// them on its hosts and out of what an agent reads.
var notByDefault = map[string]string{
	"host":                "Voight writes it from the URL",
	"content-length":      "Voight writes it from the body",
	"transfer-encoding":   "it says how the body is written",
	"cookie":              "make an identity, and send as it",
	"authorization":       "make an identity, and send as it",
	"proxy-authorization": "make an identity, and send as it",
}

// DefaultHeaders are the headers that a list of the setting stands for. Of two with one
// name, the last one counts.
func DefaultHeaders(list []string) ([]Field, error) {
	var all []Field
	put := func(h Field) {
		if i := slices.IndexFunc(all, func(o Field) bool { return strings.EqualFold(o.Name, h.Name) }); i >= 0 {
			all[i] = h
			return
		}
		all = append(all, h)
	}
	for _, one := range list {
		if strings.EqualFold(strings.TrimSpace(one), browserHeaders) {
			for _, h := range browser {
				put(h)
			}
			continue
		}
		h, err := ParseField(one)
		if err != nil {
			return nil, invalid("%q is not a header such as \"Name: value\", nor the word %s", one, browserHeaders)
		}
		if strings.ContainsFunc(h.Name, func(r rune) bool { return r <= ' ' || r > '~' || strings.ContainsRune(`:"(),/;<=>?@[\]{}`, r) }) || strings.ContainsAny(h.Value, "\r\n\x00") {
			return nil, invalid("%q is no header that every request may have", one)
		}
		if why, no := notByDefault[strings.ToLower(h.Name)]; no {
			return nil, invalid("%s cannot be a header of every request: %s", h.Name, why)
		}
		if strings.Contains(h.Value, "{{") {
			return nil, invalid("%s: a name such as {{oob}} works in a request, not in a header of every request", h.Name)
		}
		put(h)
	}
	return all, nil
}

// withDefaults puts the headers of the project before those given, which replace the
// ones of the same name.
func withDefaults(defaults, given []Field) []Field {
	all := slices.DeleteFunc(slices.Clone(defaults), func(h Field) bool { return named(given, h.Name) })
	return append(all, given...)
}
