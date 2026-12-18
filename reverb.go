package laravel

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"

	"go.laravel.com/console"
	"go.laravel.com/internal/reverb"
	"go.laravel.com/redis"
	"go.laravel.com/web"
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
	portFlag(flags, &r.port, "Listen on this `port`, instead of the Reverb configuration's")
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
		return errors.New("no Reverb application is configured; set `REVERB_APP_ID`, `REVERB_APP_KEY`, and `REVERB_APP_SECRET`")
	}
	for _, app := range settings.Apps {
		if app.ID == "" || app.Key == "" || app.Secret == "" {
			return errors.New("each Reverb application needs an ID, a key, and a secret")
		}
	}

	var scaling redis.Client
	if settings.Scaling != nil {
		name := settings.Scaling.Connection
		if server, ok := cfg.Redis.Connections[name]; !ok || len(server.Cluster) > 0 {
			return fmt.Errorf("no standalone Redis server named `%s` is configured for scaling Reverb; set `REVERB_SCALING_CONNECTION` to one", name)
		}
		var err error
		if scaling, err = r.app.redis.Client(name); err != nil {
			return err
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
	go func() { served <- reverb.Serve(ctx, listener, settings, tlsConfig, scaling, log, r.app.reverbHandler) }()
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

func (a *App) reverbHandler(routes http.Handler) http.Handler {
	if len(a.reverb) == 0 {
		return routes
	}

	// Reverb has no view reload endpoint, even when the application is debugging.
	cfg := *a.Config()
	cfg.App.Debug = false
	limit := cfg.Reverb.MaxRequestSize
	kernel := &web.Kernel{
		Config:  &cfg,
		Handler: web.WrapHandler(routes).Through(a.reverb...),
		Scope: func(r *web.Request) context.Context {
			limits := r.Limits()
			limits.Body, limits.Uploads = limit, limit
			r.SetLimits(limits)

			return a.requestContext(r)
		},
		Logger:     a.kernel.Logger,
		Background: a.kernel.Background,
		Errors: web.Errors{
			Ignore: a.kernel.Errors.Ignore,
			Report: a.kernel.Errors.Report,
			Render: func(_ *web.Request, err error) *web.Response {
				return web.NoContent().WithStatus(web.StatusOf(err))
			},
		},
	}

	return http.MaxBytesHandler(kernel, limit)
}
