package main

import (
	"context"
	"flag"
	"fmt"
	"slices"
	"strings"

	"encoding/json/v2"

	"github.com/JoshuaMart/voight/internal/proxy"
	"github.com/JoshuaMart/voight/internal/service"
)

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

func (c *cli) configure(ctx context.Context, flags *flag.FlagSet, args []string) error {
	sending := hosts(flags)
	never := &list{commas: true}
	flags.Var(never, "never-decrypt", "`hosts` that the proxy lets through unread; empty for none")
	headers := &list{}
	flags.Var(headers, "header", "`header` as \"Name: value\" that a request made from a URL gets when it has none of that name; may be repeated.\nThose given replace those in force. The word default stands for those of Chrome; empty for none")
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
	r := sending.settings()
	r.History, r.Before = *history, *before
	if r.Headers = headers.optional(); r.Headers != nil {
		*r.Headers = slices.DeleteFunc(*r.Headers, func(h string) bool { return h == "" })
	}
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
