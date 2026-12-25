package service

import (
	"bytes"
	"compress/gzip"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type harFile struct {
	Log struct {
		Version string
		Comment string
		Entries []struct {
			StartedDateTime string
			Request         struct {
				Method, URL string
				Headers     []harField
				Cookies     []harCookie
				QueryString []harField
				PostData    *struct {
					Text   string
					Params []harField
					Base64 []byte `json:"_base64"`
				}
				BodySize int
			}
			Response struct {
				Status  int
				Headers []harField
				Cookies []harCookie
				Content struct {
					Size, Compression int
					Text, Encoding    string
				}
			}
			Comment  string
			Type     string         `json:"_resourceType"`
			Messages []harWebSocket `json:"_webSocketMessages"`
		}
	}
}

func readHAR(t *testing.T, path string) harFile {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file harFile
	if err := json.Unmarshal(content, &file, json.MatchCaseInsensitiveNames(true)); err != nil {
		t.Fatalf("%v in\n%s", err, content)
	}
	return file
}

func TestExportHAR(t *testing.T) {
	s := newTest(t)
	page := newLab(t, response("Content-Encoding: gzip\r\nSet-Cookie: s=1; Path=/; HttpOnly\r\nContent-Type: text/html\r\n", string(zipped(t, strings.Repeat("hello ", 100)))))
	mustSend(t, s, rawRequest(page.Target, "POST /form?q=a%20b HTTP/1.1\r\nHost: a\r\nCookie: x=1; y=2\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 7\r\n\r\nk=v%21&"))
	odd := newLab(t, "HTTP/1.1 103 Early\r\n\r\n"+response("", "\xff\xfe")+"HTTP/1.1 200 OK\r\n\r\n")
	mustSend(t, s, rawRequest(odd.Target, "PUT /odd HTTP/1.1\nHost : a\nContent-Length: 2\n\n\xff\x00"))
	silent := newLab(t, "")
	r := rawRequest(silent.Target, "GET /silent HTTP/1.1\r\nHost: a\r\n\r\n")
	r.TimeoutMS = 50
	mustSend(t, s, r)
	if _, err := s.Note(t.Context(), "owner", NoteRequest{ID: "e1", Text: "look here", Tag: []string{"idor"}}); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "all.har")
	export, err := s.ExportHAR(t.Context(), Owner, HARRequest{File: path})
	if err != nil || export.Exchanges != 3 {
		t.Fatalf("got %+v, %v", export, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("got %v, %v", info.Mode(), err)
	}
	file := readHAR(t, path)
	if file.Log.Version != "1.2" || len(file.Log.Entries) != 3 || !strings.Contains(file.Log.Comment, `"test"`) {
		t.Fatalf("got %+v", file)
	}
	e := file.Log.Entries[0]
	if e.Request.Method != "POST" || e.Request.URL != page.url("/form?q=a%20b") || e.Request.QueryString[0] != (harField{"q", "a b"}) ||
		len(e.Request.Cookies) != 2 || e.Request.PostData.Text != "k=v%21&" || e.Request.PostData.Params[0] != (harField{"k", "v!"}) || len(e.Request.Headers) != 4 {
		t.Errorf("got request %+v", e.Request)
	}
	if c := e.Response.Content; e.Response.Status != 200 || c.Text != strings.Repeat("hello ", 100) || c.Size != 600 || c.Compression <= 0 ||
		len(e.Response.Cookies) != 1 || !e.Response.Cookies[0].HTTPOnly {
		t.Errorf("got response %+v", e.Response)
	}
	// A plain exchange loses nothing, and what HAR has no field for is said.
	if e.Comment != "e1 by owner. tags: idor. note by owner: look here" {
		t.Errorf("got %q", e.Comment)
	}
	e = file.Log.Entries[1]
	for _, lost := range []string{lostHead, lostBinary, lostInterim, lostLeftover, lostUncertainty} {
		if !strings.Contains(e.Comment, lost) {
			t.Errorf("%q is not in %q", lost, e.Comment)
		}
	}
	if string(e.Request.PostData.Base64) != "\xff\x00" || e.Request.PostData.Text != "" || e.Response.Content.Encoding != "base64" || e.Response.Content.Text != "//4=" {
		t.Errorf("got %+v", e)
	}
	if e = file.Log.Entries[2]; e.Response.Status != 0 || !strings.Contains(e.Comment, "ended by: timeout") || !strings.Contains(e.Comment, lostNoResponse) {
		t.Errorf("got %+v", e)
	}
	total := 0
	for _, l := range export.Lost {
		total += l.Exchanges
	}
	if total != 6 {
		t.Errorf("got %+v", export.Lost)
	}

	// Never over a file, and nothing is left of an export that fails.
	if _, err := s.ExportHAR(t.Context(), Owner, HARRequest{File: path}); kindOf(err) != KindInvalid {
		t.Errorf("got %v", err)
	}
	if _, err := s.ExportHAR(t.Context(), Owner, HARRequest{File: "relative.har"}); kindOf(err) != KindInvalid {
		t.Errorf("got %v", err)
	}
	some := filepath.Join(t.TempDir(), "some.har")
	if export, err = s.ExportHAR(t.Context(), Owner, HARRequest{File: some, SearchRequest: SearchRequest{Method: "POST", Text: "HELLO"}}); err != nil || export.Exchanges != 1 {
		t.Errorf("got %+v, %v", export, err)
	}
	none := filepath.Join(t.TempDir(), "none.har")
	if export, err = s.ExportHAR(t.Context(), Owner, HARRequest{File: none, SearchRequest: SearchRequest{Path: "/nothing"}}); err != nil || export.Exchanges != 0 || len(readHAR(t, none).Log.Entries) != 0 {
		t.Errorf("got %+v, %v", export, err)
	}
}

// A body past what is kept, and a send that did not leave.
func TestExportHARPartial(t *testing.T) {
	s := newTest(t)
	large := newLab(t, response("", strings.Repeat("x", 11<<20)))
	mustSend(t, s, rawRequest(large.Target, "GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	if _, err := s.Send(t.Context(), "owner", SendRequest{URL: "http://127.0.0.1:1/"}); kindOf(err) != KindNotSent {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "a.har")
	if _, err := s.ExportHAR(t.Context(), Owner, HARRequest{File: path}); err != nil {
		t.Fatal(err)
	}
	file := readHAR(t, path)
	if e := file.Log.Entries[0]; e.Response.Content.Size != 10<<20 || !strings.Contains(e.Comment, lostCut) || strings.Contains(e.Comment, lostDecoding) {
		t.Errorf("got %d bytes, %q", e.Response.Content.Size, e.Comment)
	}
	if e := file.Log.Entries[1]; e.Response.Status != 0 || !strings.Contains(e.Comment, "not sent: ") || !strings.Contains(e.Comment, lostNotSent) {
		t.Errorf("got %+v", e)
	}
}

func zipped(t *testing.T, text string) []byte {
	t.Helper()
	var packed bytes.Buffer
	w := gzip.NewWriter(&packed)
	if _, err := w.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return packed.Bytes()
}
