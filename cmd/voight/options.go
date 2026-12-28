package main

import (
	"errors"
	"flag"
	"io"
	"os"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/internal/service"
)

// parse reads the flags wherever they are, and returns the other arguments, of
// which there must be between low and high.
func parse(flags *flag.FlagSet, args []string, low, high int) ([]string, error) {
	var others []string
	for {
		if err := flags.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, errUsage{errors.New("")} // the flag package said why
		}
		rest := flags.Args()
		if n := len(args) - len(rest); n > 0 && args[n-1] == "--" {
			others = append(others, rest...)
			break
		}
		if len(rest) == 0 {
			break
		}
		others, args = append(others, rest[0]), rest[1:]
	}
	if len(others) < low {
		return nil, usageError("an argument is missing: see %s --help", flags.Name())
	}
	if len(others) > high {
		return nil, usageError("unexpected argument %q: see %s --help", others[high], flags.Name())
	}
	return others, nil
}

// A list is a flag given several times, or once with commas.
type list struct {
	values []string
	given  bool
	commas bool
}

func (l *list) String() string { return strings.Join(l.values, ",") }

func (l *list) Set(s string) error {
	l.given = true
	if !l.commas {
		l.values = append(l.values, s)
		return nil
	}
	for value := range strings.SplitSeq(s, ",") {
		if value = strings.TrimSpace(value); value != "" {
			l.values = append(l.values, value)
		}
	}
	return nil
}

// optional returns the list, empty if it was given so, or nil.
func (l *list) optional() *[]string {
	if !l.given {
		return nil
	}
	values := append([]string{}, l.values...)
	return &values
}

// sending are the options on where to send and how much, of serve and configure.
type sending struct {
	allowed, excluded *list
	rate              *float64
	stopAfter         *int
}

func hosts(flags *flag.FlagSet) sending {
	allowed, excluded := &list{commas: true}, &list{commas: true}
	flags.Var(allowed, "allow", "allowed `hosts`, separated by commas: lab.test, or *.lab.test for its subdomains; empty for all")
	flags.Var(excluded, "exclude", "excluded `hosts`; empty for none")
	return sending{
		allowed, excluded, flags.Float64("rate", -1, "`requests` per second for each host, 0 for no limit"),
		flags.Int("stop-after", -1, "refuse a host after this `number` of failures in a row, no answer or a 429, 502, 503 or 504, 0 for never.\nGiven again, it lets the hosts stopped go on"),
	}
}

func (s sending) settings() service.ConfigureRequest {
	r := service.ConfigureRequest{Allowed: s.allowed.optional(), Excluded: s.excluded.optional()}
	if *s.rate != -1 {
		r.Rate = s.rate
	}
	if *s.stopAfter != -1 {
		r.StopAfter = s.stopAfter
	}
	return r
}

func jsonFlag(flags *flag.FlagSet) *bool { return flags.Bool("json", false, "answer in JSON") }

// content reads a file, or the input for "-".
func (c *cli) content(name string) ([]byte, error) {
	if name == "-" {
		return io.ReadAll(c.stdin)
	}
	return os.ReadFile(name)
}

// textOr is the text of an option, or what @file names.
func (c *cli) textOr(text string) ([]byte, error) {
	if name, isFile := strings.CutPrefix(text, "@"); isFile {
		return c.content(name)
	}
	return []byte(text), nil
}

// exact reads the options of the bytes to send and of where they go, nil when absent.
func (c *cli) exact(raw, to string) (*service.Bytes, *service.Target, error) {
	var target *service.Target
	if to != "" {
		t, err := service.ParseTarget(to)
		if err != nil {
			return nil, nil, errUsage{err}
		}
		target = &t
	}
	if raw == "" {
		return nil, target, nil
	}
	content, err := c.content(raw)
	if err != nil {
		return nil, nil, err
	}
	bytes := service.NewBytes(content)
	return &bytes, target, nil
}

// The options below have no default of their own: absent, the daemon has one for all who
// ask, agents included.

func responsesFlag(flags *flag.FlagSet, to *int) {
	flags.IntVar(to, "responses", 0, "`number` of responses to wait for, 1 by default")
}

func timeoutFlag(flags *flag.FlagSet) *time.Duration {
	return flags.Duration("timeout", 0, "how long to wait for the connection, then for the responses, 10s each by default")
}

const literalHelp = "send the names that a value replaces, such as {{e412.cookie}} or {{oob}}, as they are"
