package laravel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/internal/telemetry"
	"go.laravel.com/internal/values"
)

// Tick runs a function at a fixed interval inside each server process, such as
// flushing buffered metrics or view counts. Register ticks in [Options.Ticks]:
//
//	Ticks: []laravel.Tick{
//		{Name: "flush-view-counts", Every: 10 * time.Second, Run: counts.Flush, RunOnShutdown: true},
//	},
//
// Only the serve command and [App.Serve] run ticks. Other commands and tests
// do not; call laraveltest's Client.Tick to exercise a tick in tests. Because
// every server process runs every tick, use the scheduler for work that must
// run once across your fleet or at a specific time of day.
type Tick struct {
	// Name identifies the tick in logs. Every tick must have a unique name;
	// packages should prefix names with their package name.
	Name string
	// Every sets the delay between consecutive runs, measured from when the
	// previous run finishes so runs never overlap.
	Every time.Duration
	// Jitter adds or subtracts a random duration up to this amount from
	// [Tick.Every] so servers started together do not tick in lockstep. Jitter
	// must be shorter than Every.
	Jitter time.Duration
	// Immediately runs the first tick as soon as the server starts rather than
	// waiting one interval. The server begins accepting requests without
	// waiting for the first run to finish.
	Immediately bool
	// RunOnShutdown runs the tick one final time during graceful shutdown,
	// after in-flight requests and background work finish, so buffered state
	// is not lost.
	RunOnShutdown bool
	// Run executes the tick's work. Laravel reports returned errors and panics
	// the same way it reports handler failures, then schedules the next run as
	// usual. Its context is canceled if the server's shutdown timeout expires.
	Run func(ctx context.Context) error
}

// Ticks returns a copy of the application's registered ticks, with package
// ticks followed by [Options.Ticks].
func (a *App) Ticks() []Tick {
	return slices.Clone(a.ticks)
}

// checkTicks reports the ticks that can't run.
func checkTicks(ticks []Tick) error {
	var errs []error
	names := map[string]bool{}
	for _, tick := range ticks {
		problem := ""
		switch {
		case tick.Name == "":
			problem = "has no name: give it one, such as flush-view-counts"
		case names[tick.Name]:
			problem = "has the name of another tick: give each a name of its own"
		case tick.Run == nil:
			problem = "has no Run function"
		case tick.Every <= 0:
			problem = "needs an interval longer than zero in Every"
		case tick.Jitter < 0 || tick.Jitter >= tick.Every:
			problem = fmt.Sprintf("has a jitter of %s, which must be shorter than its interval of %s", tick.Jitter, tick.Every)
		}
		names[tick.Name] = true
		if problem != "" {
			errs = append(errs, fmt.Errorf("laravel: the tick %q %s", tick.Name, problem))
		}
	}

	return errors.Join(errs...)
}

// wait returns how long to wait before the next tick.
func (t Tick) wait() time.Duration {
	if t.Jitter <= 0 {
		return t.Every
	}

	return t.Every - t.Jitter + rand.N(2*t.Jitter+1)
}

// startTicks runs each tick at its interval until stop is closed. The
// channel it returns is closed once every tick has stopped, which waits
// for the ticks in progress.
func (a *App) startTicks(stop <-chan struct{}) <-chan struct{} {
	var ticking sync.WaitGroup
	for _, tick := range a.ticks {
		ticking.Go(func() {
			wait := tick.wait()
			if tick.Immediately {
				wait = 0
			}
			for {
				timer := time.NewTimer(wait)
				select {
				case <-stop:
					timer.Stop()
					return
				case <-timer.C:
				}
				<-a.startTick(tick)
				wait = tick.wait()
			}
		})
	}

	done := make(chan struct{})
	go func() {
		ticking.Wait()
		close(done)
	}()

	return done
}

// startTick runs the tick once as background work, so shutdown waits for
// it and its deadline cuts it off. The channel is closed when it's done.
func (a *App) startTick(tick Tick) <-chan struct{} {
	finished := make(chan struct{})
	ctx := values.WithEntry(a.Context(context.Background()), slog.String("tick", tick.Name))
	a.background.start(ctx, func(ctx context.Context) {
		defer close(finished)
		var span trace.Span
		if tracer := telemetry.Tracer(ctx); tracer != nil {
			ctx, span = tracer.Start(ctx, tick.Name)
		}
		err := runRecovered(ctx, tick.Run)
		var failed error
		if err != nil && !endedByShutdown(ctx, err) {
			Report(ctx, err)
			failed = err
		}
		if span != nil {
			telemetry.End(span, failed)
		}
	})

	return finished
}

// runShutdownTicks starts the ticks that run once more when the server
// stops, as background work.
func (a *App) runShutdownTicks() {
	for _, tick := range a.ticks {
		if tick.RunOnShutdown {
			a.startTick(tick)
		}
	}
}
