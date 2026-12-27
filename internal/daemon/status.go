package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/internal/hookd"
	"github.com/JoshuaMart/voight/internal/service"
)

// checkTimeout bounds what the start waits for a Hookd server that does not answer.
const checkTimeout = 3 * time.Second

// The colors of a terminal.
const (
	bold   = "1"
	dim    = "2"
	red    = "31"
	green  = "32"
	yellow = "33"
	cyan   = "36"
)

// A screen is where the owner reads how Voight goes. Its text is the same without colors.
type screen struct {
	io.Writer
	colors bool
}

func (s screen) paint(color, text string) string {
	if !s.colors {
		return text
	}
	return "\x1b[" + color + "m" + text + "\x1b[0m"
}

// row tells the state of a part of Voight, and under it what helps, if anything.
func (s screen) row(mark, color, name, state string, more ...string) {
	fmt.Fprintf(s, "  %s %s %s\n", s.paint(color, mark), s.paint(bold, fmt.Sprintf("%-11s", name)), state)
	for _, line := range more {
		fmt.Fprintf(s, "%16s%s\n", "", line)
	}
}

func (s screen) good(name, state string, more ...string) { s.row("✓", green, name, state, more...) }
func (s screen) off(name, state string, more ...string)  { s.row("-", dim, name, state, more...) }
func (s screen) warn(name, state string, more ...string) { s.row("!", yellow, name, state, more...) }

// command is one that the owner can type.
func (s screen) command(text string) string { return s.paint(cyan, text) }

// started tells what runs, what does not, and what to do next. No secret goes there,
// nor the address of Hookd.
func (o Options) started(ctx context.Context, s screen, address string, project *service.Project, settings service.Settings, browsers net.Listener) {
	fmt.Fprintf(s, "\n  %s\n\n", s.paint(bold, "Voight is running"))
	s.good("API", address)
	s.good("Project", project.Name+"  "+s.paint(dim, short(project.Path)))
	if project.Recovered > 0 {
		s.warn("Last run", fmt.Sprintf("sequences that a crash interrupted: %d", project.Recovered), `their exchanges say "interrupted"`)
	}
	if project.RecoveredBrowser > 0 {
		s.warn("Last run", fmt.Sprintf("connections of the browser that a crash cut: %d", project.RecoveredBrowser))
	}
	for _, warning := range project.Warnings {
		s.warn("Warning", warning)
	}
	if len(settings.Allowed) == 0 {
		s.off("Scope", "every host"+except(settings.Excluded))
	} else {
		s.good("Scope", some(settings.Allowed)+except(settings.Excluded))
	}
	if browsers == nil {
		s.off("Live proxy", "off")
	} else if at := browsers.Addr().(*net.TCPAddr); at.IP.IsLoopback() {
		s.good("Live proxy", at.String())
	} else {
		s.warn("Live proxy", at.String(), "other machines can use the proxy, and their traffic is recorded here")
	}

	switch hooks, err := o.Home.Hookd(); {
	case err != nil:
		s.warn("OOB", "off: "+err.Error())
	case hooks == (hookd.Config{}):
		s.off("OOB", "off: no Hookd server receives the callbacks", "to set one: "+s.command("voight hookd set ADDRESS"))
	default:
		err := CheckHookd(ctx, hooks, checkTimeout)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.warn("OOB", "a Hookd server is set, but the check failed", err.Error(), "to check it again: "+s.command("voight hookd"))
		} else {
			s.good("OOB", "the Hookd server answers")
		}
	}

	fmt.Fprintf(s, "\n  %s                  open the interface\n", s.command("voight ui"))
	if browsers != nil {
		fmt.Fprintf(s, "  %s   connect a browser to the proxy\n", s.command("voight proxy certificate"))
	}
	fmt.Fprintf(s, "\n  %s\n", s.paint(dim, "Ctrl-C stops Voight"))
}

func except(excluded []string) string {
	if len(excluded) == 0 {
		return ""
	}
	return ", except " + some(excluded)
}

// some keeps a long list on one line.
func some(patterns []string) string {
	if shown := 3; len(patterns) > shown {
		return fmt.Sprintf("%s and %d more", strings.Join(patterns[:shown], ", "), len(patterns)-shown)
	}
	return strings.Join(patterns, ", ")
}

// short writes a path from the folder of the user as a shell does.
func short(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if rest, in := strings.CutPrefix(path, home+string(filepath.Separator)); in {
		return "~" + string(filepath.Separator) + rest
	}
	return path
}

// CheckHookd tells whether a Hookd server answers and takes the key.
func CheckHookd(ctx context.Context, config hookd.Config, timeout time.Duration) error {
	client, err := hookd.New(config)
	if err != nil {
		return err
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err = client.Check(ctx); errors.Is(err, context.DeadlineExceeded) {
		return errors.New("Hookd cannot be reached: it takes too long to answer")
	}
	return err
}
