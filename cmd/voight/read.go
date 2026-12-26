package main

import (
	"context"
	"flag"
	"strconv"

	"github.com/JoshuaMart/voight/internal/api"
	"github.com/JoshuaMart/voight/internal/service"
)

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
