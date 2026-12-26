package main

import (
	"context"
	"flag"
	"fmt"

	"github.com/JoshuaMart/voight/internal/service"
)

const oobUsage = `voight oob                    list the last hooks, and what they received
voight oob ID                 those of an exchange (e412), a sequence (s7) or a hook (h3)
voight oob ID --wait          wait until one of them receives something
voight oob i5                 read a callback
voight oob --create 1         make a hook for a payload that Voight does not send

In a request, a name becomes the address of a new hook, one for each place:
  {{oob}}         its host name
  {{oob.http}}    its URL, and {{oob.https}}
  {{oob.smtp}}    its mail address
  {{oob.http.7d}} one that lives 7 days, and {{oob.7d}}

`

func (c *cli) oob(ctx context.Context, flags *flag.FlagSet, args []string) error {
	var r service.OOBRequest
	flags.BoolVar(&r.Wait, "wait", false, "wait for the first callback")
	timeout := flags.Duration("timeout", 0, "how `long` to wait, 30s by default")
	flags.StringVar(&r.After, "after", "", "only the callbacks after this `one`, such as i5")
	flags.StringVar(&r.Before, "before", "", "only the hooks, or the callbacks, before this `one`, to read on")
	flags.IntVar(&r.Create, "create", 0, "`number` of hooks to make")
	flags.StringVar(&r.TTL, "ttl", "", "`life` of the hooks made, such as 7d")
	flags.IntVar(&r.From, "from", 0, "first `byte` to show of a callback")
	flags.IntVar(&r.Length, "length", 0, "`number` of bytes to show")
	asJSON := jsonFlag(flags)
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), oobUsage)
		flags.PrintDefaults()
	}
	others, err := parse(flags, args, 0, 1)
	if err != nil {
		return err
	}
	if len(others) > 0 {
		r.ID = others[0]
	}
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "timeout" && r.Wait {
			r.TimeoutMS = max(timeout.Milliseconds(), 1) // 0 is to look once, and not the default
		}
	})
	return c.call(ctx, "oob", r, *asJSON)
}
