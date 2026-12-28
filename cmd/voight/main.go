// A target may have an old or odd certificate, which is for the caller to judge.
// The standard library refuses these unless the program says otherwise.

//go:debug x509negativeserial=1
//go:debug rsa1024min=0
//go:debug tlssha1=1

// Command voight runs the daemon, and calls it. Its commands have the names and
// the text of the tools given to an agent.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/JoshuaMart/voight/internal/api"
	"github.com/JoshuaMart/voight/internal/daemon"
)

const usage = `Voight sends exact bytes, and remembers everything.

  voight serve                    run the daemon, until Ctrl-C
  voight ui                       open the interface in your browser
  voight send URL                 send a well-formed request, read the answer
  voight send --to TARGET --raw FILE
                                  send the bytes of a file as they are, - for the input
  voight replay ID                send a recorded request again, changed or not
  voight compare ID ID            tell what differs between two answers
  voight sequence FILE            play connections and steps described in JSON
  voight sequences                list the sequences, the last ones first
  voight search [TEXT]            find exchanges, the last ones first
  voight sitemap [ID]             list the routes and what was not tried on them, or show the
                                  route of an exchange
  voight read ID                  read a part of an exchange (e412) or a sequence (s7)
  voight note ID [TEXT]           comment or tag an exchange
  voight configure                show or change the scope, the rate, the rules of the proxy, and the
                                  accounts of the target
  voight proxy                    show what goes on in the live proxy
  voight proxy certificate [FILE] show the certificate that a browser has to trust, and how
  voight projects                 list, create, open, delete or export projects, in HAR too
  voight oob [ID]                 read the callbacks that {{oob}} received, or wait for one
  voight hookd                    set the Hookd server that receives them, or check it
  voight agents                   list, create or remove the agents, and tell how to connect one
  voight activity [AGENT]         show what the agents do and did, reads and failures included
  voight mcp --agent NAME         give the tools to an agent, over its input and output
  voight rebuild                  compute again what the history derives from the bytes

"voight COMMAND --help" lists the options. --json gives JSON for scripts.
VOIGHT_HOME changes the folder of Voight, ~/.voight. VOIGHT_AGENT=NAME makes the
calls as this agent: the history says so, and the secrets are masked, unless it was
made with --clear.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// A second signal ends the process at once.
	context.AfterFunc(ctx, stop)
	c := &cli{stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr}
	os.Exit(c.run(ctx, os.Args[1:]))
}

type cli struct {
	stdin          io.Reader
	stdout, stderr io.Writer
}

// errUsage is a command line that cannot be run.
type errUsage struct{ error }

func usageError(format string, args ...any) error { return errUsage{fmt.Errorf(format, args...)} }

// run returns the exit code: 0 for an answer, which may be a timeout of the
// target, 1 for a failure, 2 for a wrong command line.
func (c *cli) run(ctx context.Context, args []string) int {
	commands := map[string]func(context.Context, *flag.FlagSet, []string) error{
		"serve": c.serve, "ui": c.ui, "send": c.send, "sequence": c.sequence, "sequences": c.sequences, "search": c.search, "sitemap": c.sitemap, "read": c.read,
		"replay": c.replay, "compare": c.compare, "agents": c.agents, "mcp": c.mcp, "hookd": c.hookd, "oob": c.oob, "activity": c.activity,
		"note": c.note, "configure": c.configure, "proxy": c.proxy, "projects": c.projects, "rebuild": c.rebuild,
	}
	if len(args) == 0 || slices.Contains([]string{"help", "-h", "-help", "--help"}, args[0]) {
		fmt.Fprint(c.stdout, usage)
		return 0
	}
	command, known := commands[args[0]]
	if !known {
		fmt.Fprintf(c.stderr, "unknown command %q\n\n%s", args[0], usage)
		return 2
	}
	flags := flag.NewFlagSet("voight "+args[0], flag.ContinueOnError)
	flags.SetOutput(c.stderr)
	err := command(ctx, flags, args[1:])
	var wrong errUsage
	var answer *api.AnswerError
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.As(err, &wrong):
		if wrong.Error() != "" {
			fmt.Fprintln(c.stderr, wrong)
		}
		return 2
	case errors.As(err, &answer):
		c.stderr.Write(answer.Answer)
	case ctx.Err() != nil && args[0] != "serve": // which may tell what it loses
		fmt.Fprintln(c.stderr, "interrupted: what was sent is in the history")
	default:
		fmt.Fprintf(c.stderr, "%s\n", err)
	}
	return 1
}

func (c *cli) client() (*api.Client, error) {
	home, err := daemon.DefaultHome()
	if err != nil {
		return nil, err
	}
	address, token, err := home.Find(os.Getenv("VOIGHT_AGENT"))
	return &api.Client{Address: address, Token: token, Note: func(note string) { fmt.Fprintln(c.stderr, note) }}, err
}

// call makes a call to the daemon and prints the answer.
func (c *cli) call(ctx context.Context, name string, request any, asJSON bool) error {
	client, err := c.client()
	if err != nil {
		return err
	}
	client.JSON = asJSON
	answer, err := client.Call(ctx, name, request)
	if _, e := c.stdout.Write(answer); e != nil {
		return e
	}
	return err
}
