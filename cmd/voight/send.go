package main

import (
	"context"
	"flag"
	"fmt"

	"encoding/json/v2"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/service"
)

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
