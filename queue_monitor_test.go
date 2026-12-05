package laravel_test

import (
	"context"
	"errors"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/eventtest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/queue"
)

type fakeMonitorDriver struct {
	sizes map[string]queue.Sizes
	err   error
}

func (f *fakeMonitorDriver) Push(context.Context, string, []byte, time.Duration) error { return nil }
func (f *fakeMonitorDriver) Reserve(context.Context, []string) (queue.Reserved, error) {
	return nil, nil
}
func (f *fakeMonitorDriver) Clear(context.Context, string) (int64, error) { return 0, nil }

func (f *fakeMonitorDriver) Sizes(ctx context.Context, name string) (queue.Sizes, error) {
	if err := ctx.Err(); err != nil {
		return queue.Sizes{}, err
	}
	if f.err != nil {
		return queue.Sizes{}, f.err
	}
	return f.sizes[name], nil
}

func monitorTestClient(t *testing.T, custom map[string]queue.Connection, defaultConn string) *laraveltest.Client {
	t.Helper()

	cfg := laraveltest.Config()
	cfg.App.Env = config.Production
	cfg.Database.URL = "sqlite::memory:"
	cfg.Queue.Default = defaultConn

	return laraveltest.New(t, laravel.Options{
		Config:           cfg,
		Drivers:          []db.Driver{sqlite.Driver},
		Jobs:             []any{typedSliceJob{}},
		Migrations:       []db.Migration{{Name: "2026_11_27_000001_queue", Run: queue.CreateTables}},
		QueueConnections: custom,
	}, laraveltest.RefreshDatabase)
}

func TestQueueMonitorThresholdsAndEvents(t *testing.T) {
	tests := []struct {
		name       string
		args       string
		sizes      map[string]queue.Sizes
		wantStatus string
		wantBusy   []queue.QueueBusy
	}{
		{
			name:       "empty queue below default threshold",
			args:       "queue:monitor default",
			sizes:      map[string]queue.Sizes{"default": {}},
			wantStatus: "OK",
		},
		{
			name:       "queue below threshold",
			args:       "queue:monitor default --max=10",
			sizes:      map[string]queue.Sizes{"default": {Pending: 4, Delayed: 3, Reserved: 2}},
			wantStatus: "OK",
		},
		{
			name:       "queue equal to threshold",
			args:       "queue:monitor default --max=10",
			sizes:      map[string]queue.Sizes{"default": {Pending: 5, Delayed: 3, Reserved: 2}},
			wantStatus: "BUSY",
			wantBusy:   []queue.QueueBusy{{Connection: "primary", Queue: "default", Size: 10, Max: 10}},
		},
		{
			name:       "queue above threshold",
			args:       "queue:monitor default --max=5",
			sizes:      map[string]queue.Sizes{"default": {Pending: 4, Delayed: 2, Reserved: 1}},
			wantStatus: "BUSY",
			wantBusy:   []queue.QueueBusy{{Connection: "primary", Queue: "default", Size: 7, Max: 5}},
		},
		{
			name:       "zero threshold triggers busy on empty queue",
			args:       "queue:monitor default --max=0",
			sizes:      map[string]queue.Sizes{"default": {}},
			wantStatus: "BUSY",
			wantBusy:   []queue.QueueBusy{{Connection: "primary", Queue: "default", Size: 0, Max: 0}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			driver := &fakeMonitorDriver{sizes: tt.sizes}
			client := monitorTestClient(t, map[string]queue.Connection{
				"primary": {Driver: driver, Queue: "default"},
			}, "primary")
			events := eventtest.New(client)

			res := client.Command(tt.args).AssertSuccessful()
			res.AssertOutputContains("primary").AssertOutputContains("default").AssertOutputContains(tt.wantStatus)

			if len(tt.wantBusy) == 0 {
				events.AssertNotDispatched[queue.QueueBusy]()
			} else {
				events.AssertDispatchedTimes[queue.QueueBusy](len(tt.wantBusy))
				for _, want := range tt.wantBusy {
					events.AssertDispatched(func(e queue.QueueBusy) bool { return e == want })
				}
			}
		})
	}
}

func TestQueueMonitorMultipleQueuesAndConnections(t *testing.T) {
	primary := &fakeMonitorDriver{sizes: map[string]queue.Sizes{
		"default": {Pending: 2, Delayed: 1, Reserved: 0},
		"emails":  {Pending: 12, Delayed: 3, Reserved: 1},
	}}
	secondary := &fakeMonitorDriver{sizes: map[string]queue.Sizes{
		"billing": {Pending: 10, Delayed: 0, Reserved: 0},
	}}

	client := monitorTestClient(t, map[string]queue.Connection{
		"primary":   {Driver: primary, Queue: "default"},
		"secondary": {Driver: secondary, Queue: "billing"},
	}, "primary")
	events := eventtest.New(client)

	res := client.Command("queue:monitor primary:,primary:emails,secondary:billing --max=10").AssertSuccessful()
	res.AssertOutputContains("primary").
		AssertOutputContains("default").
		AssertOutputContains("emails").
		AssertOutputContains("secondary").
		AssertOutputContains("billing").
		AssertOutputContains("OK").
		AssertOutputContains("BUSY")

	wantBusy := []queue.QueueBusy{
		{Connection: "primary", Queue: "emails", Size: 16, Max: 10},
		{Connection: "secondary", Queue: "billing", Size: 10, Max: 10},
	}
	events.AssertDispatchedTimes[queue.QueueBusy](len(wantBusy))
	for _, want := range wantBusy {
		events.AssertDispatched(func(e queue.QueueBusy) bool { return e == want })
	}
}

func TestQueueMonitorWithDatabaseDriver(t *testing.T) {
	client := monitorTestClient(t, nil, "database")
	ctx := client.Context()

	if _, err := queue.Dispatch(ctx, typedSliceJob{Item: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := queue.Delay(time.Hour).Dispatch(ctx, typedSliceJob{Item: 2}); err != nil {
		t.Fatal(err)
	}

	events := eventtest.New(client)
	res := client.Command("queue:monitor database:default --max=2").AssertSuccessful()
	res.AssertOutputContains("database").AssertOutputContains("default").AssertOutputContains("BUSY")

	want := queue.QueueBusy{Connection: "database", Queue: "default", Size: 2, Max: 2}
	events.AssertDispatchedTimes[queue.QueueBusy](1)
	events.AssertDispatched(func(e queue.QueueBusy) bool { return e == want })
}

func TestQueueMonitorValidationAndFailureCases(t *testing.T) {
	driverErr := errors.New("redis connection refused")

	t.Run("usage errors", func(t *testing.T) {
		client := monitorTestClient(t, nil, "database")

		client.Command("queue:monitor").AssertExitCode(2)
		client.Command("queue:monitor default --max=-1").AssertExitCode(2)
		client.Command("queue:monitor :default").AssertExitCode(2)
		client.Command("queue:monitor database:default,").AssertExitCode(2)
	})

	t.Run("undefined connection", func(t *testing.T) {
		client := monitorTestClient(t, nil, "database")
		client.Command("queue:monitor missing:default").AssertFailed().
			AssertErrorOutputContains("queue connection `missing` isn't defined")
	})

	t.Run("unsupported driver", func(t *testing.T) {
		client := monitorTestClient(t, nil, "sync")
		res := client.Command("queue:monitor sync:default").AssertExitCode(1)
		res.AssertOutputContains("UNSUPPORTED").
			AssertOutputContains("-").
			AssertErrorOutputContains("does not support size monitoring")
	})

	t.Run("backend error", func(t *testing.T) {
		client := monitorTestClient(t, map[string]queue.Connection{
			"broken": {Driver: &fakeMonitorDriver{err: driverErr}, Queue: "default"},
		}, "broken")

		res := client.Command("queue:monitor broken:default").AssertExitCode(1)
		res.AssertOutputContains("ERROR").
			AssertOutputContains("-").
			AssertErrorOutputContains("redis connection refused")
	})

	t.Run("cancelled context", func(t *testing.T) {
		cfg := laraveltest.Config()
		cfg.App.Env = config.Production
		cfg.Queue.Default = "primary"
		app, err := laravel.New(laravel.Options{
			Config: cfg,
			QueueConnections: map[string]queue.Connection{
				"primary": {Driver: &fakeMonitorDriver{sizes: map[string]queue.Sizes{}}, Queue: "default"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer app.Close()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		err = app.Call(ctx, console.New(nil, nil, nil), "queue:monitor", "default")
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Call with canceled context returned %v, want context.Canceled", err)
		}
	})
}

func TestQueueMonitorDiscoveryAndHelp(t *testing.T) {
	client := monitorTestClient(t, nil, "database")

	client.Command("list").AssertSuccessful().AssertOutputContains("queue:monitor")
	client.Command("help queue:monitor").AssertSuccessful().
		AssertOutputContains("Monitor the size of the specified queues").
		AssertOutputContains("--max")
}
