package daemon

import (
	"bytes"
	"html/template"
	"net/url"
)

// opening sends the browser to the interface. The token is in the fragment, which
// is not sent to the server, and which the interface takes out of the address.
var opening = template.Must(template.New("").Parse(`<!doctype html>
<meta charset="utf-8">
<title>Voight</title>
<script>location.replace({{.}})</script>
`))

// Page writes a page, private to the owner, that opens the interface of the daemon
// that runs, and returns its path.
func (h Home) Page() (string, error) {
	address, token, err := h.Find("")
	if err != nil {
		return "", err
	}
	to := url.URL{Scheme: "http", Host: address, Path: "/", Fragment: "token=" + token}
	var page bytes.Buffer
	if err := opening.Execute(&page, to.String()); err != nil {
		return "", err
	}
	path := h.path("ui.html")
	return path, writeFile(path, page.Bytes())
}
