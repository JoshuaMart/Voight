package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// Only the exact word after the token lets an agent read the secrets, and only a token
// that is there lets it in.
func TestAgentFile(t *testing.T) {
	h := Home(t.TempDir())
	for name, test := range map[string]struct {
		content, token string
		clear          bool
	}{
		"masked":  {"token-1\n", "token-1", false},
		"clear":   {"token-2\nclear\n", "token-2", true},
		"windows": {"token-3\r\nclear\r\n", "token-3", true},
		"other":   {"token-4\nclearly\n", "token-4", false},
		"more":    {"token-5\nclear\nnot\n", "token-5", false},
		"upper":   {"token-6\nCLEAR\n", "token-6", false},
		"aside":   {"token-7 clear\n", "token-7 clear", false},
		"empty":   {"\n", "", false},
	} {
		write(t, h.path("agents/"+name), test.content, 0o600)
		if got := h.InClear("agent:" + name); got != test.clear {
			t.Errorf("%s: in clear %v", name, got)
		}
		actor, known := h.actors("token-of-the-owner")(test.token)
		if known != (test.token != "") || known && actor != "agent:"+name {
			t.Errorf("%s: the token is that of %q, %v", name, actor, known)
		}
	}
	for _, actor := range []string{"owner", "proxy", "clear", "agent:nobody", "agent:../agents/clear"} {
		if h.InClear(actor) {
			t.Errorf("%s reads the secrets", actor)
		}
	}
	for given, want := range map[string]string{"token-of-the-owner": "owner", "token-": "", "clear": "", "": ""} {
		if actor, known := h.actors("token-of-the-owner")(given); actor != want || known != (want != "") {
			t.Errorf("the token %q is that of %q, %v", given, actor, known)
		}
	}
}

// What the folder already has is used, and closed to the other users.
func TestFilesOfTheFolder(t *testing.T) {
	h := Home(t.TempDir())
	made, err := h.authority()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"token", "authority.pem"} {
		if name == "token" {
			write(t, h.path(name), "mine\n", 0o644)
		} else if err := os.Chmod(h.path(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if token, err := h.token(); err != nil || token != "mine" {
		t.Errorf("got the token %q, %v", token, err)
	}
	again, err := h.authority()
	if err != nil {
		t.Fatal(err)
	}
	first, _ := made.PEM()
	if second, _ := again.PEM(); string(first) != string(second) {
		t.Error("the authority changed")
	}
	for _, name := range []string{"token", "authority.pem"} {
		if info, err := os.Stat(h.path(name)); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: got %v, %v", name, info, err)
		}
	}

	// Without a token in its file, nobody has the one of the owner.
	write(t, h.path("token"), "\n", 0o600)
	token, err := h.token()
	if err != nil || len(token) < 20 {
		t.Errorf("got the token %q, %v", token, err)
	}
	if same, err := h.token(); err != nil || same != token {
		t.Errorf("got %q then %q, %v", token, same, err)
	}
}

// The browsers trust the authority that was there: a file that is damaged stays, and
// the error says what to do.
func TestDamagedAuthority(t *testing.T) {
	h := Home(t.TempDir())
	const damaged = "-----BEGIN CERTIFICATE-----\n"
	write(t, h.path("authority.pem"), damaged, 0o600)
	if _, err := h.authority(); err == nil || !strings.Contains(err.Error(), h.path("authority.pem")) || !strings.Contains(err.Error(), "restore the file") {
		t.Errorf("got %v", err)
	}
	if content, err := os.ReadFile(h.path("authority.pem")); string(content) != damaged {
		t.Errorf("the file has %q, %v", content, err)
	}
}

// The lock tells whether the daemon runs, and not the file with its address: another
// program may listen there after a crash.
func TestFind(t *testing.T) {
	h := Home(t.TempDir())
	write(t, h.path("token"), "secret\n", 0o600)
	if err := h.saveInstance(instance{Address: "127.0.0.1:1", PID: 1}); err != nil {
		t.Fatal(err)
	}
	if address, token, err := h.Find(""); !errors.Is(err, ErrNotRunning) || address+token != "" {
		t.Errorf("got %q, %q, %v", address, token, err)
	}
	lock, err := h.lock(syscall.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if address, token, err := h.Find(""); err != nil || address != "127.0.0.1:1" || token != "secret" {
		t.Errorf("got %q, %q, %v", address, token, err)
	}
	if err := os.Remove(h.path("daemon.json")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.Find(""); err == nil || !strings.Contains(err.Error(), "is starting") {
		t.Errorf("got %v", err)
	}
}
