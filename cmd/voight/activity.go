package main

import (
	"context"
	"flag"

	"github.com/JoshuaMart/voight/internal/service"
)

func (c *cli) activity(ctx context.Context, flags *flag.FlagSet, args []string) error {
	var r service.ActivityRequest
	flags.StringVar(&r.Kind, "kind", "", "only the calls that `read`, send, note or configure, those that failed, or the callbacks:\nread, send, note, configure, failed or callback")
	flags.StringVar(&r.Before, "before", "", "only what is older than this `call`, such as c12, to read on")
	flags.IntVar(&r.Limit, "limit", 0, "`number` of calls, 100 by default")
	asJSON := jsonFlag(flags)
	others, err := parse(flags, args, 0, 1)
	if err != nil {
		return err
	}
	if len(others) > 0 {
		r.Agent = others[0]
	}
	return c.call(ctx, "activity", r, *asJSON)
}
