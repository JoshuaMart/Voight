package sitemap

import (
	"path"
	"slices"
	"strings"
)

// static are the files that only make a page look or work, with what their type starts
// with.
var static = map[string][]string{
	".css": {"text/css"}, ".map": {"application/json", "application/octet-stream", "text/plain"},
	".js": {"text/javascript", "application/javascript", "application/x-javascript"}, ".mjs": {"text/javascript", "application/javascript"},
	".png": {"image/"}, ".jpg": {"image/"}, ".jpeg": {"image/"}, ".gif": {"image/"}, ".svg": {"image/"}, ".webp": {"image/"},
	".avif": {"image/"}, ".bmp": {"image/"}, ".ico": {"image/"},
	".woff": fonts, ".woff2": fonts, ".ttf": fonts, ".otf": fonts, ".eot": fonts,
}

var fonts = []string{"font/", "application/font", "application/x-font", "application/vnd.ms-fontobject", "application/octet-stream", "binary/octet-stream"}

// versions are the parameters that only name a version of a file.
var versions = []string{"v", "ver", "version", "_", "t", "ts", "hash", "rev", "cb"}

// Static reports whether the route is a file with nothing to test: a style, a script, an
// image or a font, by its name and by the type of every answer. One that somebody replayed
// is not, nor one with an identifier, or with a parameter that does not name a version.
func (r *Route) Static() bool {
	if r.Method != "GET" && r.Method != "HEAD" || r.Replayed > 0 || len(r.Template) == 0 {
		return false
	}
	last := r.Template[len(r.Template)-1]
	types := static[strings.ToLower(path.Ext(last.Text))]
	if types == nil || len(r.Types) == 0 {
		return false
	}
	for _, s := range r.Template {
		if s.Kind != Literal && s.Kind != Hex {
			return false
		}
	}
	for _, p := range r.Params {
		if p.Part != PartPath && (p.Part != "query" || !slices.Contains(versions, strings.ToLower(p.Name))) {
			return false
		}
	}
	return !slices.ContainsFunc(r.Types, func(t string) bool {
		return !slices.ContainsFunc(types, func(start string) bool { return strings.HasPrefix(strings.ToLower(t), start) })
	})
}
