package middleware_test

import (
	"encoding/base64"
	"log/slog"
	"strings"
	"testing"

	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
)

var testKey = "base64:" + base64.StdEncoding.EncodeToString([]byte(strings.Repeat("\x01", 32)))

// settings returns the default configuration with an application key, in
// the testing environment.
func settings() *config.Config {
	cfg := config.Default()
	cfg.App.Key = testKey
	cfg.App.Env = config.Testing

	return cfg
}

// serve returns a client for the routes that register adds, in an
// application configured by cfg. The global middleware runs before routing.
func serve(t *testing.T, cfg *config.Config, register func(route *routing.Router), global ...web.Middleware) *webtest.Client {
	t.Helper()

	router := routing.New()
	register(router)
	handler, err := router.Handler()
	if err != nil {
		t.Fatal(err)
	}

	return webtest.New(t, &web.Kernel{
		Config:  cfg,
		Handler: handler.Through(global...),
		Routes:  router.Lookup,
		Logger:  slog.New(slog.DiscardHandler),
	})
}

func text(body string) web.Handler {
	return func(*web.Request) *web.Response {
		return web.Text(body)
	}
}
