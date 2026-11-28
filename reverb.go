package laravel

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"net"
	"strconv"
	"strings"

	"go.laravel.com/console"
	"go.laravel.com/internal/reverb"
)

// reverbStartCommand runs a Reverb server, which browsers connect to with
// Laravel Echo and the application publishes broadcasts through.
type reverbStartCommand struct {
	app *App

	host  string
	port  *int
	path  *string
	debug bool
}

func (*reverbStartCommand) Name() string        { return "reverb:start" }
func (*reverbStartCommand) Description() string { return "Start the Reverb server" }
func (*reverbStartCommand) LongRunning() bool   { return true }

func (r *reverbStartCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&r.host, "host", "", "Listen on this `address`, instead of the Reverb configuration's")
	flags.Func("port", "Listen on this `port`, instead of the Reverb configuration's", func(value string) error {
		number, err := strconv.Atoi(value)
		switch {
		case err != nil && !errors.Is(err, strconv.ErrRange):
			return errors.New("expected a whole number")
		case err != nil || number < 0 || number > 65535:
			return errors.New("expected a number from 0 to 65535")
		}
		r.port = &number

		return nil
	})
	flags.Func("path", "Prefix every route with this `path`, instead of the Reverb configuration's", func(value string) error {
		r.path = &value

		return nil
	})
	flags.BoolVar(&r.debug, "debug", false, "Show each connection, subscription, and message")
}

func (r *reverbStartCommand) Run(ctx context.Context, c *console.Console) error {
	cfg := r.app.Config()
	settings := cfg.Reverb
	settings.Host = cmp.Or(r.host, settings.Host)
	if r.port != nil {
		settings.Port = *r.port
	}
	if r.path != nil {
		settings.Path = *r.path
	}
	if len(settings.Apps) == 0 {
		return errors.New("there is no Reverb application to serve; set `REVERB_APP_ID`, `REVERB_APP_KEY`, and `REVERB_APP_SECRET`")
	}
	for _, app := range settings.Apps {
		if app.ID == "" || app.Key == "" || app.Secret == "" {
			return errors.New("each Reverb application needs an ID, a key, and a secret")
		}
	}

	var tlsConfig *tls.Config
	if settings.TLSCertificate != "" {
		var err error
		if tlsConfig, err = reverb.TLSConfig(settings.TLSCertificate, settings.TLSKey, cfg.App.BasePath); err != nil {
			return err
		}
	}
	address := net.JoinHostPort(settings.Host, strconv.Itoa(settings.Port))
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("failed to listen on `%s`: %w", address, err)
	}

	var log reverb.Log
	var activities <-chan reverb.Activity
	if r.debug {
		log, activities = reverb.NewLog()
	}
	scheme, path := "ws", strings.Trim(settings.Path, "/")
	if tlsConfig != nil {
		scheme = "wss"
	}
	if path != "" {
		path = "/" + path
	}
	c.Infof("Reverb running at `%s://%s%s`. Press Ctrl+C to stop.", scheme, listener.Addr(), path)

	served := make(chan error, 1)
	go func() { served <- reverb.Serve(ctx, listener, settings, tlsConfig, log) }()
	for {
		select {
		case err := <-served:
			return err
		case activity := <-activities:
			if activity.Failed() {
				c.Warn(activity.String())
			} else {
				c.Info(activity.String())
			}
		}
	}
}
