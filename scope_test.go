package laravel_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/event"
	"go.laravel.com/laraveltest"
	"go.laravel.com/queue"
	"go.laravel.com/routing"
	"go.laravel.com/schedule"
	"go.laravel.com/web"
)

// scopes records which application each entry point's context carried.
type scopes struct {
	mu   sync.Mutex
	seen map[string]string
}

func (s *scopes) record(ctx context.Context, entry string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen[entry] = config.From(ctx).App.Name
}

var recorded = map[string]*scopes{}

type scopedJob struct{ Key string }

func (j scopedJob) Handle(ctx context.Context) error {
	recorded[j.Key].record(ctx, "job")

	return nil
}

type scopedEvent struct{}

type scopedCommand struct{ s *scopes }

func (scopedCommand) Name() string        { return "scope:check" }
func (scopedCommand) Description() string { return "Record the command's application" }

func (c scopedCommand) Run(ctx context.Context, _ *console.Console) error {
	c.s.record(ctx, "command")

	return nil
}

func TestEveryEntryPointCarriesTheApplication(t *testing.T) {
	s := &scopes{seen: map[string]string{}}
	recorded[t.Name()] = s

	dir := t.TempDir()
	cfg := laraveltest.Config()
	cfg.App.Name = "Scoped"
	cfg.App.BasePath = dir
	cfg.Database.URL = "sqlite:" + filepath.Join(dir, "database.sqlite")
	options := laravel.Options{
		Config:  cfg,
		Drivers: []db.Driver{sqlite.Driver},
		Jobs:    []any{scopedJob{}},
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Post("/orders", func(r *web.Request) *web.Response {
				s.record(r, "handler")
				r.AfterResponse(func() { s.record(r, "after response") })
				r.Background(func(ctx context.Context) error {
					s.record(ctx, "background")

					return nil
				})
				if err := event.Dispatch(r, scopedEvent{}); err != nil {
					return web.Fail(err)
				}
				if _, err := queue.Dispatch(r, scopedJob{Key: t.Name()}); err != nil {
					return web.Fail(err)
				}

				return web.NoContent()
			})
		}},
		Listeners: []laravel.Listener{laravel.Listen(func(ctx context.Context, _ scopedEvent) error {
			s.record(ctx, "listener")

			return nil
		})},
		Commands: []laravel.Command{scopedCommand{s}},
		Seeders: []laravel.Seeder{{Name: "scoped", Run: func(ctx context.Context) error {
			s.record(ctx, "seeder")

			return nil
		}}},
		Schedule: func(ctx context.Context, sch *schedule.Schedule) {
			s.record(ctx, "schedule")
			sch.Call("scope-check", func(ctx context.Context) error {
				s.record(ctx, "scheduled task")

				return nil
			}).EveryMinute()
		},
	}
	client := laraveltest.New(t, options)

	client.PostJSON("/api/orders", nil).AssertNoContent()
	client.Command("scope:check").AssertSuccessful()
	client.Command("schedule:run").AssertSuccessful()
	client.Command("db:seed --force").AssertSuccessful()
	client.Attempt(scopedJob{Key: t.Name()}).AssertSucceeded()
	s.record(client.Context(), "client")

	want := []string{"after response", "background", "client", "command", "handler", "job", "listener", "schedule", "scheduled task", "seeder"}
	if got := slices.Sorted(func(yield func(string) bool) {
		for entry, name := range s.seen {
			if name == "Scoped" && !yield(entry) {
				return
			}
		}
	}); !slices.Equal(got, want) {
		t.Errorf("the entry points that carried the application were %v, want %v", got, want)
	}
}

func TestParallelClientsReachTheirOwnApplication(t *testing.T) {
	for _, name := range []string{"Bookings", "Invoices"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg := laraveltest.Config()
			cfg.App.Name = name
			options := laravel.Options{Config: cfg, Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
				route.Get("/name", func(r *web.Request) *web.Response {
					return web.Text(config.From(r).App.Name)
				})
			}}}
			client := laraveltest.New(t, options)

			for range 20 {
				client.Get("/api/name").AssertOK().AssertSee(name)
			}
			if got := config.From(client.Context()).App.Name; got != name {
				t.Errorf("client.Context() carried %q, want %q", got, name)
			}
		})
	}
}

func TestAContextWithoutTheApplicationPanicsWithTheFix(t *testing.T) {
	defer func() {
		message, _ := recover().(string)
		if !strings.Contains(message, "config.From needs the application's context") || !strings.Contains(message, "client.Context()") {
			t.Errorf("the panic was %q, want one that names config.From and the fix", message)
		}
	}()

	config.From(t.Context())
}
