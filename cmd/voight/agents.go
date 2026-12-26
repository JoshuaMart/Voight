package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/JoshuaMart/voight/internal/api"
	"github.com/JoshuaMart/voight/internal/daemon"
	"github.com/JoshuaMart/voight/internal/mcp"
	"github.com/JoshuaMart/voight/internal/service"
	"github.com/JoshuaMart/voight/internal/text"
)

const agentsUsage = `voight agents                  list the agents
voight agents create NAME      make one with its own token, and tell how to connect it
voight agents unmask NAME      let it read the secrets, from its next call on
voight agents mask NAME        hide them again
voight agents remove NAME      forget it: its token opens nothing from then on

An agent sees no cookie and no authorization, and the history says what it did. One in
clear reads them all, to look into a token for example: they go to the provider of its
model, and a page may ask it to send them away. Prefer accounts made for the tests.

`

// agents works on the files of Voight: no call gives a token.
func (c *cli) agents(_ context.Context, flags *flag.FlagSet, args []string) error {
	asJSON := jsonFlag(flags)
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), agentsUsage)
		flags.PrintDefaults()
	}
	inClear := flags.Bool("clear", false, "with create, let it read the secrets")
	others, err := parse(flags, args, 0, 2)
	if err != nil {
		return err
	}
	home, err := daemon.DefaultHome()
	if err != nil {
		return err
	}
	switch {
	case len(others) == 0:
		agents, err := home.Agents()
		if err != nil {
			return err
		}
		if *asJSON {
			err := json.MarshalWrite(c.stdout, agents, jsontext.Multiline(true))
			fmt.Fprintln(c.stdout)
			return err
		}
		if len(agents) == 0 {
			fmt.Fprintln(c.stdout, "no agent: create one with \"voight agents create NAME\"")
		}
		for _, a := range agents {
			reads := "secrets masked"
			if a.InClear {
				reads = "secrets in clear"
			}
			fmt.Fprintf(c.stdout, "%s  created %s  %s\n", a.Name, a.Created.Format("2006-01-02 15:04"), reads)
		}
		return nil
	case len(others) == 1:
		return usageError("%s needs a name: see voight agents --help", others[0])
	}
	action, name := others[0], others[1]
	if *inClear && action != "create" {
		return usageError("--clear goes with create: see voight agents --help")
	}
	if agent := os.Getenv("VOIGHT_AGENT"); agent != "" && (*inClear || action == "unmask") {
		return fmt.Errorf("VOIGHT_AGENT names the agent %q, and only the owner lets an agent read the secrets", agent)
	}
	switch action {
	case "create":
		if err := home.CreateAgent(name, *inClear); err != nil {
			return err
		}
		program, err := os.Executable()
		if err != nil {
			program = "voight"
		}
		if strings.Contains(program, "go-build") { // that of go run does not last
			fmt.Fprintln(c.stderr, "this program is a temporary one: install Voight first, with \"go install ./cmd/voight\"")
			program = "voight"
		}
		environment := ""
		if folder := os.Getenv("VOIGHT_HOME"); folder != "" {
			environment = " --env VOIGHT_HOME=" + text.Argument(string(home))
		}
		fmt.Fprintf(c.stdout, `the agent %[1]s has its token

To give the tools to Claude Code:
  claude mcp add voight%[3]s -- %[2]s mcp --agent %[1]s
On the command line, set VOIGHT_AGENT=%[1]s
`, name, text.Argument(program), environment)
		return nil
	case "mask", "unmask":
		if err := home.SetInClear(name, action == "unmask"); err != nil {
			return err
		}
		if action == "mask" {
			fmt.Fprintf(c.stdout, "the secrets are masked for the agent %s, but it may remember those that it read\n", name)
			return nil
		}
		fmt.Fprintf(c.stdout, "the agent %s reads the secrets in clear: open a new session with it, whose instructions say so\n", name)
		return nil
	case "remove":
		if err := home.RemoveAgent(name); err != nil {
			return err
		}
		fmt.Fprintf(c.stdout, "the agent %s is removed, and what it did stays in the history\n", name)
		return nil
	}
	return usageError("unknown action %q: see voight agents --help", others[0])
}

func (c *cli) mcp(ctx context.Context, flags *flag.FlagSet, args []string) error {
	agent := flags.String("agent", os.Getenv("VOIGHT_AGENT"), "`name` of the agent, made with voight agents create")
	if _, err := parse(flags, args, 0, 0); err != nil {
		return err
	}
	if *agent == "" {
		return usageError("--agent NAME is missing: create one with \"voight agents create NAME\"")
	}
	home, err := daemon.DefaultHome()
	if err != nil {
		return err
	}
	if _, _, err := home.Find(*agent); err != nil && !errors.Is(err, daemon.ErrNotRunning) {
		return err
	}
	// The daemon is found again for each call: it may start after the agent.
	return mcp.Serve(ctx, io.NopCloser(c.stdin), nopCloser{c.stdout}, home.InClear(service.AgentPrefix+*agent), func(ctx context.Context, name string, request jsontext.Value) (string, error) {
		address, token, err := home.Find(*agent)
		if err != nil {
			return "", err
		}
		answer, err := (&api.Client{Address: address, Token: token}).Call(ctx, name, request)
		return string(answer), err
	})
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }
