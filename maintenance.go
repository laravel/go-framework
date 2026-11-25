package laravel

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"

	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/internal/maintenance"
	"go.laravel.com/urls"
)

// IsDownForMaintenance reports whether the application that ctx carries is
// down for maintenance, which the down command starts and the up command
// ends:
//
//	if laravel.IsDownForMaintenance(ctx) {
//		return nil // Try again once the application is back up.
//	}
//
// It panics when ctx doesn't carry the application.
func IsDownForMaintenance(ctx context.Context) bool {
	_, err := os.Stat(maintenance.Path(config.From(ctx).App.StoragePath()))

	return err == nil
}

type downCommand struct {
	app *App

	redirect, render, secret string
	retry, refresh, status   int
	withSecret               bool
}

func (*downCommand) Name() string        { return "down" }
func (*downCommand) Description() string { return "Put the application into maintenance mode" }

func (d *downCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&d.redirect, "redirect", "", "The `path` that every request is redirected to")
	flags.StringVar(&d.render, "render", "", "The `view` to render in place of the error page")
	flags.IntVar(&d.retry, "retry", 0, "The `seconds` to send in the Retry-After header")
	flags.IntVar(&d.refresh, "refresh", 0, "The `seconds` after which the browser reloads the page")
	flags.StringVar(&d.secret, "secret", "", "The `secret` path that lets a visitor bypass maintenance mode")
	flags.BoolVar(&d.withSecret, "with-secret", false, "Generate a secret that lets a visitor bypass maintenance mode")
	flags.IntVar(&d.status, "status", http.StatusServiceUnavailable, "The `status` code to answer with")
}

func (d *downCommand) Run(ctx context.Context, c *console.Console) error {
	path := maintenance.Path(d.app.Config().App.StoragePath())
	if _, err := os.Stat(path); err == nil {
		c.Info("The application is already down.")

		return nil
	}

	mode := maintenance.Mode{Redirect: d.redirect, Retry: d.retry, Refresh: d.refresh, Secret: d.secret, Status: d.status}
	if d.withSecret && mode.Secret == "" {
		mode.Secret = rand.Text()
	}
	if d.render != "" {
		views := d.app.kernel.Views
		if views == nil || !views.Has(d.render) {
			return fmt.Errorf("down: there is no view named %q to render", d.render)
		}
		var html bytes.Buffer
		if err := views.Render(ctx, &html, d.render, map[string]any{"RetryAfter": d.retry}); err != nil {
			return fmt.Errorf("down: rendering %q: %w", d.render, err)
		}
		mode.Template = html.String()
	}

	if err := maintenance.Write(path, mode); err != nil {
		return err
	}

	c.Success("The application is now in maintenance mode.")
	if mode.Secret != "" {
		c.Infof("You may bypass maintenance mode at `%s`.", urls.To(ctx, "/"+mode.Secret))
	}

	return nil
}

type upCommand struct{ app *App }

func (*upCommand) Name() string        { return "up" }
func (*upCommand) Description() string { return "Bring the application out of maintenance mode" }

func (u *upCommand) Run(_ context.Context, c *console.Console) error {
	err := os.Remove(maintenance.Path(u.app.Config().App.StoragePath()))
	if errors.Is(err, os.ErrNotExist) {
		c.Info("The application is already up.")

		return nil
	}
	if err != nil {
		return err
	}

	c.Success("The application is now live.")

	return nil
}
