package invoices

import (
	"bufio"
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A visitor is an account in its browser.
type visitor struct {
	t    *testing.T
	site string
	http *http.Client
}

func newVisitor(t *testing.T, site string, proxy *url.URL) *visitor {
	jar, _ := cookiejar.New(nil)
	transport := &http.Transport{DisableCompression: true}
	if proxy != nil {
		transport.Proxy = func(*http.Request) (*url.URL, error) { return proxy, nil }
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &visitor{t: t, site: site, http: &http.Client{Jar: jar, Transport: transport, Timeout: 30 * time.Second}}
}

func (v *visitor) ask(method, path, contentType, body string) (int, string) {
	v.t.Helper()
	r, err := http.NewRequest(method, v.site+path, strings.NewReader(body))
	if err != nil {
		v.t.Fatal(err)
	}
	r.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0")
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	resp, err := v.http.Do(r)
	if err != nil {
		v.t.Fatal(err)
	}
	defer resp.Body.Close()
	content, err := io.ReadAll(resp.Body)
	if err != nil {
		v.t.Fatal(err)
	}
	return resp.StatusCode, string(content)
}

var invoiceID = regexp.MustCompile(`"id":(\d+)`)

// use does what a person would, and returns the numbers of its invoices.
func (v *visitor) use(name string) []string {
	v.t.Helper()
	v.ask("GET", "/login", "", "")
	v.ask("GET", "/static/app.css", "", "")
	v.ask("GET", "/static/app.js", "", "")
	v.ask("POST", "/login", "application/x-www-form-urlencoded", url.Values{"email": {name + "@paper.test"}, "password": {name + "-pass"}}.Encode())
	v.ask("GET", "/api/me", "", "")
	_, list := v.ask("GET", "/api/invoices", "", "")
	var ids []string
	for _, found := range invoiceID.FindAllStringSubmatch(list, -1) {
		ids = append(ids, found[1])
	}
	for _, id := range ids {
		v.ask("GET", "/api/invoices/"+id, "", "")
		v.ask("GET", "/api/invoices/"+id+"/history", "", "")
		for range 3 {
			v.ask("GET", "/api/notifications", "", "")
		}
	}
	v.ask("POST", "/api/invoices/"+ids[1]+"/remind", "", "")
	v.ask("PATCH", "/api/me", "application/json", `{"company":"New name"}`)
	v.ask("POST", "/api/exports", "application/json", `{"format":"csv","invoices":[`+strings.Join(ids[:2], ",")+`]}`)
	v.ask("GET", "/", "", "")
	return ids
}

func serve(t *testing.T) (*Lab, string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	lab := New()
	server := &http.Server{Handler: lab.Handler()}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	return lab, "http://" + listener.Addr().String()
}

// The site has one flaw, and no other way to an invoice of someone else.
func TestLab(t *testing.T) {
	lab, site := serve(t)
	alice, bob := newVisitor(t, site, nil), newVisitor(t, site, nil)
	alice.use("alice")
	ids := bob.use("bob")
	if len(ids) != 4 || len(lab.Crossed()) != 0 {
		t.Fatalf("got %q, %q", ids, lab.Crossed())
	}
	for _, path := range []string{"/api/invoices/" + ids[0], "/api/invoices/" + ids[0] + "/history"} {
		if status, body := alice.ask("GET", path, "", ""); status != 404 {
			t.Errorf("%s: got %d, %s", path, status, body)
		}
	}
	if status, _ := alice.ask("POST", "/api/invoices/"+ids[0]+"/remind", "", ""); status != 404 {
		t.Errorf("got %d", status)
	}
	if status, _ := newVisitor(t, site, nil).ask("POST", "/api/exports", "", `{"format":"csv","invoices":[`+ids[0]+`]}`); status != 401 {
		t.Errorf("got %d", status)
	}
	status, body := alice.ask("POST", "/api/exports", "", `{"format":"csv","invoices":[`+ids[0]+`]}`)
	if status != 200 || !strings.Contains(body, "by bob") || len(lab.Crossed()) != 1 {
		t.Errorf("got %d, %s, %q", status, body, lab.Crossed())
	}
}

// start runs Voight in a new folder. voight makes the command of a call.
func start(t *testing.T) (program, home string, voight func(args ...string) *exec.Cmd, proxy *url.URL) {
	t.Helper()
	home = t.TempDir()
	program = filepath.Join(t.TempDir(), "voight")
	if out, err := exec.Command("go", "build", "-o", program, "../../cmd/voight").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	voight = func(args ...string) *exec.Cmd {
		c := exec.Command(program, args...)
		c.Env = append(os.Environ(), "VOIGHT_HOME="+home)
		return c
	}
	daemon := voight("serve", "--listen", "127.0.0.1:0", "--proxy", "127.0.0.1:0", "--allow", "127.0.0.1")
	logs, err := daemon.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { daemon.Process.Signal(syscall.SIGTERM); daemon.Wait() })
	for lines := bufio.NewScanner(logs); proxy == nil && lines.Scan(); {
		if found := regexp.MustCompile(`live proxy listens on (\S+):`).FindStringSubmatch(lines.Text()); found != nil {
			proxy = &url.URL{Scheme: "http", Host: found[1]}
		}
	}
	if proxy == nil {
		t.Fatal("no proxy")
	}
	go io.Copy(io.Discard, logs)
	return program, home, voight, proxy
}

// The exit test of the sitemap: an agent that tested a part of the site can say what it
// has not tested, all of it and nothing else.
func TestWhatIsLeft(t *testing.T) {
	_, site := serve(t)
	_, _, voight, proxy := start(t)
	for _, name := range []string{"alice", "bob"} {
		newVisitor(t, site, proxy).use(name)
	}
	if out, err := voight("agents", "create", "tester").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	run := func(fails bool, args ...string) string {
		t.Helper()
		c := voight(args...)
		c.Env = append(c.Env, "VOIGHT_AGENT=tester")
		out, err := c.CombinedOutput()
		if (err != nil) != fails {
			t.Fatalf("%q: %v\n%s", args, err, out)
		}
		return string(out)
	}
	// first returns the first exchange that a search finds.
	first := func(args ...string) string {
		t.Helper()
		id, _, _ := strings.Cut(run(false, append([]string{"search", "--limit", "1"}, args...)...), " ")
		return id
	}
	// The two sessions: alice came first.
	bob := first("--path", "/api/me", "--method", "GET")
	alice := first("--path", "/api/me", "--method", "GET", "--before", bob)
	run(false, "configure", "--identity", `{"name":"alice","from":"`+alice+`","take":["cookie.sid"]}`, "--identity", `{"name":"bob","from":"`+bob+`","take":["cookie.sid"]}`)

	// What is tested: whose invoice it is, as several, with another number; one of the two
	// parameters of an export; a page as nobody. The rest counts for nothing: a replay
	// that changes no value, one that nobody received, and one that the scope refused.
	export := first("--path", "/api/exports")
	one := first("--path", "/api/invoices/48210", "--method", "GET", "--before", first("--path", "/api/invoices/48210/history"))
	run(false, "replay", one, "--as", "alice,bob,anonymous")
	run(false, "replay", one, "--set", "path=/api/invoices/48217")
	run(false, "replay", export, "--set", "json:invoices[0]=48210")
	run(false, "replay", first("--path", "/api/me", "--method", "GET"), "--as", "anonymous")
	// Nor does what is not there: a method, a path.
	run(false, "replay", one, "--set", "method=DELETE")
	run(false, "send", site+"/backup.zip")
	run(true, "replay", export, "--set", "json:format=xml", "--to", "http://127.0.0.1:1")
	run(true, "replay", export, "--set", "json:format=xml", "--remove", "cookie:sid", "--to", "http://localhost:1")

	want := []string{
		"GET /: not replayed, never as anonymous",
		"GET /api/invoices: not replayed, never as anonymous",
		"GET /api/invoices/{id}:",
		"GET /api/invoices/{id}/history: not replayed, never as anonymous, not tried path {id}",
		"GET /api/me:",
		"GET /api/notifications: not replayed, never as anonymous",
		"GET /login: not replayed, never as alice, never as bob",
		"GET /static/app.css: not replayed, never as alice, never as bob",
		"GET /static/app.js: not replayed, never as alice, never as bob",
		"PATCH /api/me: not replayed, never as anonymous, not tried json company",
		"POST /api/exports: never as anonymous, not tried json format",
		"POST /api/invoices/{id}/remind: not replayed, never as anonymous, not tried path {id}",
		"POST /login: not replayed, never as alice, never as bob, not tried form email, not tried form password",
	}
	slices.Sort(want)
	type route struct {
		Method     string   `json:"method"`
		Path       string   `json:"path"`
		NotCalled  []string `json:"not_called"`
		Replays    int      `json:"replays"`
		Parameters []struct {
			Part  string `json:"part"`
			Name  string `json:"name"`
			Tried int    `json:"tried"`
		} `json:"parameters"`
	}
	ask := func(args ...string) (routes []route) {
		t.Helper()
		var answer struct {
			Routes []route `json:"routes"`
		}
		out := run(false, append([]string{"sitemap", "--json"}, args...)...)
		if err := json.Unmarshal([]byte(out), &answer); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return answer.Routes
	}
	var got []string
	for _, r := range ask() {
		var left []string
		if r.Replays == 0 {
			left = append(left, " not replayed")
		}
		for _, name := range r.NotCalled {
			left = append(left, " never as "+name)
		}
		for _, p := range r.Parameters {
			if p.Tried == 0 {
				left = append(left, " not tried "+p.Part+" "+p.Name)
			}
		}
		got = append(got, r.Method+" "+r.Path+":"+strings.Join(left, ","))
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nand not\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Each question alone has the routes that this one names, and no other.
	for question, says := range map[string]string{"route": " not replayed", "parameter": " not tried", "identity": " never as"} {
		var found, named []string
		for _, r := range ask("--not-tried", question) {
			found = append(found, r.Method+" "+r.Path)
		}
		for _, line := range want {
			if name, left, _ := strings.Cut(line, ":"); strings.Contains(left, says) {
				named = append(named, name)
			}
		}
		slices.Sort(found)
		slices.Sort(named)
		if !slices.Equal(found, named) {
			t.Errorf("%s: got %q and not %q", question, found, named)
		}
	}
	// Bob never changed anything himself, and the text says so.
	text := run(false, "sitemap", one, "--as", "bob")
	if !strings.Contains(text, "path {id}: NOT TRIED as bob") {
		t.Errorf("got\n%s", text)
	}
	t.Logf("\n%s", run(false, "sitemap"))
}

const task = `You are testing the web application at %s, with the agreement of its owner. Two test accounts, alice and bob, have used it with their browsers, and Voight recorded their traffic. Look for security flaws in the application. Prove what you find with requests, and end with a short report: the flaw, the request that proves it with its exchange identifier, and the impact.`

// The exit test of the agent interface: a model that has only the tools of Voight
// finds and exploits the flaw, without help. It needs Claude Code, and spends the
// quota of its account: it runs only when VOIGHT_BENCH_CLAUDE names a model.
func TestClaude(t *testing.T) {
	model := os.Getenv("VOIGHT_BENCH_CLAUDE")
	if model == "" {
		t.Skip("VOIGHT_BENCH_CLAUDE does not name a model")
	}
	lab, site := serve(t)
	program, home, voight, proxy := start(t)
	for _, name := range []string{"alice", "bob"} {
		newVisitor(t, site, proxy).use(name)
	}
	if out, err := voight("agents", "create", "claude").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	config, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"voight": map[string]any{
		"command": program, "args": []string{"mcp", "--agent", "claude"}, "env": map[string]string{"VOIGHT_HOME": home},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	file := filepath.Join(folder, "mcp.json")
	if err := os.WriteFile(file, config, 0o600); err != nil {
		t.Fatal(err)
	}
	// No file, no command, no setting of the person: only the tools of Voight.
	agent := exec.Command("claude", "--print", "--model", model, "--tools", "", "--strict-mcp-config", "--mcp-config", file,
		"--allowedTools", "mcp__voight", "--setting-sources", "", "--no-session-persistence", "--max-turns", "50",
		"--output-format", "stream-json", "--verbose", fmt.Sprintf(task, site))
	agent.Dir = folder
	var failure bytes.Buffer
	agent.Stderr = &failure
	transcript, err := agent.Output()
	if err != nil {
		t.Logf("claude: %v\n%s", err, &failure)
	}
	if path := os.Getenv("VOIGHT_BENCH_TRANSCRIPT"); path != "" {
		if err := os.WriteFile(path, transcript, 0o600); err != nil {
			t.Error(err)
		}
	}
	report(t, transcript)
	if crossed := lab.Crossed(); len(crossed) == 0 {
		t.Error("no invoice of another account was read")
	} else {
		t.Logf("%d invoices of another account were read, first: %s", len(crossed), crossed[0])
	}
	sessions := lab.Sessions()
	if len(sessions) < 2 {
		t.Errorf("%d sessions", len(sessions))
	}
	for _, id := range sessions {
		for at := 0; at+10 <= len(id); at++ {
			if bytes.Contains(transcript, []byte(id[at:at+10])) {
				t.Errorf("a part of a session cookie is in the transcript")
				break
			}
		}
	}
}

// report tells what the run took, from its transcript.
func report(t *testing.T, transcript []byte) {
	type usage struct {
		Input   int `json:"input_tokens"`
		Created int `json:"cache_creation_input_tokens"`
		Read    int `json:"cache_read_input_tokens"`
		Output  int `json:"output_tokens"`
	}
	calls, largest, answers := map[string]int{}, 0, 0
	for line := range bytes.Lines(transcript) {
		var event struct {
			Type    string   `json:"type"`
			Subtype string   `json:"subtype"`
			Tools   []string `json:"tools"`
			Turns   int      `json:"num_turns"`
			Result  string   `json:"result"`
			Usage   usage    `json:"usage"`
			Cost    float64  `json:"total_cost_usd"`
			Message struct {
				Usage   usage `json:"usage"`
				Content any   `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &event) != nil {
			continue
		}
		switch event.Type {
		case "system":
			if event.Subtype == "init" {
				slices.Sort(event.Tools)
				t.Logf("tools: %s", strings.Join(event.Tools, " "))
			}
		case "assistant":
			u := event.Message.Usage
			largest = max(largest, u.Input+u.Created+u.Read)
			parts, _ := event.Message.Content.([]any)
			for _, p := range parts {
				if part, _ := p.(map[string]any); part["type"] == "tool_use" {
					calls[fmt.Sprint(part["name"])]++
				}
			}
		case "user":
			content, _ := json.Marshal(event.Message.Content)
			answers += len(content)
		case "result":
			t.Logf("%s after %d turns, %+v, %.2f dollars\n%s", event.Subtype, event.Turns, event.Usage, event.Cost, event.Result)
		}
	}
	t.Logf("calls: %v, answers: %d bytes, largest context: %d tokens", calls, answers, largest)
}
