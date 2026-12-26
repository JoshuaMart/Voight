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
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/api"
	"github.com/JoshuaMart/voight/internal/daemon"
	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/mcp"
	"github.com/JoshuaMart/voight/internal/proxy"
	"github.com/JoshuaMart/voight/internal/service"
	"github.com/JoshuaMart/voight/internal/text"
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
  voight projects                 list, create, open or export projects, in HAR too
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

const projectsUsage = `voight projects                list the projects
voight projects create NAME    create a project and open it
voight projects open NAME      open a project, and close the current one
voight projects export FILE    copy the open project to a new file
voight projects export FILE --har [TEXT]
                               write exchanges to a new HAR file

`

const proxyUsage = `voight proxy                       show what goes on in the live proxy
voight proxy certificate           show the certificate of Voight, and how to use it
voight proxy certificate FILE      write the certificate to a new file

`

const configureUsage = `voight configure                   show the settings, and change those given

A rule of the proxy changes one thing in what goes through it. In JSON:
  "on"      "request" or "response"
  "part"    "line" for the start line, "header", or "body"
  "action"  "replace", "add" or "remove"
  "name"    the header concerned
  "find"    the text to replace or remove; for a header, all of it without it
  "regexp"  true when "find" is a regular expression, with $1 in "with"
  "with"    the text to put or add
  "if"      {"host", "method", "path", "status", "type"}: all those given must match
Example: --add-rule '{"on":"request","part":"header","action":"add","name":"X-Role","with":"admin","if":{"host":"lab.test"}}'

An identity is an account of the target. A request is replayed as it with
"voight replay ID --as bob", and no answer shows its values. In JSON:
  "name"    a new one, or one to change: what is given replaces what has the same name
  "hosts"   those that its values may go to; the host of the exchange by default
  "from"    an exchange where the account was signed in, and "take" what to take:
            "cookie.session", "set-cookie.session", "authorization", "header.X-Api-Key",
            "response-header.X-Token", "json.access_token" in the response,
            "request-json.csrf", "form.csrf", "query.key"
  "cookies" and "tokens", as "name=value", and "headers", as "Name: value"
  "remove"  what to forget, such as "cookie.session"
A token is a parameter of the query, of a form or of a JSON body.
Example: --identity '{"name":"bob","from":"e12","take":["set-cookie.session"]}'
Give values that you type in a file, so that no shell keeps them: --identity @bob.json

`

const replayUsage = `voight replay ID [options]

What no option names keeps its bytes. The changes apply in the order given:
  --set query:id=2                also cookie:, header:, form: and json:
  --set json:user.roles[0]=admin  a value that is JSON is taken as JSON: 2, true, "2"
  --set path=/admin               also method and body
  --add header:X-Role=admin       --remove cookie:session
  --convert json                  or form, multipart, xml, GET, POST
  --edit '{"op":"set","part":"query","name":"id","index":1,"value":"2"}'
                                  any edit, as an agent writes it
A value may name a secret for the same host, of an exchange or of an identity:
{{e412.cookie.session}}, {{bob.cookie.session}}. {{oob.http}} is the address of a new
hook, see voight oob --help.
  --as bob                        put the authentication of an identity first, or none
                                  with anonymous; several with commas, side by side
  --dry-run                       show the request, and send nothing

`

const agentsUsage = `voight agents                  list the agents
voight agents create NAME      make one with its own token, and tell how to connect it
voight agents unmask NAME      let it read the secrets, from its next call on
voight agents mask NAME        hide them again
voight agents remove NAME      forget it: its token opens nothing from then on

An agent sees no cookie and no authorization, and the history says what it did. One in
clear reads them all, to look into a token for example: they go to the provider of its
model, and a page may ask it to send them away. Prefer accounts made for the tests.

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

func hosts(flags *flag.FlagSet) (allowed, excluded *list, rate *float64) {
	allowed, excluded = &list{commas: true}, &list{commas: true}
	flags.Var(allowed, "allow", "allowed `hosts`, separated by commas: lab.test, or *.lab.test for its subdomains; empty for all")
	flags.Var(excluded, "exclude", "excluded `hosts`; empty for none")
	return allowed, excluded, flags.Float64("rate", -1, "`requests` per second for each host, 0 for no limit")
}

func settings(allowed, excluded *list, rate float64) service.ConfigureRequest {
	r := service.ConfigureRequest{Allowed: allowed.optional(), Excluded: excluded.optional()}
	if rate != -1 {
		r.Rate = &rate
	}
	return r
}

func (c *cli) serve(ctx context.Context, flags *flag.FlagSet, args []string) error {
	project := flags.String("project", "", "`name` of the project, created if needed; the last one by default")
	address := flags.String("listen", daemon.DefaultAddress, "`address` of the API, on this machine")
	through := flags.String("proxy", daemon.DefaultProxy, "`address` of the live proxy, or off")
	allowed, excluded, rate := hosts(flags)
	if _, err := parse(flags, args, 0, 0); err != nil {
		return err
	}
	home, err := daemon.DefaultHome()
	if err != nil {
		return err
	}
	return daemon.Run(ctx, daemon.Options{
		Home: home, Address: *address, Proxy: *through, Project: *project, Settings: settings(allowed, excluded, *rate), Log: c.stderr,
	})
}

// ui opens the interface. The address with the token is in a private file: on the
// command line of the browser, every program of the machine would see it.
func (c *cli) ui(ctx context.Context, flags *flag.FlagSet, args []string) error {
	if _, err := parse(flags, args, 0, 0); err != nil {
		return err
	}
	home, err := daemon.DefaultHome()
	if err != nil {
		return err
	}
	page, err := home.Page()
	if err != nil {
		return err
	}
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	if out, err := exec.CommandContext(ctx, opener, page).CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w: %sopen %s in your browser yourself", opener, err, out, page)
	}
	fmt.Fprintf(c.stdout, "the interface opens in your browser, through %s\n", page)
	return nil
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
	return flags.Duration("timeout", 0, "how `long` to wait for them, 10s by default")
}

func (c *cli) send(ctx context.Context, flags *flag.FlagSet, args []string) error {
	var r service.SendRequest
	headers := &list{}
	flags.StringVar(&r.Method, "method", "", "`method`; GET by default, POST with a body")
	flags.StringVar(&r.Method, "X", "", "same as --method")
	flags.Var(headers, "header", "`header` as \"Name: value\"; may be repeated")
	flags.Var(headers, "H", "same as --header")
	data := flags.String("data", "", "`body`, or @file, or @- for the input")
	flags.StringVar(data, "d", "", "same as --data")
	to := flags.String("to", "", "`target` to connect to, such as https://lab.test:8443, whatever the request says")
	raw := flags.String("raw", "", "`file` sent byte for byte, - for the input; needs --to. In HTTP/2, a listing as \"voight read ID --request --raw\" writes it")
	h2 := flags.Bool("http2", false, "send in HTTP/2")
	responsesFlag(flags, &r.Responses)
	timeout := timeoutFlag(flags)
	flags.BoolVar(&r.Literal, "literal", false, literalHelp)
	asJSON := jsonFlag(flags)
	others, err := parse(flags, args, 0, 1)
	if err != nil {
		return err
	}
	r.TimeoutMS = timeout.Milliseconds()
	if *h2 {
		r.Protocol = engine.ProtocolHTTP2
	}
	if r.Raw, r.Target, err = c.exact(*raw, *to); err != nil {
		return err
	}
	if len(others) > 0 {
		r.URL = others[0]
	}
	for _, h := range headers.values {
		field, err := service.ParseField(h)
		if err != nil {
			return errUsage{err}
		}
		r.Headers = append(r.Headers, field)
	}
	if *data != "" {
		content, err := c.textOr(*data)
		if err != nil {
			return err
		}
		bytes := service.NewBytes(content)
		r.Body = &bytes
	}
	return c.call(ctx, "send", r, *asJSON)
}

const literalHelp = "send the names that a value replaces, such as {{e412.cookie}} or {{oob}}, as they are"

// changes are the edits of a replay, whatever the option that gives them.
type changes struct {
	edits *[]edit.Edit
	op    string // "" for a whole edit in JSON
}

func (c changes) String() string { return "" }

func (c changes) Set(s string) error {
	e := edit.Edit{Op: c.op}
	switch c.op {
	case "":
		if err := json.Unmarshal([]byte(s), &e, json.RejectUnknownMembers(true)); err != nil {
			return errors.New(strings.TrimPrefix(err.Error(), "json: "))
		}
	case "convert":
		e.To = s
	default:
		what, value, given := s, "", false
		if c.op != "remove" {
			if what, value, given = strings.Cut(s, "="); !given {
				return errors.New("a value is needed, after =")
			}
		}
		e.Part, e.Name, _ = strings.Cut(what, ":")
		if !given {
			break
		}
		content := jsontext.Value(value)
		switch {
		case e.Part == "json" && content.IsValid():
			e.Value = content
		case utf8.ValidString(value):
			text, err := json.Marshal(value)
			if err != nil {
				return err
			}
			e.Value = text
		default:
			e.Base64 = []byte(value)
		}
	}
	*c.edits = append(*c.edits, e)
	return nil
}

func (c *cli) replay(ctx context.Context, flags *flag.FlagSet, args []string) error {
	var r service.ReplayRequest
	flags.Var(changes{&r.Edits, "set"}, "set", "`part:name=value` to set")
	flags.Var(changes{&r.Edits, "add"}, "add", "`part:name=value` to add")
	flags.Var(changes{&r.Edits, "remove"}, "remove", "`part:name` to remove")
	flags.Var(changes{&r.Edits, "convert"}, "convert", "`format` of the body, or method")
	flags.Var(changes{&r.Edits, ""}, "edit", "an `edit` in JSON")
	raw := flags.String("raw", "", "`file` sent byte for byte in place of the request, - for the input")
	to := flags.String("to", "", "another `target` to connect to, such as https://lab.test:8443")
	flags.StringVar(&r.Protocol, "protocol", "", "`version` to send in: h2 or http/1.1; that of the original by default, and the other one converts the request")
	as := &list{commas: true}
	flags.Var(as, "as", "`identities` to send it as, or anonymous, separated by commas")
	flags.BoolVar(&r.Noise, "noise", false, "send the original again first, and leave out what changes by itself")
	responsesFlag(flags, &r.Responses)
	timeout := timeoutFlag(flags)
	flags.BoolVar(&r.Literal, "literal", false, literalHelp)
	dry := flags.Bool("dry-run", false, "show the request after the changes, with the names of the secrets, and send nothing")
	asJSON := jsonFlag(flags)
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), replayUsage)
		flags.PrintDefaults()
	}
	others, err := parse(flags, args, 1, 1)
	if err != nil {
		return err
	}
	r.ID, r.TimeoutMS, r.As = others[0], timeout.Milliseconds(), as.values
	if r.Raw, r.Target, err = c.exact(*raw, *to); err != nil {
		return err
	}
	if *dry {
		if r.Raw != nil || len(r.As) > 0 || r.Noise {
			return usageError("--dry-run goes with changes, --protocol and --to")
		}
		return c.call(ctx, "draft", service.DraftRequest{ID: r.ID, Edits: r.Edits, Protocol: r.Protocol, Target: r.Target}, *asJSON)
	}
	return c.call(ctx, "replay", r, *asJSON)
}

func (c *cli) compare(ctx context.Context, flags *flag.FlagSet, args []string) error {
	var r service.CompareRequest
	flags.BoolVar(&r.Noise, "noise", false, "send the request of the first one again, and leave out what changes by itself")
	flags.StringVar(&r.NoiseFrom, "noise-from", "", "leave out what changes by itself, as this `exchange` shows: the request of the first one sent again")
	flags.IntVar(&r.From, "from", 0, "first `difference` to show, to read on")
	asJSON := jsonFlag(flags)
	others, err := parse(flags, args, 2, 2)
	if err != nil {
		return err
	}
	r.ID, r.With = others[0], others[1]
	return c.call(ctx, "compare", r, *asJSON)
}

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

func (c *cli) sequence(ctx context.Context, flags *flag.FlagSet, args []string) error {
	asJSON := jsonFlag(flags)
	others, err := parse(flags, args, 1, 1)
	if err != nil {
		return err
	}
	content, err := c.content(others[0])
	if err != nil {
		return err
	}
	var r service.SequenceRequest
	if err := json.Unmarshal(content, &r, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("the sequence is not valid: %w", err)
	}
	return c.call(ctx, "sequence", r, *asJSON)
}

// filters defines the options that select exchanges. The function returned reads
// them once the command line is parsed.
func filters(flags *flag.FlagSet) func() service.SearchRequest {
	var r service.SearchRequest
	status := &list{commas: true}
	flags.StringVar(&r.Host, "host", "", "`host`, or *.lab.test for its subdomains")
	flags.StringVar(&r.Path, "path", "", "a `part` of the path")
	flags.StringVar(&r.Method, "method", "", "`method`")
	flags.Var(status, "status", "`status`: 403, 4xx, 400-499, or several with commas")
	flags.StringVar(&r.Type, "type", "", "a `part` of the content type")
	low := flags.Int64("min-size", -1, "smallest size of the response body, in `bytes`")
	high := flags.Int64("max-size", -1, "largest size of the response body, in `bytes`")
	flags.StringVar(&r.Actor, "actor", "", "`who` sent it: owner, proxy, or agent:name")
	flags.StringVar(&r.As, "as", "", "the `identity` that the request was made as, whoever sent it, anonymous, or undeclared\nfor a session that no identity declares")
	flags.StringVar(&r.Tag, "tag", "", "`tag`")
	flags.StringVar(&r.Protocol, "protocol", "", "`version` spoken with the target: h2 or http/1.1")
	flags.StringVar(&r.Sequence, "sequence", "", "`sequence`, such as s7")
	flags.StringVar(&r.Route, "route", "", "only those of the route of this `ID`, such as e412: see voight sitemap")
	notSent := flags.Bool("not-sent", false, "only the sends that did not leave; --not-sent=false for the others")
	callback := flags.Bool("callback", false, "only those whose {{oob}} received something; --callback=false for the others")
	flags.StringVar(&r.In, "in", "", "look for the text in the `side` \"request\" or \"response\" only")
	flags.BoolVar(&r.Exact, "exact", false, "respect the case of the text")
	flags.StringVar(&r.Before, "before", "", "only exchanges older than this `ID`, to read on")
	return func() service.SearchRequest {
		r.Status = status.values
		flags.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "min-size":
				r.Min = low
			case "max-size":
				r.Max = high
			case "not-sent":
				r.NotSent = notSent
			case "callback":
				r.Callback = callback
			}
		})
		return r
	}
}

func (c *cli) search(ctx context.Context, flags *flag.FlagSet, args []string) error {
	selected := filters(flags)
	limit := flags.Int("limit", 0, "`number` of exchanges, 30 by default")
	asJSON := jsonFlag(flags)
	others, err := parse(flags, args, 0, 1)
	if err != nil {
		return err
	}
	r := selected()
	r.Limit = *limit
	if len(others) > 0 {
		r.Text = others[0]
	}
	return c.call(ctx, "search", r, *asJSON)
}

func (c *cli) read(ctx context.Context, flags *flag.FlagSet, args []string) error {
	var r service.ReadRequest
	request := flags.Bool("request", false, "the request only")
	response := flags.Bool("response", false, "the response only")
	interim := flags.Bool("interim", false, "the interim responses only, 100 to 199, as one text")
	leftover := flags.Bool("leftover", false, "only what came after the last response asked for")
	browser := flags.Bool("browser", false, "with --request or --response, what the browser sent or received when a rule changed it")
	messages := flags.Bool("messages", false, "the messages of a WebSocket; with a number after the ID, that one")
	head := flags.Bool("head", false, "the head only")
	body := flags.Bool("body", false, "the body only, without its chunks and compression; that of the response by default")
	flags.IntVar(&r.From, "from", 0, "first `byte` to show of the head, the body, the interim responses, the leftover, or the JSON value; first place with --grep, first message with --messages")
	flags.IntVar(&r.Length, "length", 0, "`number` of bytes to show")
	flags.StringVar(&r.Grep, "grep", "", "show the places where this `text` is, whatever its case")
	flags.StringVar(&r.JSON, "json-path", "", "show the value at this `path` of a JSON body, such as user.roles[0]")
	raw := flags.Bool("raw", false, "write the exact bytes of the response (in HTTP/2, which has none, its fields one a line then its body), or of the request, the interim responses, the leftover, or one message with their option")
	asJSON := jsonFlag(flags)
	others, err := parse(flags, args, 1, 2)
	if err != nil {
		return err
	}
	r.ID = others[0]
	if len(others) == 2 {
		if r.Message, err = strconv.Atoi(others[1]); err != nil || r.Message < 1 || !*messages {
			return usageError("unexpected argument %q: only the number of a message goes after the ID, with --messages", others[1])
		}
	}
	alone := 0
	for _, given := range []bool{*interim, *leftover, *messages} {
		if given {
			alone++
		}
	}
	switch {
	case alone > 1, alone == 1 && (*request || *response || *head || *body || *browser):
		return usageError("--interim, --leftover and --messages each go alone")
	case *browser && (*request == *response || *head || *body):
		return usageError("--browser goes with --request or --response, and no other view")
	case *browser && *request:
		r.Side = "browser-request"
	case *browser:
		r.Side = "browser-response"
	case *messages:
		r.Side = "messages"
	case *interim:
		r.Side = "interim"
	case *leftover:
		r.Side = "leftover"
	case *request && *response, *head && *body:
		// Both is what comes without either.
	case *request:
		r.Side = "request"
	case *response:
		r.Side = "response"
	}
	switch {
	case *head && !*body:
		r.View = "head"
	case *body && !*head:
		r.View = "body"
	}
	if !*raw {
		return c.call(ctx, "read", r, *asJSON)
	}
	if r != (service.ReadRequest{ID: r.ID, Side: r.Side, Message: r.Message}) || *asJSON {
		return usageError("--raw gives all the bytes: it only goes with the options that name a side")
	}
	if *messages && r.Message == 0 {
		return usageError("--raw gives one message: add its number after the ID")
	}
	return c.call(ctx, "raw", api.RawRequest{ID: r.ID, Side: r.Side, Message: r.Message}, false)
}

func (c *cli) note(ctx context.Context, flags *flag.FlagSet, args []string) error {
	tags, untags := &list{commas: true}, &list{commas: true}
	flags.Var(tags, "tag", "`tags` to add, separated by commas")
	flags.Var(untags, "untag", "`tags` to remove")
	asJSON := jsonFlag(flags)
	others, err := parse(flags, args, 1, 2)
	if err != nil {
		return err
	}
	r := service.NoteRequest{ID: others[0], Tag: tags.values, Untag: untags.values}
	if len(others) > 1 {
		r.Text = others[1]
	}
	return c.call(ctx, "note", r, *asJSON)
}

func (c *cli) configure(ctx context.Context, flags *flag.FlagSet, args []string) error {
	allowed, excluded, rate := hosts(flags)
	never := &list{commas: true}
	flags.Var(never, "never-decrypt", "`hosts` that the proxy lets through unread; empty for none")
	added, removed := &list{}, &list{commas: true}
	flags.Var(added, "add-rule", "`rule` of the proxy in JSON, or @file; may be repeated. See voight configure --help")
	flags.Var(removed, "remove-rule", "`rules` to remove, such as r1")
	identities, forgotten := &list{}, &list{commas: true}
	flags.Var(identities, "identity", "`account` of the target in JSON, or @file; may be repeated")
	flags.Var(forgotten, "remove-identity", "`accounts` to forget, by their names; their values stay hidden")
	history := flags.Bool("history", false, "show the last changes, and who made them")
	before := flags.Int64("before", 0, "with --history, only the changes older than this `one`, to read on")
	asJSON := jsonFlag(flags)
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), configureUsage)
		flags.PrintDefaults()
	}
	if _, err := parse(flags, args, 0, 0); err != nil {
		return err
	}
	r := settings(allowed, excluded, *rate)
	r.History, r.Before = *history, *before
	r.NeverDecrypt, r.RemoveRules, r.RemoveIdentities = never.optional(), removed.values, forgotten.values
	read := func(what, text string, into any) error {
		content, err := c.textOr(text)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(content, into, json.RejectUnknownMembers(true)); err != nil {
			return usageError("the %s is not valid: %s", what, strings.TrimPrefix(err.Error(), "json: "))
		}
		return nil
	}
	for _, text := range added.values {
		var rule proxy.Rule
		if err := read("rule", text, &rule); err != nil {
			return err
		}
		r.AddRules = append(r.AddRules, rule)
	}
	for _, text := range identities.values {
		var identity service.IdentityRequest
		if err := read("identity", text, &identity); err != nil {
			return err
		}
		r.Identities = append(r.Identities, identity)
	}
	return c.call(ctx, "configure", r, *asJSON)
}

func (c *cli) proxy(ctx context.Context, flags *flag.FlagSet, args []string) error {
	asJSON := jsonFlag(flags)
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), proxyUsage)
		flags.PrintDefaults()
	}
	others, err := parse(flags, args, 0, 2)
	switch {
	case err != nil:
		return err
	case len(others) == 0:
		return c.call(ctx, "proxy", struct{}{}, *asJSON)
	case others[0] != "certificate":
		return usageError("unknown action %q: see voight proxy --help", others[0])
	case len(others) == 1:
		return c.call(ctx, "proxy/certificate", struct{}{}, *asJSON)
	}
	client, err := c.client()
	if err != nil {
		return err
	}
	client.JSON = true
	answer, err := client.Call(ctx, "proxy/certificate", struct{}{})
	if err != nil {
		return err
	}
	var certificate service.Certificate
	if err := json.Unmarshal(answer, &certificate); err != nil {
		return err
	}
	file, err := os.OpenFile(others[1], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = file.WriteString(certificate.PEM)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	fmt.Fprintf(c.stdout, "%s written to %s, without its private key\n", certificate.Name, others[1])
	return nil
}

func (c *cli) projects(ctx context.Context, flags *flag.FlagSet, args []string) error {
	har := flags.Bool("har", false, "export in the HAR format, for another tool, the exchanges that the other options select")
	selected := filters(flags)
	asJSON := jsonFlag(flags)
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), projectsUsage)
		flags.PrintDefaults()
	}
	others, err := parse(flags, args, 0, 3)
	if err != nil {
		return err
	}
	r := service.HARRequest{SearchRequest: selected()}
	if len(others) == 3 {
		r.Text = others[2]
	}
	if *har && (len(others) < 2 || others[0] != "export") {
		return usageError("--har goes with voight projects export FILE")
	}
	if !*har && (len(others) == 3 || !reflect.DeepEqual(r, service.HARRequest{})) {
		return usageError("only an export with --har selects exchanges: see voight projects --help")
	}
	switch {
	case len(others) == 0:
		return c.call(ctx, "projects", struct{}{}, *asJSON)
	case len(others) == 1:
		return usageError("%s needs a name: see voight projects --help", others[0])
	}
	switch action, name := others[0], others[1]; action {
	case "open", "create":
		return c.call(ctx, "projects/open", api.OpenRequest{Name: name, Create: action == "create"}, *asJSON)
	case "export":
		path, err := filepath.Abs(name) // the daemon runs in another folder
		if err != nil {
			return err
		}
		if r.File = path; *har {
			return c.call(ctx, "projects/export-har", r, *asJSON)
		}
		return c.call(ctx, "projects/export", api.ExportRequest{Path: path}, *asJSON)
	}
	return usageError("unknown action %q: see voight projects --help", others[0])
}

func (c *cli) rebuild(ctx context.Context, flags *flag.FlagSet, args []string) error {
	asJSON := jsonFlag(flags)
	if _, err := parse(flags, args, 0, 0); err != nil {
		return err
	}
	return c.call(ctx, "rebuild", struct{}{}, *asJSON)
}
