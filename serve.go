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

// Serve starts an HTTP server on addr (such as ":8080") and runs the
// application's [Tick] tasks. Use this in a custom main function when you run
// the application alongside other services:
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
// Serve stops accepting connections when ctx is canceled or the process
// receives SIGINT or SIGTERM, then waits up to SERVER_SHUTDOWN_TIMEOUT for
// in-flight requests, background work, and shutdown ticks to finish. It
// returns an error before listening if APP_KEY is set to an invalid value or
// if binding addr fails. Unlike [App.Run], Serve does not set the default
// logger or export .env variables into the process environment.
//
// To listen on a Unix domain socket instead of a TCP address, use
// [App.ServeUnix].
func (a *App) Serve(ctx context.Context, addr string) error {
	return a.serve(ctx, listenTCP(addr), console.New(nil, os.Stdout, os.Stderr))
}

// ServeUnix serves the application on the Unix domain socket at path, as
// [App.Serve] does on a TCP address. A web server such as nginx on the same
// machine forwards requests to the socket.
//
// A socket left behind by a server that stopped without removing it, such as
// after a crash, is replaced, and the server removes its socket when it stops
// listening, unless a newer server has already replaced it. ServeUnix returns
// an error before listening if another server is listening on the socket or
// something other than a socket is at path. [config.Server.SocketMode] sets
// the socket's permissions.
//
// Requests see their peer as 127.0.0.1, since only processes on the same
// machine can connect, so trusting 127.0.0.1 in [Middleware.Proxies] trusts
// the web server's forwarded headers. Unix domain sockets are available on
// Unix-like systems only.
func (a *App) ServeUnix(ctx context.Context, path string) error {
	return a.serve(ctx, a.listenUnix(path), console.New(nil, os.Stdout, os.Stderr))
}

// A listen opens the listener the server accepts connections from.
type listen func() (net.Listener, error)

// listenTCP listens on the TCP address addr.
func listenTCP(addr string) listen {
	return func() (net.Listener, error) { return net.Listen("tcp", addr) }
}

// listenUnix listens on the Unix domain socket at path, with the configured
// permissions.
func (a *App) listenUnix(path string) listen {
	return func() (net.Listener, error) { return listenUnix(path, a.Config().Server.SocketMode) }
}

// location is where listener answers, as the console shows it.
func location(listener net.Listener) string {
	if addr, ok := listener.Addr().(*net.UnixAddr); ok {
		return "unix:" + addr.Name
	}

	return "http://" + listener.Addr().String()
}

// serve answers requests on the listener that listen opens until ctx is done
// or the process gets SIGINT or SIGTERM, and runs the application's ticks
// meanwhile. It then stops accepting connections and starting ticks, and
// gives the requests, ticks, and background work in progress the shutdown
// timeout to finish. The ticks that run on shutdown then run once more within what's left of
// it. A request still running at that deadline has its context canceled
// with [web.ErrShutdown], and a handler that fails because of it answers
// with a 503. Background work and ticks have theirs canceled the same way.
//
// An APP_KEY that is set but isn't valid stops serve before it listens,
// since every encrypted cookie would fail. A missing key doesn't, so an
// application that encrypts nothing needs none.
func (a *App) serve(ctx context.Context, listen listen, c *console.Console) error {
	if _, err := a.encrypter(); err != nil && !errors.Is(err, crypt.ErrMissingKey) {
		return err
	}

	listener, err := listen()
	if err != nil {
		return err
	}
	// The server closes the listener when it stops serving. Closing it here
	// too removes a Unix socket on a return that never got that far.
	defer listener.Close()
	if maxConns := a.Config().Server.MaxConnections; maxConns > 0 {
		listener = netutil.LimitListener(listener, maxConns)
	}

	ctx, release := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer release()

	host := Host{Kind: HostServer}
	requests, cutOff := context.WithCancelCause(withHost(context.Background(), host))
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
	ticking := a.startTicks(a.kernel.Stop, host)

	c.Infof("Server running at `%s`. Press Ctrl+C to stop.", location(listener))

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
		a.runShutdownTicks(host)
	}
	if a.background.finish(deadline) || cutShort {
		c.Warnf("Stopped with work still in progress after %s.", timeout)
	}

	return nil
}
