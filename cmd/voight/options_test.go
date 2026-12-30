package main

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/JoshuaMart/voight/internal/api"
	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/service"
)

// unoffered are the fields of a call that no option gives, and why.
var unoffered = map[string]string{
	"draft.raw":                 "for the editor of the interface",
	"draft.from":                "for the editor of the interface",
	"projects/export-har.limit": "a file has all that the filters select",
	"send.base64":               "a file, or the input, has any bytes",
	"replay.base64":             "a file, or the input, has any bytes",
}

// Each field of a call is given by an option, and each option gives something. The
// commands run here, and a server that only keeps what it receives stands for the daemon.
func TestEachFieldHasAnOption(t *testing.T) {
	home := t.TempDir()
	received := map[string]map[string]bool{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var fields map[string]any
		content, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(content, &fields); err != nil {
			t.Errorf("%s: %v", r.URL.Path, err)
		}
		name := strings.TrimPrefix(r.URL.Path, "/api/")
		if received[name] == nil {
			received[name] = map[string]bool{}
		}
		for field := range fields {
			received[name][field] = true
		}
	}))
	defer server.Close()
	// What a daemon leaves in its folder, whose lock it holds.
	lock, err := os.Create(filepath.Join(home, "daemon.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	sequence := `{"target":"https://lab.test","connections":[{"id":"a","steps":[]}],"timeout_ms":5,"literal":true}`
	address := server.Listener.Addr().(*net.TCPAddr)
	for name, content := range map[string]string{
		"daemon.json": fmt.Sprintf(`{"address":"%s","pid":1}`, address), "token": "test\n", "raw": "GET / HTTP/1.1\r\n\r\n", "sequence": sequence,
	} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("VOIGHT_HOME", home)
	t.Setenv("VOIGHT_AGENT", "")

	raw := filepath.Join(home, "raw")
	filters := "--host h --path p --method GET --status 403 --type t --min-size 1 --max-size 2 --actor owner --as bob --tag g --protocol h2 --sequence s1 --route e1 --not-sent --callback --in request --exact"
	used := map[string]map[string]bool{}
	for _, line := range []string{
		"send --method PUT --header A:b --data x --to https://lab.test --http2 --responses 2 --timeout 1s --literal --json https://lab.test/",
		"send -X PUT -H A:b -d x https://lab.test/",
		"send --to https://lab.test --raw " + raw,
		"replay e1 --set query:a=1 --add query:a=1 --remove query:a --convert json --edit {\"op\":\"convert\",\"to\":\"xml\"} --to https://lab.test --protocol h2 --as bob --noise --responses 2 --timeout 1s --literal --json",
		"replay e1 --raw " + raw,
		"replay e1 --try query:a={}1 --try {\"part\":\"path\",\"values\":[\"/a\"]} --from 1 --keep-going --against e2",
		"replay e1 --dry-run --set query:a=1 --protocol h2 --to https://lab.test",
		"compare e1 e2 --noise --noise-from e3 --from 1 --json",
		"sequence --json " + filepath.Join(home, "sequence"),
		"sequences --actor owner --before s9 --limit 2 --json",
		"search text --before e9 --limit 2 --json " + filters,
		"projects export --har /out.har text --before e9 --json " + filters,
		"read e1 --body --from 1 --length 2 --grep x --regexp --json-path a --json", "read e1 --body --out " + filepath.Join(home, "body"), "read e1 --raw --out -", "read e1 --head", "read e1 --request", "read e1 --response",
		"read e1 --links", "read e1 --interim", "read e1 --leftover", "read e1 --browser --request", "read e1 --messages 3", "read e1 --raw --messages 3",
		"note e1 text --tag a --untag b --json",
		"oob e1 --wait --timeout 1s --after i1 --before i9 --create 1 --ttl 7d --from 1 --length 2 --json",
		"activity bob --kind read --before c9 --limit 2 --json",
		"sitemap e1 --not-tried route --probed --named --as bob --host h --path p --method GET --type t --from 1 --limit 2 --json",
		"sitemap merge e1 e2", "sitemap split e1 --all", "sitemap undo e1",
		`configure --allow h --exclude h --rate 1 --stop-after 2 --never-decrypt h --header default --add-rule {"on":"request","part":"body","action":"add"} --remove-rule r1 --identity {"name":"bob"} --remove-identity eve --history --before 9 --json`,
		"projects create one", "projects delete one", "projects export /out.db", "projects", "proxy --json", "proxy certificate", "rebuild --json",
	} {
		args := strings.Fields(line)
		var out bytes.Buffer
		if code := (&cli{stdin: strings.NewReader(""), stdout: &out, stderr: &out}).run(t.Context(), args); code != 0 {
			t.Errorf("voight %s: %s", line, &out)
		}
		if used[args[0]] == nil {
			used[args[0]] = map[string]bool{}
		}
		for _, arg := range args[1:] {
			if strings.HasPrefix(arg, "-") {
				used[args[0]][strings.TrimLeft(arg, "-")] = true
			}
		}
	}

	requests := map[string]any{
		"send": service.SendRequest{}, "replay": service.ReplayRequest{}, "draft": service.DraftRequest{}, "compare": service.CompareRequest{}, "sequence": service.SequenceRequest{},
		"sequences": service.SequencesRequest{}, "search": service.SearchRequest{}, "projects/export-har": service.HARRequest{}, "read": service.ReadRequest{}, "raw": api.RawRequest{},
		"note": service.NoteRequest{}, "oob": service.OOBRequest{}, "activity": service.ActivityRequest{}, "sitemap": service.SitemapRequest{}, "configure": service.ConfigureRequest{},
		"projects/open": api.OpenRequest{}, "projects/delete": api.DeleteRequest{}, "projects/export": api.ExportRequest{}, "projects": struct{}{}, "proxy": struct{}{}, "proxy/certificate": struct{}{}, "rebuild": struct{}{},
	}
	for name, request := range requests {
		for _, field := range reflect.VisibleFields(reflect.TypeOf(request)) {
			field, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if field != "" && !received[name][field] && unoffered[name+"."+field] == "" {
				t.Errorf("no option gives %s.%s: add one, or say why above", name, field)
			}
		}
	}
	for name := range received {
		if requests[name] == nil {
			t.Errorf("the call %s is not looked at", name)
		}
	}
	// An option that this test does not try could give nothing.
	for _, command := range slices.Sorted(maps.Keys(used)) {
		var help bytes.Buffer
		(&cli{stdin: strings.NewReader(""), stdout: &help, stderr: &help}).run(t.Context(), []string{command, "--help"})
		for _, option := range regexp.MustCompile(`(?m)^  -(\w[\w-]*)`).FindAllStringSubmatch(help.String(), -1) {
			if !used[command][option[1]] {
				t.Errorf("voight %s --%s is not tried here", command, option[1])
			}
		}
	}
}

// The value of an edit is a text, but for one that is JSON in a JSON body.
func TestEdits(t *testing.T) {
	for _, test := range []struct{ op, given, want string }{
		{"set", "json:user.role=admin", `{"op":"set","part":"json","name":"user.role","value":"admin"}`},
		{"set", "json:id=2", `{"op":"set","part":"json","name":"id","value":2}`},
		{"set", `json:id="2"`, `{"op":"set","part":"json","name":"id","value":"2"}`},
		{"set", "query:id=2", `{"op":"set","part":"query","name":"id","value":"2"}`},
		{"add", `header:X-Filter={"a":1}`, `{"op":"add","part":"header","name":"X-Filter","value":"{\"a\":1}"}`},
		{"set", "query:next=https://a.test/?b=c", `{"op":"set","part":"query","name":"next","value":"https://a.test/?b=c"}`},
		{"set", "path=/admin", `{"op":"set","part":"path","value":"/admin"}`},
		{"set", "query:q=", `{"op":"set","part":"query","name":"q","value":""}`},
		{"set", "query:q=\xff", `{"op":"set","part":"query","name":"q","base64":"/w=="}`},
		{"remove", "cookie:a=b", `{"op":"remove","part":"cookie","name":"a=b"}`},
		{"convert", "json", `{"op":"convert","to":"json"}`},
	} {
		var edits []edit.Edit
		if err := (changes{&edits, test.op}).Set(test.given); err != nil {
			t.Errorf("--%s %q: %v", test.op, test.given, err)
			continue
		}
		if got, err := json.Marshal(edits[0]); err != nil || string(got) != test.want {
			t.Errorf("--%s %q gives %s, %v", test.op, test.given, got, err)
		}
	}
}
