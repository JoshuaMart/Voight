package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"

	"github.com/JoshuaMart/voight/internal/daemon"
)

func (c *cli) serve(ctx context.Context, flags *flag.FlagSet, args []string) error {
	project := flags.String("project", "", "`name` of the project, created if needed; the last one by default")
	address := flags.String("listen", daemon.DefaultAddress, "`address` of the API, on this machine")
	through := flags.String("proxy", daemon.DefaultProxy, "`address` of the live proxy, or off")
	allowed, excluded, rate := hosts(flags)
	if _, err := parse(flags, args, 0, 0); err != nil {
		return err
	}
	home, err := daemon.DefaultHome()
	if err != nil {
		return err
	}
	return daemon.Run(ctx, daemon.Options{
		Home: home, Address: *address, Proxy: *through, Project: *project, Settings: settings(allowed, excluded, *rate), Log: c.stderr, Colors: colors(c.stderr),
	})
}

// colors tells whether what is written there is read on a terminal that has them.
func colors(w io.Writer) bool {
	return isTerminal(w) && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
}

// isTerminal takes the input or an output.
func isTerminal(stream any) bool {
	file, isFile := stream.(*os.File)
	if !isFile {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// ui opens the interface. The address with the token is in a private file: on the
// command line of the browser, every program of the machine would see it.
func (c *cli) ui(ctx context.Context, flags *flag.FlagSet, args []string) error {
	if _, err := parse(flags, args, 0, 0); err != nil {
		return err
	}
	home, err := daemon.DefaultHome()
	if err != nil {
		return err
	}
	page, err := home.Page()
	if err != nil {
		return err
	}
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	if out, err := exec.CommandContext(ctx, opener, page).CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w: %sopen %s in your browser yourself", opener, err, out, page)
	}
	fmt.Fprintf(c.stdout, "the interface opens in your browser, through %s\n", page)
	return nil
}
