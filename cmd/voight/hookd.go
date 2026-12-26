package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/internal/daemon"
	"github.com/JoshuaMart/voight/internal/hookd"
)

const hookdUsage = `voight hookd                   tell whether a Hookd server is set, and whether it answers
voight hookd set ADDRESS       set it, such as https://hookd.example.com, and read the key of its API
                               from the input
voight hookd remove            forget it

Hookd receives what a target sends to the addresses that {{oob}} makes. Its address and
its key stay in a private file of the folder of Voight. No agent and no project has them.

`

// hookd works on the files of Voight, as agents does: no call gives the key.
func (c *cli) hookd(ctx context.Context, flags *flag.FlagSet, args []string) error {
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), hookdUsage)
		flags.PrintDefaults()
	}
	others, err := parse(flags, args, 0, 2)
	if err != nil {
		return err
	}
	home, err := daemon.DefaultHome()
	if err != nil {
		return err
	}
	switch {
	case len(others) == 0:
		config, err := home.Hookd()
		if err != nil {
			return err
		}
		if config == (hookd.Config{}) {
			fmt.Fprintln(c.stdout, "no Hookd server is set, so {{oob}} is off: set one with \"voight hookd set ADDRESS\"")
			return nil
		}
		fmt.Fprintf(c.stdout, "a Hookd server is set in %s\n", home.HookdFile())
		return c.checkHookd(ctx, config)
	case others[0] == "remove" && len(others) == 1:
		if err := home.RemoveHookd(); err != nil {
			return err
		}
		fmt.Fprintln(c.stdout, "the Hookd server is forgotten: {{oob}} is off, and the callbacks still to come are not read")
		return nil
	case others[0] == "set" && len(others) == 2:
		key, err := c.secret(ctx, "key of the API of Hookd: ")
		if err != nil {
			return err
		}
		config := hookd.Config{Address: others[1], Key: key}
		if err := home.SetHookd(config); err != nil {
			return err
		}
		fmt.Fprintln(c.stdout, "the Hookd server is set, and a daemon that runs uses it from now on")
		return c.checkHookd(ctx, config)
	case others[0] == "set":
		return usageError("give the address of the server: see voight hookd --help")
	}
	return usageError("unknown action %q: see voight hookd --help", strings.Join(others, " "))
}

func (c *cli) checkHookd(ctx context.Context, config hookd.Config) error {
	client, err := hookd.New(config)
	if err != nil {
		return err
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := client.Check(ctx); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			err = errors.New("Hookd cannot be reached: it takes too long to answer")
		}
		return err
	}
	fmt.Fprintln(c.stdout, "it answers, and takes the key")
	return nil
}

// secret reads a line of the input, without showing it when it is typed.
func (c *cli) secret(ctx context.Context, question string) (string, error) {
	if file, isFile := c.stdin.(*os.File); isFile {
		if info, err := file.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			fmt.Fprint(c.stderr, question)
			echo := func(how string) {
				command := exec.Command("stty", how)
				command.Stdin = file
				command.Run() // without it, the line shows
			}
			echo("-echo")
			defer fmt.Fprintln(c.stderr)
			defer echo("echo")
		}
	}
	type line struct {
		text string
		err  error
	}
	read := make(chan line, 1)
	go func() {
		text, err := bufio.NewReader(io.LimitReader(c.stdin, 1<<16)).ReadString('\n')
		if errors.Is(err, io.EOF) {
			err = nil
		}
		read <- line{strings.TrimSpace(text), err}
	}()
	select {
	case l := <-read:
		return l.text, l.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
