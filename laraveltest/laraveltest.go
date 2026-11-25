// Package laraveltest builds an application for tests.
//
// [New] returns a client for the application that the given options
// describe, with a configuration made for tests in place of the
// environment and .env:
//
//	func TestWelcome(t *testing.T) {
//		client := laraveltest.New(t, bootstrap.Options())
//
//		client.Get("/").AssertOK().AssertSee("Laravel")
//	}
package laraveltest

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/crypt"
	"go.laravel.com/factory"
	"go.laravel.com/internal/fake"
	"go.laravel.com/lottery"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
)

// An Option changes the application that [New] builds, such as
// [RefreshDatabase] or [FakeDisk]:
//
//	client := laraveltest.New(t, bootstrap.Options(), laraveltest.RefreshDatabase, laraveltest.FakeDisk("public"))
//
// Fakes of the application's services, such as a queuetest.Fake or a
// feature.Fake, aren't options: install them on the client New returns.
type Option interface {
	// Install changes the options that New builds the application from.
	Install(t testing.TB, options *laravel.Options)
}

// OptionFunc adapts a function to an [Option].
type OptionFunc func(t testing.TB, options *laravel.Options)

// Install calls f.
func (f OptionFunc) Install(t testing.TB, options *laravel.Options) {
	f(t, options)
}

// New returns a client that sends requests to the application that options
// describe. Each call builds a new application, so tests share no sessions
// or other state.
//
// Unless options sets them, the application uses [Config], gives its
// packages an empty environment, and logs to the test, so a failing test
// shows the errors its requests reported. Each of
// with, such as [RefreshDatabase], then changes the options.
//
// Each request returns once the background work it started has finished,
// so a test may assert on what the work did.
func New(t testing.TB, options laravel.Options, with ...Option) *Client {
	t.Helper()

	if options.Config == nil {
		options.Config = Config()
	}
	if options.Logger == nil {
		options.Logger = slog.New(web.LogHandler(slog.NewTextHandler(t.Output(), nil)))
	}
	if options.Env == nil {
		options.Env = config.NewEnv(nil)
	}
	seeds := seedingOf(t, options, with)
	seededOnce, refreshed := false, false
	for _, option := range with {
		if _, ok := option.(refreshDatabase); ok {
			// tests.New may pass RefreshDatabase for every test, and a test
			// may pass it again.
			if !refreshed {
				seededOnce, refreshed = refresh(t, &options, seeds), true
			}
			continue
		}
		option.Install(t, &options)
	}
	var sessions sessionMiddleware
	options.Middleware = sessions.capture(options.Middleware)
	reported := &reports{}
	options.Errors.Report = reported.around(options.Errors.Report)

	app, err := laravel.New(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })

	client := &Client{Client: webtest.New(t, waitingHandler{t, app}), t: t, cfg: app.Config(), sessions: sessions, app: app, reported: reported, faker: fakerFor(t, app)}
	if seeds != nil && seeds.once != nil && !seededOnce {
		client.Seed(seeds.once.names...)
	}

	return client
}

// A Client sends requests to an application under test, as a
// [webtest.Client] does, runs its commands, and checks what the application
// wrote to its database.
type Client struct {
	*webtest.Client

	t        testing.TB
	cfg      *config.Config
	sessions sessionMiddleware
	app      *laravel.App
	reported *reports
	faker    *factory.Faker
	// contexts change Context's context as they change each request's,
	// such as to log in the user that ActingAs names.
	contexts []func(ctx context.Context) context.Context
}

// Context returns the test's context, carrying the application under test,
// for code that the test calls itself, such as a job's Handle or a
// function of your own:
//
//	posts, err := digest.PopularPosts(client.Context(), user)
//
// Its queries run in the client's transaction under [RefreshDatabase], and
// its factories use the test's [Client.Faker]. A client from ActingAs gives
// a context in which its user is logged in, for code that reads the user
// with auth.User. It ends when the test does.
func (c *Client) Context() context.Context {
	ctx := fake.WithTest(factory.WithFaker(c.app.Context(c.t.Context()), c.Faker()), c.t)
	for _, change := range c.contexts {
		ctx = change(ctx)
	}

	return ctx
}

// waitingHandler waits for the background work a request starts before it
// returns, so a test's assertions see what the work did.
type waitingHandler struct {
	t   testing.TB
	app *laravel.App
}

func (h waitingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.app.ServeHTTP(w, r)

	timeout := h.app.Config().Server.ShutdownTimeout
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), timeout)
	defer cancel()
	if err := h.app.WaitBackground(ctx); err != nil {
		h.t.Errorf("the request's background work was still running after %s", timeout)
	}
}

// Env gives the application's own services and its packages these
// environment variables, in place of an empty environment, to test their
// settings:
//
//	client := laraveltest.New(t, options, laraveltest.Env(map[string]string{"SLACK_WEBHOOK_URL": "https://hooks.slack.com/services/T0/B0/x"}))
//
// Laravel's own settings still come from options.Config.
func Env(vars map[string]string) Option {
	return OptionFunc(func(t testing.TB, options *laravel.Options) {
		options.Env = config.NewEnv(vars)
	})
}

// Queue makes the queue connection named name the default, in place of
// sync, so jobs wait in a real queue until the test runs a worker:
//
//	client := laraveltest.New(t, bootstrap.Options(), laraveltest.RefreshDatabase, laraveltest.Queue("database"))
//
// The test fails when config.Queue.Connections has no such connection.
func Queue(name string) Option {
	return OptionFunc(func(t testing.TB, options *laravel.Options) {
		t.Helper()

		if _, ok := options.Config.Queue.Connections[name]; !ok {
			t.Fatalf("laraveltest: there's no queue connection named %s in config.Queue.Connections", name)
		}
		cfg := *options.Config
		cfg.Queue.Default = name
		options.Config = &cfg
	})
}

// Lottery decides the application's lottery draws in place of chance,
// including the draw that cleans up expired sessions:
//
//	client := laraveltest.New(t, bootstrap.Options(), laraveltest.Lottery(lottery.AlwaysWin))
//
// Each test's application has its own results, so tests that run in
// parallel don't decide each other's draws.
func Lottery(results lottery.Results) Option {
	return OptionFunc(func(t testing.TB, options *laravel.Options) {
		options.Lottery = results
	})
}

// Config returns the configuration of an application under test. It
// ignores the process's environment and .env, so a test behaves the same
// on every machine: the environment is testing, debug mode is on, the key
// is a new one, sessions and feature values are kept in memory, and
// passwords are hashed with bcrypt's fewest rounds, so tests that hash them
// stay fast.
//
// Change the result to test another setting:
//
//	options := bootstrap.Options()
//	options.Config = laraveltest.Config()
//	options.Config.App.Name = "Bookings"
//
//	client := laraveltest.New(t, options)
func Config() *config.Config {
	return config.FromEnv(config.NewEnv(map[string]string{
		"APP_ENV":        string(config.Testing),
		"APP_DEBUG":      "true",
		"APP_KEY":        crypt.GenerateKey(crypt.AES256CBC),
		"SESSION_DRIVER": "memory",
		"FEATURE_STORE":  "memory",
		"BCRYPT_ROUNDS":  "4",
	}))
}
