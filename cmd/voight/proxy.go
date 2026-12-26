package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"encoding/json/v2"

	"github.com/JoshuaMart/voight/internal/service"
)

const proxyUsage = `voight proxy                       show what goes on in the live proxy
voight proxy certificate           show the certificate of Voight, and how to use it
voight proxy certificate FILE      write the certificate to a new file

`

func (c *cli) proxy(ctx context.Context, flags *flag.FlagSet, args []string) error {
	asJSON := jsonFlag(flags)
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), proxyUsage)
		flags.PrintDefaults()
	}
	others, err := parse(flags, args, 0, 2)
	switch {
	case err != nil:
		return err
	case len(others) == 0:
		return c.call(ctx, "proxy", struct{}{}, *asJSON)
	case others[0] != "certificate":
		return usageError("unknown action %q: see voight proxy --help", others[0])
	case len(others) == 1:
		return c.call(ctx, "proxy/certificate", struct{}{}, *asJSON)
	}
	client, err := c.client()
	if err != nil {
		return err
	}
	client.JSON = true
	answer, err := client.Call(ctx, "proxy/certificate", struct{}{})
	if err != nil {
		return err
	}
	var certificate service.Certificate
	if err := json.Unmarshal(answer, &certificate); err != nil {
		return err
	}
	file, err := os.OpenFile(others[1], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = file.WriteString(certificate.PEM)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	fmt.Fprintf(c.stdout, "%s written to %s, without its private key\n", certificate.Name, others[1])
	return nil
}
