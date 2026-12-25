// Package daemon runs Voight: one process that owns the projects and answers on
// a port of this machine.
package daemon

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"time"

	"github.com/JoshuaMart/voight/internal/api"
	"github.com/JoshuaMart/voight/internal/service"
)

// DefaultAddress is where the daemon listens.
const DefaultAddress = "127.0.0.1:8484"

// owner is the actor of the token made at the first start.
const owner = "owner"

// stopTimeout bounds the end of the calls in progress, once their sequences are
// cancelled and recorded.
const stopTimeout = 10 * time.Second

// Options configures [Run].
type Options struct {
	Home    Home
	Address string // DefaultAddress when empty
	// Project is created if needed. The last one opened is used when it is empty.
	Project string
	// Settings are applied to the project at the start.
	Settings service.ConfigureRequest
	// Log receives a few lines for the owner. No secret goes there.
	Log io.Writer
}

// Run runs the daemon until ctx ends, then stops it cleanly: what is being sent
// is cancelled, and recorded.
func Run(ctx context.Context, o Options) (err error) {
	if err := o.Home.create(); err != nil {
		return err
	}
	lock, err := o.Home.lockAlone()
	if err != nil {
		return err
	}
	defer lock.Close()
	os.Remove(o.Home.path("daemon.json")) // that of a daemon that died
	token, err := o.Home.token()
	if err != nil {
		return err
	}
	listener, address, err := listen(o.Address)
	if err != nil {
		return err
	}
	defer listener.Close()

	s, err := service.New(service.Options{Dir: string(o.Home), Own: []netip.AddrPort{address}})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Stop()) }()
	name := o.Project
	if name == "" {
		name = s.LastProject()
	}
	project, err := s.Open(name, service.MayCreate)
	if err != nil {
		return err
	}
	if _, err := s.Configure(ctx, owner, o.Settings); err != nil {
		return err
	}

	server := &http.Server{
		Handler:           api.New(s, int(address.Port()), onlyOwner(token)),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       time.Minute,
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	defer server.Close()
	if err := o.Home.saveInstance(instance{Address: address.String(), PID: os.Getpid()}); err != nil {
		return err
	}
	defer os.Remove(o.Home.path("daemon.json"))
	fmt.Fprintf(o.Log, "Voight listens on %s, project %s (%s)\n", address, project.Name, project.Path)
	if project.Recovered > 0 {
		fmt.Fprintf(o.Log, "sequences that a crash interrupted: %d, their exchanges say \"interrupted\"\n", project.Recovered)
	}
	if project.RecoveredBrowser > 0 {
		fmt.Fprintf(o.Log, "connections of the browser that a crash cut: %d\n", project.RecoveredBrowser)
	}
	for _, warning := range project.Warnings {
		fmt.Fprintf(o.Log, "warning: %s\n", warning)
	}

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	fmt.Fprintln(o.Log, "Voight stops")
	stopped := s.Stop()
	ending, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	return errors.Join(stopped, server.Shutdown(ending))
}

// listen refuses an address that other machines reach: whoever has the API has
// everything Voight knows.
func listen(address string) (net.Listener, netip.AddrPort, error) {
	if address == "" {
		address = DefaultAddress
	}
	resolved, err := net.ResolveTCPAddr("tcp", address)
	if err != nil {
		return nil, netip.AddrPort{}, err
	}
	if !resolved.IP.IsLoopback() {
		return nil, netip.AddrPort{}, fmt.Errorf("%s is reachable from other machines: listen on 127.0.0.1", address)
	}
	listener, err := net.ListenTCP("tcp", resolved)
	if err != nil {
		return nil, netip.AddrPort{}, fmt.Errorf("%w: give another address with --listen", err)
	}
	return listener, listener.Addr().(*net.TCPAddr).AddrPort(), nil
}

// onlyOwner knows one token. Those of the agents come with the masking of
// secrets, since any valid token gives full access.
func onlyOwner(token string) api.Actors {
	want := sha256.Sum256([]byte(token))
	return func(given string) (string, bool) {
		got := sha256.Sum256([]byte(given))
		return owner, subtle.ConstantTimeCompare(got[:], want[:]) == 1
	}
}
