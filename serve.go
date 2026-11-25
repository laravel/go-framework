package laravel

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/net/netutil"

	"go.laravel.com/console"
	"go.laravel.com/crypt"
	"go.laravel.com/web"
)

// Serve answers requests at addr, such as ":8080", as the serve command
// does, for a main of your own that runs the application alongside other
// work:
//
//	app, err := laravel.New(options)
//	if err != nil {
//		log.Fatal(err)
//	}
//	defer app.Close()
//
//	if err := app.Serve(ctx, ":8080"); err != nil {
//		log.Fatal(err)
//	}
//
// It stops when ctx is done or the process is told to stop, and lets the
// requests in progress finish first, as the serve command does. Unlike
// [App.Run], it doesn't set the default logger or put the .env file's
// variables in the process's environment.
func (a *App) Serve(ctx context.Context, addr string) error {
	return a.serve(ctx, addr, console.New(nil, os.Stdout, os.Stderr))
}

// serve answers requests at addr until ctx is done or the process gets
// SIGINT or SIGTERM, and runs the application's ticks meanwhile. It then
// stops accepting connections and starting ticks, and gives the requests,
// ticks, and background work in progress the shutdown timeout to finish.
// The ticks that run on shutdown then run once more within what's left of
// it. A request still running at that deadline has its context canceled
// with [web.ErrShutdown], and a handler that fails because of it answers
// with a 503. Background work and ticks have theirs canceled the same way.
//
// An APP_KEY that is set but isn't valid stops serve before it listens,
// since every encrypted cookie would fail. A missing key doesn't, so an
// application that encrypts nothing needs none.
func (a *App) serve(ctx context.Context, addr string, c *console.Console) error {
	if _, err := a.kernel.Encrypter(); err != nil && !errors.Is(err, crypt.ErrMissingKey) {
		return err
	}

	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if maxConns := a.Config().Server.MaxConnections; maxConns > 0 {
		listener = netutil.LimitListener(listener, maxConns)
	}

	ctx, release := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer release()

	requests, cutOff := context.WithCancelCause(context.Background())
	defer cutOff(nil)

	// There is no read or write timeout for the whole request: uploads and
	// streams outlast any fixed one, and each route has its own timeout.
	server := &http.Server{
		Handler:           a,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		BaseContext:       func(net.Listener) context.Context { return requests },
		ErrorLog:          slog.NewLogLogger(a.kernel.Logger.Handler(), slog.LevelWarn),
	}

	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	ticking := a.startTicks(a.kernel.Stop)

	c.Infof("Server running at `http://%s`. Press Ctrl+C to stop.", listener.Addr())

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}

	// A second Ctrl+C ends the process at once.
	release()

	timeout := a.Config().Server.ShutdownTimeout
	c.Infof("Stopping. Waiting up to %s for the work in progress.", timeout)
	a.stop()

	deadline, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cutShort := false
	if err := server.Shutdown(deadline); err != nil {
		cutOff(web.ErrShutdown)

		// The requests cut off get a moment to receive their 503.
		moment, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		server.Shutdown(moment)
		server.Close()
		cutShort = true
	}

	select {
	case <-ticking:
	case <-deadline.Done():
	}
	if a.background.wait(deadline) == nil {
		a.runShutdownTicks()
	}
	if a.background.finish(deadline) || cutShort {
		c.Warnf("Stopped with work still in progress after %s.", timeout)
	}

	return nil
}
