package laravel_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/event"
	"go.laravel.com/laraveltest"
	"go.laravel.com/queue"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// tally is a test application's own services, which record what reached
// them, and as whom.
type tally struct {
	mu   sync.Mutex
	seen []string
}

func (s *tally) record(what string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, what)
}

func (s *tally) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.seen)
}

// tallyFrom is the application's services.From.
func tallyFrom(ctx context.Context) *tally {
	return laravel.ServicesOf[*tally](ctx)
}

// teller is the user type that the tally application logs in.
type teller struct {
	ID   int64
	Name string
}

// as names the user that ctx logs in, or "nobody".
func as(ctx context.Context) string {
	if auth.ID(ctx) == "" {
		return "nobody"
	}

	return auth.User[teller](ctx).Name
}

type tallyJob struct{}

func (tallyJob) Handle(ctx context.Context) error {
	tallyFrom(ctx).record("job as " + as(ctx))

	return nil
}

type tallied struct{}

type tallyCommand struct{}

func (tallyCommand) Name() string        { return "tally:record" }
func (tallyCommand) Description() string { return "Record the command in the tally" }

func (tallyCommand) Run(ctx context.Context, _ *console.Console) error {
	tallyFrom(ctx).record("command as " + as(ctx))

	return nil
}

// tallyOptions builds an application with services s, whose POST
// /api/tally records the handler, then dispatches an event and a job on
// the sync connection.
func tallyOptions(s *tally) laravel.Options {
	return laravel.Options{
		Config:   laraveltest.Config(),
		Jobs:     []any{tallyJob{}},
		Services: func(*config.Env, *laravel.App) any { return s },
		Listeners: []laravel.Listener{laravel.Listen(func(ctx context.Context, _ tallied) error {
			tallyFrom(ctx).record("listener as " + as(ctx))

			return nil
		})},
		Commands: []laravel.Command{tallyCommand{}},
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Post("/tally", func(r *web.Request) *web.Response {
				tallyFrom(r).record("handler as " + as(r))
				if err := event.Dispatch(r, tallied{}); err != nil {
					return web.Fail(err)
				}
				if _, err := queue.Dispatch(r, tallyJob{}); err != nil {
					return web.Fail(err)
				}

				return web.NoContent()
			})
		}},
	}
}

func TestJobsListenersAndCommandsReachTheServicesAndUserThroughTheirContext(t *testing.T) {
	s := &tally{}
	client := laraveltest.New(t, tallyOptions(s))
	taylor := &teller{ID: 7, Name: "Taylor"}

	client.ActingAs(taylor).PostJSON("/api/tally", nil).AssertNoContent()
	client.Command("tally:record").AssertSuccessful()
	client.Attempt(tallyJob{}).AssertSucceeded()
	if err := (tallyJob{}).Handle(client.ActingAs(taylor).Context()); err != nil {
		t.Fatal(err)
	}

	want := []string{
		"handler as Taylor",
		"listener as Taylor",
		// A job doesn't carry the dispatcher's user, even on the sync
		// connection.
		"job as nobody",
		"command as nobody",
		"job as nobody",
		"job as Taylor",
	}
	if got := s.recorded(); !slices.Equal(got, want) {
		t.Errorf("the services recorded %q, want %q", got, want)
	}
}

func TestParallelClientsReachTheirOwnServices(t *testing.T) {
	for _, name := range []string{"Bookings", "Invoices"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := &tally{}
			client := laraveltest.New(t, tallyOptions(s))

			for range 20 {
				client.PostJSON("/api/tally", nil).AssertNoContent()
			}
			client.Command("tally:record").AssertSuccessful()

			if got := tallyFrom(client.Context()); got != s {
				t.Error("client.Context() reached another application's services")
			}
			if got := len(s.recorded()); got != 61 {
				t.Errorf("the services recorded %d calls, want the 61 that this client made", got)
			}
		})
	}
}

type overrideService struct{ name string }

func TestApplicationServicesOverridePackageServices(t *testing.T) {
	pkg := registerFunc(func(app *laravel.Registrar) {
		app.Services(&overrideService{name: "package"})
	})
	client := laraveltest.New(t, laravel.Options{
		Config:   laraveltest.Config(),
		Packages: []laravel.Package{pkg},
		Register: func(app *laravel.Registrar) error {
			app.Services(&overrideService{name: "application"})

			return nil
		},
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Get("/service", func(r *web.Request) *web.Response {
				return web.Text(laravel.ServicesOf[*overrideService](r).name)
			})
		}},
	})

	client.Get("/api/service").AssertOK().AssertSee("application")
}

func TestApplicationServicesRejectDuplicates(t *testing.T) {
	_, err := laravel.New(laravel.Options{
		Config: laraveltest.Config(),
		Register: func(app *laravel.Registrar) error {
			app.Services(&overrideService{name: "one"})
			app.Services(&overrideService{name: "two"})

			return nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "registers *laravel_test.overrideService in Services more than once") {
		t.Errorf("New returned %v, want an error about the duplicate service", err)
	}
}

type pointerService struct{ Name string }

func newPointerService(*config.Env, *laravel.App) *pointerService {
	return &pointerService{Name: "pointer"}
}

type valueService struct{ Name string }

func newValueService(*config.Env, *laravel.App) valueService {
	return valueService{Name: "value"}
}

func TestBuildServicesStoresPointersAndValues(t *testing.T) {
	for _, test := range []struct {
		name     string
		services func(*config.Env, *laravel.App) any
		of       func(context.Context) string
		want     string
	}{
		{
			name:     "pointer",
			services: laravel.BuildServices(newPointerService),
			of:       func(ctx context.Context) string { return laravel.ServicesOf[*pointerService](ctx).Name },
			want:     "pointer",
		},
		{
			name:     "value",
			services: laravel.BuildServices(newValueService),
			of:       func(ctx context.Context) string { return laravel.ServicesOf[*valueService](ctx).Name },
			want:     "value",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := laraveltest.New(t, laravel.Options{
				Config:   laraveltest.Config(),
				Services: test.services,
				Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
					route.Get("/service", func(r *web.Request) *web.Response {
						return web.Text(test.of(r))
					})
				}},
			})

			client.Get("/api/service").AssertOK().AssertSee(test.want)
		})
	}
}

func TestOptionsServicesMustReturnAValue(t *testing.T) {
	for _, test := range []struct {
		name     string
		services func(*config.Env, *laravel.App) any
	}{
		{"nil", func(*config.Env, *laravel.App) any { return nil }},
		{"typed nil", func(*config.Env, *laravel.App) any {
			var service *overrideService
			return service
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := laravel.New(laravel.Options{Config: laraveltest.Config(), Services: test.services})
			if err == nil || !strings.Contains(err.Error(), "Options.Services returned nil") {
				t.Errorf("New returned %v, want an error about Options.Services", err)
			}
		})
	}
}

func TestServicesOfAContextWithoutTheApplicationPanicsWithTheFix(t *testing.T) {
	defer func() {
		message, _ := recover().(string)
		if want := "laravel.ServicesOf needs the application's context"; !strings.HasPrefix(message, want) {
			t.Errorf("the panic was %q, want one that starts %q", message, want)
		}
	}()

	tallyFrom(t.Context())
}
