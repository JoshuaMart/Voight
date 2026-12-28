package main

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"
	"reflect"

	"github.com/JoshuaMart/voight/internal/api"
	"github.com/JoshuaMart/voight/internal/service"
)

const projectsUsage = `voight projects                list the projects
voight projects create NAME    create a project and open it
voight projects open NAME      open a project, and close the current one
voight projects delete NAME    delete a project that is not open, for good
voight projects export FILE    copy the open project to a new file
voight projects export FILE --har [TEXT]
                               write exchanges to a new HAR file

`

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
	case "delete":
		return c.call(ctx, "projects/delete", api.DeleteRequest{Name: name}, *asJSON)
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
