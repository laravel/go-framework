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

	"go.laravel.com/internal/values"
)

// A Tick runs a function at an interval inside each server process, such as
// flushing view counts that requests buffer in memory. List ticks in
// [Options.Ticks]:
//
//	Ticks: []laravel.Tick{
//		{Name: "flush-view-counts", Every: 10 * time.Second, Run: counts.Flush, RunOnShutdown: true},
//	},
//
// Only the serve command runs ticks. Other commands and tests don't, so a
// test runs a tick with laraveltest's Client.Tick. Every server process
// runs every tick: for work that should run once across your servers, or at
// a time of day, use the scheduler.
type Tick struct {
	// Name names the tick in its log lines. Each tick needs a name of its
	// own, so a package should start its ticks' names with its own name.
	Name string
	// Every is how long to wait between ticks, counted from when the
	// previous one finishes, so ticks never overlap.
	Every time.Duration
	// Jitter waits up to this much longer or shorter than Every, at random,
	// so servers started together don't all tick at once. It must be
	// shorter than Every.
	Jitter time.Duration
	// Immediately runs the first tick as soon as the server starts, rather
	// than one interval later. The server takes requests without waiting
	// for it.
	Immediately bool
	// RunOnShutdown runs the tick once more when the server stops, after
	// the requests and background work in progress finish, so what they
	// buffered isn't lost.
	RunOnShutdown bool
	// Run is the tick's work. Its error, or a panic in it, is reported as a
	// handler's is, and the next tick runs as usual. Its context ends when
	// the server's shutdown deadline passes.
	Run func(ctx context.Context) error
}

// Ticks returns the application's ticks: its packages' ticks, then those
// of [Options.Ticks].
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
		if err := runRecovered(ctx, tick.Run); err != nil && !endedByShutdown(ctx, err) {
			Report(ctx, err)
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
