package main

import (
	"encoding/json/v2"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/internal/daemon"
	"github.com/JoshuaMart/voight/internal/hookd/hookdtest"
	"github.com/JoshuaMart/voight/internal/service"
)

var hookAddress = regexp.MustCompile(`http://([0-9a-f]{16})\.oob\.test`)

// Whenever the daemon dies, each callback is recorded, once, and belongs to the
// request that caused it.
func TestKillLosesNoCallback(t *testing.T) {
	server := hookdtest.NewFake(t, true)
	home := t.TempDir()
	if err := daemon.Home(home).SetHookd(server.Config); err != nil {
		t.Fatal(err)
	}
	d := start(t, home)
	url, received := lab(t) // which never answers
	go func() {             // the command loses its daemon
		client := d.as("")
		client.Call(t.Context(), "send", map[string]any{"url": url + "/?u={{oob.http}}", "timeout_ms": 60000})
	}()
	waitFor(t, "the request", func() bool { return hookAddress.MatchString(received()) })
	hook := hookAddress.FindStringSubmatch(received())[1]

	fired := 0
	fire := func() {
		fired++
		server.Fire(hook, "http", "192.0.2.1", map[string]any{"method": "GET", "path": fmt.Sprintf("/number-%d.", fired), "headers": map[string]string{}, "body": ""})
	}
	for range 6 {
		for range 5 {
			fire()
			client := d.as("")
			go client.Call(t.Context(), "oob", map[string]any{}) // which makes it read at once
			time.Sleep(time.Duration(rand.IntN(8)) * time.Millisecond)
		}
		d.process.Process.Kill()
		d.process.Wait()
		fire() // while nobody listens
		d = start(t, home)
	}
	waitFor(t, "the callbacks", func() bool { return server.Kept(hook) == 0 })

	client := d.as("")
	client.JSON = true
	seen := map[string]int{}
	before := ""
	for {
		request := map[string]any{"id": "e1"}
		if before != "" {
			request["before"] = before
		}
		out, err := client.Call(t.Context(), "oob", request)
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		var page service.OOB
		if err := json.Unmarshal(out, &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Hooks) != 1 || page.Hooks[0].Interactions != fired || page.Hooks[0].Lost != 0 || page.Hooks[0].Place != "query u" {
			t.Fatalf("got %+v, want %d callbacks", page.Hooks, fired)
		}
		for _, i := range page.Interactions {
			one, err := client.Call(t.Context(), "oob", map[string]any{"id": i.ID})
			if err != nil {
				t.Fatal(err)
			}
			seen[regexp.MustCompile(`/number-[0-9]+\.`).FindString(string(one))]++
			before = i.ID
		}
		if page.InteractionsLeft == 0 {
			break
		}
	}
	for n := 1; n <= fired; n++ {
		if name := fmt.Sprintf("/number-%d.", n); seen[name] != 1 {
			t.Errorf("%s is there %d times", name, seen[name])
		}
	}
}

func TestHookdCommand(t *testing.T) {
	server := hookdtest.NewFake(t, false)
	home := t.TempDir()
	d := start(t, home)
	contains(t, d.log.String(), "- OOB         off", "voight hookd set ADDRESS")
	out, _ := d.voight(0, "", "hookd")
	contains(t, out, "no Hookd server is set")
	url, _ := lab(t, found)
	_, failure := d.voight(1, "", "send", url+"/{{oob}}")
	contains(t, failure, `voight hookd set ADDRESS`)

	out, failure = d.voight(0, server.Key, "hookd", "set", server.Address)
	contains(t, out, "it answers, and takes the key")
	file := filepath.Join(home, "hookd.json")
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("got %v, %v", info, err)
	}
	// No restart is needed.
	sent, _ := d.voight(0, "", "send", url+"/?u={{oob.http}}")
	contains(t, sent, "hook h1  http://", "in query u", "oob e1 --wait")
	server.Fire(hookAddress.FindStringSubmatch(sent)[1], "smtp", "192.0.2.1", map[string]any{"helo": "mx", "mail_from": "a@b", "rcpt_to": []string{"c@d"}, "subject": "hi", "body": "\x1b[31mred"})
	waited, _ := d.voight(0, "", "oob", "e1", "--wait")
	contains(t, waited, "i1  SMTP from 192.0.2.1", "to e1, hook h1  in query u", "MAIL FROM: a@b", `\x1b[31mred`, "--- target data")
	listed, _ := d.voight(0, "", "search", "--callback")
	contains(t, listed, "CALLBACKS: 1 smtp")

	// Neither an error nor an answer has what is private.
	_, wrong := d.voight(1, "another-key\n", "hookd", "set", server.Address)
	broken := []string{out, failure, sent, waited, listed, wrong}

	// The start tells whether the server answers and takes the key, and goes on if not.
	d.stop()
	wrongKey := start(t, home)
	contains(t, wrongKey.log.String(), "! OOB         a Hookd server is set, but the check failed", "Hookd refuses the key", "to check it again: voight hookd")
	wrongKey.voight(0, server.Key, "hookd", "set", server.Address)
	wrongKey.stop()
	d = start(t, home)
	contains(t, d.log.String(), "✓ OOB         the Hookd server answers")
	broken = append(broken, wrongKey.log.String())
	if err := os.WriteFile(file, []byte(`{"address":"http://a.test","key":"half-a-key`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, failure = d.voight(1, "", "hookd")
	contains(t, failure, "voight hookd set")
	_, refused := d.voight(1, "", "send", url+"/{{oob}}")
	d.stop()
	again := start(t, home)
	contains(t, again.log.String(), "! OOB         off: ", "voight hookd set")
	d.voight(0, "", "hookd", "remove")
	d.voight(1, "", "hookd", "remove")
	d.voight(2, "", "hookd", "set")
	for _, text := range append(broken, failure, refused, d.log.String(), again.log.String()) {
		if strings.Contains(text, server.Key) || strings.Contains(text, "another-key") || strings.Contains(text, "half-a-key") || strings.Contains(text, server.Address) {
			t.Errorf("%q has the key or the address", text)
		}
	}
}

func TestIdentityCommands(t *testing.T) {
	d := start(t, t.TempDir())
	url, received := lab(t, found)
	d.voight(0, "", "send", url+"/mine", "-H", "Cookie: session=the-session-of-alice; lang=fr")
	file := filepath.Join(t.TempDir(), "bob.json")
	if err := os.WriteFile(file, []byte(`{"name":"bob","hosts":["127.0.0.1"],"cookies":["session=the-session-of-bob"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _ := d.voight(0, "", "configure", "--identity", "@"+file, "--identity", `{"name":"alice","from":"e1","take":["cookie.session"]}`)
	contains(t, out, "identity alice  for 127.0.0.1  cookies: session  from e1", "identity bob  for 127.0.0.1  cookies: session")
	if strings.Contains(out, "the-session") {
		t.Errorf("got %s", out)
	}
	out, _ = d.voight(0, "", "replay", "e1", "--as", "bob,anonymous")
	contains(t, out, "bob  e2  GET ", "anonymous  e3  GET ", "SAME BODY as the original", "as bob: removed cookie session; added cookie session", "as anonymous: removed cookie session; added nothing", "cookies kept: lang")
	contains(t, received(), "Cookie: session=the-session-of-bob; lang=fr\r\n", "Cookie: lang=fr\r\n")
	d.voight(1, "", "replay", "e1", "--as", "carol")
	if out, _ = d.voight(0, "", "search", "--as", "bob"); !strings.HasPrefix(out, "e2  GET ") || !strings.HasSuffix(out, "\n1 exchange in all\n") || strings.Count(out, "\n") != 2 {
		t.Errorf("got %s", out)
	}
	d.voight(1, "", "search", "--as", "carol")
	out, _ = d.voight(0, "", "configure", "--remove-identity", "alice,bob", "--history")
	contains(t, out, "identity alice = null", `"cookies":["session"]`)
	if strings.Contains(out, "\nidentity ") || strings.Contains(out, "the-session") {
		t.Errorf("got %s", out)
	}
}
