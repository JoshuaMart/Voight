package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"unicode/utf8"

	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/service"
)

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
