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
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"time"

	"encoding/json/v2"

	"github.com/JoshuaMart/voight/internal/api"
	"github.com/JoshuaMart/voight/internal/daemon"
	"github.com/JoshuaMart/voight/internal/service"
)

const usage = `Voight sends exact bytes, and remembers everything.

  voight serve                    run the daemon, until Ctrl-C
  voight send URL                 send a well-formed request, read the answer
  voight send --to TARGET --raw FILE
                                  send the bytes of a file as they are, - for the input
  voight sequence FILE            play connections and steps described in JSON
  voight search [TEXT]            find exchanges, the last ones first
  voight read ID                  read a part of an exchange (e412) or a sequence (s7)
  voight note ID [TEXT]           comment or tag an exchange
  voight configure                show or change the scope and the rate
  voight projects                 list, create, open or export projects, in HAR too
  voight rebuild                  compute again what the history derives from the bytes

"voight COMMAND --help" lists the options. --json gives JSON for scripts.
VOIGHT_HOME changes the folder of Voight, ~/.voight.
`

const projectsUsage = `voight projects                list the projects
voight projects create NAME    create a project and open it
voight projects open NAME      open a project, and close the current one
voight projects export FILE    copy the open project to a new file
voight projects export FILE --har [TEXT]
                               write exchanges to a new HAR file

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
		"serve": c.serve, "send": c.send, "sequence": c.sequence, "search": c.search, "read": c.read,
		"note": c.note, "configure": c.configure, "projects": c.projects, "rebuild": c.rebuild,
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
	case ctx.Err() != nil:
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
	allowed, excluded, rate := hosts(flags)
	if _, err := parse(flags, args, 0, 0); err != nil {
		return err
	}
	home, err := daemon.DefaultHome()
	if err != nil {
		return err
	}
	return daemon.Run(ctx, daemon.Options{
		Home: home, Address: *address, Project: *project, Settings: settings(allowed, excluded, *rate), Log: c.stderr,
	})
}

// call makes a call to the daemon and prints the answer.
func (c *cli) call(ctx context.Context, name string, request any, asJSON bool) error {
	home, err := daemon.DefaultHome()
	if err != nil {
		return err
	}
	address, token, err := home.Find()
	if err != nil {
		return err
	}
	client := &api.Client{Address: address, Token: token, JSON: asJSON}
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
	raw := flags.String("raw", "", "`file` sent byte for byte, - for the input; needs --to")
	flags.IntVar(&r.Responses, "responses", 1, "`number` of responses to wait for")
	timeout := flags.Duration("timeout", 10*time.Second, "how long to wait for them")
	asJSON := jsonFlag(flags)
	others, err := parse(flags, args, 0, 1)
	if err != nil {
		return err
	}
	r.TimeoutMS = timeout.Milliseconds()
	if *to != "" {
		target, err := service.ParseTarget(*to)
		if err != nil {
			return errUsage{err}
		}
		r.Target = &target
	}
	if len(others) > 0 {
		r.URL = others[0]
	}
	if *raw != "" {
		content, err := c.content(*raw)
		if err != nil {
			return err
		}
		bytes := service.NewBytes(content)
		r.Raw = &bytes
	}
	for _, h := range headers.values {
		name, value, found := strings.Cut(h, ":")
		if !found {
			return usageError("%q is not a header such as \"Name: value\"; use --raw for a malformed one", h)
		}
		r.Headers = append(r.Headers, service.Field{Name: name, Value: strings.TrimPrefix(value, " ")})
	}
	if *data != "" {
		content := []byte(*data)
		if name, isFile := strings.CutPrefix(*data, "@"); isFile {
			if content, err = c.content(name); err != nil {
				return err
			}
		}
		bytes := service.NewBytes(content)
		r.Body = &bytes
	}
	return c.call(ctx, "send", r, *asJSON)
}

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
	flags.StringVar(&r.Tag, "tag", "", "`tag`")
	flags.StringVar(&r.Sequence, "sequence", "", "`sequence`, such as s7")
	notSent := flags.Bool("not-sent", false, "only the sends that did not leave; --not-sent=false for the others")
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
			}
		})
		return r
	}
}

func (c *cli) search(ctx context.Context, flags *flag.FlagSet, args []string) error {
	selected := filters(flags)
	limit := flags.Int("limit", 30, "`number` of exchanges")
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
	head := flags.Bool("head", false, "the head only")
	body := flags.Bool("body", false, "the body only, without its chunks and compression; that of the response by default")
	flags.IntVar(&r.From, "from", 0, "first `byte` to show of the head, the body, the interim responses, the leftover, or the JSON value; first place with --grep")
	flags.IntVar(&r.Length, "length", 0, "`number` of bytes to show")
	flags.StringVar(&r.Grep, "grep", "", "show the places where this `text` is, whatever its case")
	flags.StringVar(&r.JSON, "json-path", "", "show the value at this `path` of a JSON body, such as user.roles[0]")
	raw := flags.Bool("raw", false, "write the exact bytes of the response, or of the request, the interim responses or the leftover with their option")
	asJSON := jsonFlag(flags)
	others, err := parse(flags, args, 1, 1)
	if err != nil {
		return err
	}
	r.ID = others[0]
	switch {
	case *interim && *leftover, (*interim || *leftover) && (*request || *response || *head || *body):
		return usageError("--interim and --leftover each go alone")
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
	if r != (service.ReadRequest{ID: r.ID, Side: r.Side}) || *asJSON {
		return usageError("--raw gives all the bytes: it only goes with --request, --response, --interim or --leftover")
	}
	return c.call(ctx, "raw", api.RawRequest{ID: r.ID, Side: r.Side}, false)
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
	history := flags.Bool("history", false, "show the last changes, and who made them")
	before := flags.Int64("before", 0, "with --history, only the changes older than this `one`, to read on")
	asJSON := jsonFlag(flags)
	if _, err := parse(flags, args, 0, 0); err != nil {
		return err
	}
	r := settings(allowed, excluded, *rate)
	r.History, r.Before = *history, *before
	return c.call(ctx, "configure", r, *asJSON)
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
