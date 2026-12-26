// Package web is the interface: the source of the page, and the files built from
// it, which the program carries.
package web

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed all:dist
var dist embed.FS

const index = "index.html"

// Handler serves the interface. A path that is no file is one of its screens, so
// it gets the page.
func Handler() http.Handler {
	site, err := fs.Sub(dist, "dist/site")
	if err != nil {
		panic(err) // the path is valid
	}
	return handler(site)
}

func handler(site fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "the interface is only read", http.StatusMethodNotAllowed)
			return
		}
		// The rest of the policy is in the page.
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-cache")
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if info, err := fs.Stat(site, name); err == nil && !info.IsDir() && name != index {
			if strings.HasPrefix(name, "_app/immutable/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			http.ServeFileFS(w, r, site, name)
			return
		}
		if strings.HasPrefix(name, "_app/") {
			http.NotFound(w, r) // of another version: a page here would be read as a script
			return
		}
		page, err := fs.ReadFile(site, index)
		if err != nil {
			http.Error(w, "this program was built without its interface: run \"pnpm run web:build\", then build it again", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
	})
}
