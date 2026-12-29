package main

import (
	"context"
	"flag"
	"fmt"

	"github.com/JoshuaMart/voight/internal/service"
)

const sitemapUsage = `voight sitemap [options]          list the routes, and what was not tried on them
voight sitemap --named --host H   list what the pages of a host name, and that nobody requested
voight sitemap ID                 show the route of an exchange, with all that is known
voight sitemap merge ID ID        make one route of those of several exchanges
voight sitemap split ID [--all]   give the path of an exchange its own route, or one to each
                                  path of its route
voight sitemap undo ID            forget the correction of a route

"Tried" says that a replay sent another value than the original, or a send another one
than the first request of the route, not that the parameter is safe. Only what went
through Voight is there.

`

func (c *cli) sitemap(ctx context.Context, flags *flag.FlagSet, args []string) error {
	var r service.SitemapRequest
	flags.StringVar(&r.NotTried, "not-tried", "", "only the routes with `something` left: route when no replay tested it, parameter\n"+
		"when nobody sent another value for one, identity when one never called it")
	flags.BoolVar(&r.Probed, "probed", false, "only the paths and methods that tries made up, all answered 404, 405, or a page that says so: they are apart from the others")
	flags.BoolVar(&r.Named, "named", false, "what the pages and the scripts of the history name, and that nobody requested: forms and\nprograms first, then files by folder. Nothing is sent")
	flags.StringVar(&r.As, "as", "", "count what was tried as this `identity` only, or as anonymous")
	flags.StringVar(&r.Host, "host", "", "`host`, or *.lab.test for its subdomains")
	flags.StringVar(&r.Path, "path", "", "a `part` of the path of the route, such as users/{id}")
	flags.StringVar(&r.Method, "method", "", "`method`")
	flags.StringVar(&r.Type, "type", "", "a `part` of the content type of the responses")
	flags.IntVar(&r.From, "from", 0, "first `route` or line to show, to read on")
	flags.IntVar(&r.Limit, "limit", 0, "`number` of routes, 30 at most by default, or of parameters for one route")
	flags.BoolVar(&r.All, "all", false, "with split: a route for each path")
	asJSON := jsonFlag(flags)
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), sitemapUsage)
		flags.PrintDefaults()
	}
	others, err := parse(flags, args, 0, 1000)
	if err != nil {
		return err
	}
	switch {
	case len(others) == 0:
	case others[0] == "merge" && len(others) > 2:
		r.Merge = others[1:]
	case others[0] == "split" && len(others) == 2:
		r.Split = others[1]
	case others[0] == "undo" && len(others) == 2:
		r.Undo = others[1]
	case len(others) == 1:
		r.ID = others[0]
	default:
		return usageError("give an exchange, merge ID ID, split ID, or undo ID")
	}
	return c.call(ctx, "sitemap", r, *asJSON)
}
