// Package daemon runs Voight: one process that owns the projects and answers on
// a port of this machine.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"time"

	"github.com/JoshuaMart/voight/internal/api"
	"github.com/JoshuaMart/voight/internal/proxy"
	"github.com/JoshuaMart/voight/internal/service"
	"github.com/JoshuaMart/voight/web"
)

// DefaultAddress is where the daemon listens.
const DefaultAddress = "127.0.0.1:8484"

// DefaultProxy is where the live proxy listens, and NoProxy the address that
// means none.
const (
	DefaultProxy = "127.0.0.1:8080"
	NoProxy      = "off"
)

// watchEvery is how often the daemon looks whether the browser is recorded.
const watchEvery = 2 * time.Second

// stopTimeout bounds the end of the calls in progress, once their sequences are
// cancelled and recorded.
const stopTimeout = 10 * time.Second

// Options configures [Run].
type Options struct {
	Home    Home
	Address string // DefaultAddress when empty
	Proxy   string // DefaultProxy when empty
	// Project is created if needed. The last one opened is used when it is empty.
	Project string
	// Settings are applied to the project at the start.
	Settings service.ConfigureRequest
	// Log receives a few lines for the owner. No secret goes there.
	Log io.Writer
	// Colors is for a Log that is a terminal.
	Colors bool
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

	options := service.Options{Dir: string(o.Home), Own: []netip.AddrPort{address}, Hookd: o.Home.Hookd, InClear: o.Home.InClear}
	if options.Authority, err = o.Home.authority(); err != nil {
		return err
	}
	var browsers net.Listener
	if o.Proxy != NoProxy {
		if browsers, err = listenProxy(o.Proxy); err != nil {
			return err
		}
		defer browsers.Close()
		at := browsers.Addr().(*net.TCPAddr).AddrPort()
		options.Own, options.Proxy = append(options.Own, at), at.String()
	}
	s, err := service.New(options)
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
	configured, err := s.Configure(ctx, service.Owner, o.Settings)
	if err != nil {
		return err
	}

	server := &http.Server{
		Handler:           api.New(s, int(address.Port()), o.Home.actors(token), web.Handler()),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       time.Minute,
	}
	served := make(chan error, 2)
	go func() { served <- server.Serve(listener) }()
	defer server.Close()
	if browsers != nil {
		p := proxy.New(s, options.Authority)
		go func() { served <- p.Serve(browsers) }()
		// The project closes first, which records the connections, and why.
		defer func() {
			err = errors.Join(err, s.Stop())
			p.Close(errors.New("Voight is stopping"))
		}()
	}
	if err := o.Home.saveInstance(instance{Address: address.String(), PID: os.Getpid()}); err != nil {
		return err
	}
	defer os.Remove(o.Home.path("daemon.json"))
	out := screen{o.Log, o.Colors}
	o.started(ctx, out, address.String(), project, configured.Settings, browsers)
	if browsers != nil {
		go watch(ctx, s, out)
	}

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	fmt.Fprintln(o.Log, "\nVoight stops") // after the ^C of the terminal
	stopped := s.Stop()
	ending, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	return errors.Join(stopped, server.Shutdown(ending))
}

// watch tells when the traffic of the browser is no longer recorded, and when it
// is again.
func watch(ctx context.Context, s *service.Service, out screen) {
	ticker := time.NewTicker(watchEvery)
	defer ticker.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		r := s.Recording()
		switch now := r.Failing != ""; {
		case now && !failing:
			fmt.Fprintf(out, "%s: %s. The browser goes on, and what it does is lost once the memory is full\n", out.paint(red, "RECORDING STOPPED"), r.Failing)
			failing = true
		case !now && failing:
			fmt.Fprintf(out, "%s: \"voight proxy\" tells what is missing, if anything\n", out.paint(green, "recording again"))
			failing = false
		}
	}
}

// listenProxy accepts any address: the owner may test another device. The proxy
// gives nothing of what Voight knows.
func listenProxy(address string) (net.Listener, error) {
	if address == "" {
		address = DefaultProxy
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("the live proxy: %w: give another address with --proxy, or off", err)
	}
	return listener, nil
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
