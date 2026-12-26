package main

import (
	"context"
	"flag"

	"github.com/JoshuaMart/voight/internal/service"
)

func (c *cli) sequences(ctx context.Context, flags *flag.FlagSet, args []string) error {
	var r service.SequencesRequest
	flags.StringVar(&r.Actor, "actor", "", "only those of `owner` or of agent:NAME")
	flags.StringVar(&r.Before, "before", "", "only those older than this `sequence`, such as s12, to read on")
	flags.IntVar(&r.Limit, "limit", 0, "`number` of sequences, 30 by default")
	asJSON := jsonFlag(flags)
	if _, err := parse(flags, args, 0, 0); err != nil {
		return err
	}
	return c.call(ctx, "sequences", r, *asJSON)
}
