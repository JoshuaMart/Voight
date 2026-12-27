package daemon

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/JoshuaMart/voight/internal/service"
)

// at is a listener that only has an address.
type at struct {
	net.Listener
	address net.TCPAddr
}

func (a at) Addr() net.Addr { return &a.address }

func status(t *testing.T, colors bool, project service.Project, settings service.Settings, browsers net.Listener) string {
	t.Helper()
	var out bytes.Buffer
	o := Options{Home: Home(t.TempDir())}
	o.started(t.Context(), screen{&out, colors}, "127.0.0.1:8484", &project, settings, browsers)
	return out.String()
}

func TestStatus(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := service.Project{Name: "demo", Path: filepath.Join(home, ".voight", "projects", "demo.db")}
	proxy := at{address: net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080}}
	const want = `
  Voight is running

  ✓ API         127.0.0.1:8484
  ✓ Project     demo  ~/.voight/projects/demo.db
  ✓ Scope       *.example.test
  ✓ Live proxy  127.0.0.1:8080
  - OOB         off: no Hookd server receives the callbacks
                to set one: voight hookd set ADDRESS

  voight ui                  open the interface
  voight proxy certificate   connect a browser to the proxy

  Ctrl-C stops Voight
`
	settings := service.Settings{Allowed: []string{"*.example.test"}}
	if got := status(t, false, project, settings, proxy); got != want {
		t.Errorf("got\n%s", got)
	}
	colored := status(t, true, project, settings, proxy)
	if !strings.Contains(colored, "\x1b[32m✓\x1b[0m") || regexp.MustCompile("\x1b\\[\\d+m").ReplaceAllString(colored, "") != want {
		t.Errorf("got\n%q", colored)
	}
}

func TestStatusOfWhatNeedsAttention(t *testing.T) {
	project := service.Project{Name: "demo", Path: "/elsewhere/demo.db", Recovered: 2, RecoveredBrowser: 3, Warnings: []string{"the disk is slow"}}
	open := at{address: net.TCPAddr{IP: net.IPv4zero, Port: 8080}}
	got := status(t, false, project, service.Settings{Excluded: []string{"a.test", "b.test", "c.test", "d.test", "e.test"}}, open)
	for _, line := range []string{
		"  ✓ Project     demo  /elsewhere/demo.db\n",
		"  ! Last run    sequences that a crash interrupted: 2\n",
		"  ! Last run    connections of the browser that a crash cut: 3\n",
		"  ! Warning     the disk is slow\n",
		"  - Scope       every host, except a.test, b.test, c.test and 2 more\n",
		"  ! Live proxy  0.0.0.0:8080\n                other machines can use the proxy",
	} {
		if !strings.Contains(got, line) {
			t.Errorf("%q is not in\n%s", line, got)
		}
	}
	got = status(t, false, project, service.Settings{}, nil)
	if !strings.Contains(got, "  - Live proxy  off\n") || !strings.Contains(got, "  - Scope       every host\n") || strings.Contains(got, "certificate") {
		t.Errorf("got\n%s", got)
	}
}

func TestStatusWithBrokenHookd(t *testing.T) {
	var out bytes.Buffer
	home := Home(t.TempDir())
	if err := os.WriteFile(home.HookdFile(), []byte(`{"key":"half-a-key`), 0o600); err != nil {
		t.Fatal(err)
	}
	Options{Home: home}.started(t.Context(), screen{&out, false}, "", &service.Project{}, service.Settings{}, nil)
	if got := out.String(); !strings.Contains(got, "  ! OOB         off: the settings of Hookd cannot be read") || strings.Contains(got, "half-a-key") {
		t.Errorf("got\n%s", got)
	}
}
