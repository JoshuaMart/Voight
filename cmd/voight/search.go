package main

import (
	"context"
	"flag"

	"github.com/JoshuaMart/voight/internal/service"
)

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
