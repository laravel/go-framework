package laravel

import (
	"context"
	"errors"
	"runtime/debug"
	"sync"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/internal/scope"
	"go.laravel.com/web"
)

// Background runs work in a goroutine of its own and returns at once, for
// work that nobody needs to wait for, such as telling a webhook that a
// command finished. ctx is the context of the code that starts the work,
// such as the one a command or a job received. Handlers use
// [web.Request.Background]:
//
//	laravel.Background(ctx, func(ctx context.Context) error {
//		return webhooks.PostPublished(ctx, post.ID)
//	})
//
// In a transaction, the work starts once the outermost transaction
// commits, so it reads what the transaction wrote, and a rollback discards
// it. The work's context keeps ctx's values, but not its cancellation or
// its transaction, so the work carries on after the code that started it
// returns. The application logs the work's error, and recovers and logs a
// panic.
//
// The serve command waits for background work when it stops, and every
// command waits for it once it returns, both up to SERVER_SHUTDOWN_TIMEOUT.
// Work still running at that deadline has its context canceled with
// [web.ErrShutdown]. Background work isn't a queue: nothing retries it, and
// a crash loses it. Background panics when ctx doesn't carry the
// application, such as context.Background().
func Background(ctx context.Context, work func(ctx context.Context) error) {
	scope.Get[interface {
		Background(ctx context.Context, work func(ctx context.Context) error)
	}](ctx, "laravel.Background").Background(ctx, work)
}

// WaitBackground waits until no background work is running, or until ctx
// ends, and returns ctx's error then. The serve command and every command
// already wait, so only a main of your own that starts background work
// outside them needs it. laraveltest waits after each request.
func (a *App) WaitBackground(ctx context.Context) error {
	return a.background.wait(ctx)
}

// runRecovered runs work, and returns a panic in it as a [web.PanicError].
func runRecovered(ctx context.Context, work func(ctx context.Context) error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = &web.PanicError{Value: recovered, Stack: debug.Stack()}
		}
	}()

	return work(ctx)
}

// endedByShutdown reports whether err is the shutdown deadline ending ctx, which
// isn't the work's fault.
func endedByShutdown(ctx context.Context, err error) bool {
	return ctx.Err() != nil && errors.Is(context.Cause(ctx), web.ErrShutdown) && (errors.Is(err, ctx.Err()) || errors.Is(err, web.ErrShutdown))
}

// A group tracks the application's background work, so shutdown can wait
// for it and cut it off at the deadline. The zero group is ready to use.
type group struct {
	mu      sync.Mutex
	running int
	// idle is closed when the last running work returns.
	idle chan struct{}
	// ended ends when the group is cut off, which ends the context of the
	// work still running, and of work started afterward.
	ended  context.Context
	cutOff context.CancelCauseFunc
}

// start runs work in a goroutine with a context that keeps parent's values,
// except its transaction, but ends only when the group is cut off.
func (g *group) start(parent context.Context, work func(ctx context.Context)) {
	g.mu.Lock()
	if g.running == 0 {
		g.idle = make(chan struct{})
	}
	g.running++
	ended := g.endedLocked()
	g.mu.Unlock()

	// The work outlives the caller, so it runs outside the caller's
	// transaction.
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(db.Outside(parent)))
	stop := context.AfterFunc(ended, func() { cancel(context.Cause(ended)) })

	go func() {
		defer g.done()
		defer cancel(nil)
		defer stop()
		work(ctx)
	}()
}

func (g *group) done() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.running--
	if g.running == 0 {
		close(g.idle)
	}
}

func (g *group) endedLocked() context.Context {
	if g.ended == nil {
		g.ended, g.cutOff = context.WithCancelCause(context.Background())
	}

	return g.ended
}

// wait waits until no work is running, or until ctx ends.
func (g *group) wait(ctx context.Context) error {
	for {
		g.mu.Lock()
		idle, running := g.idle, g.running
		g.mu.Unlock()
		if running == 0 {
			return nil
		}

		select {
		case <-idle:
			// Work that just finished may have started more.
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// finish waits for the running work until ctx ends. Then it cuts the work
// off with [web.ErrShutdown] and gives it a second to return. It reports
// whether work was still running when ctx ended.
func (g *group) finish(ctx context.Context) bool {
	if g.wait(ctx) == nil {
		return false
	}

	g.mu.Lock()
	g.endedLocked()
	g.cutOff(web.ErrShutdown)
	g.mu.Unlock()

	moment, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	g.wait(moment)

	return true
}

// waitForBackground waits for the background work of a command that has
// returned, up to the shutdown timeout, and warns about work it cut off.
func (a *App) waitForBackground(ctx context.Context, warn func(format string, args ...any)) {
	timeout := a.Config().Server.ShutdownTimeout
	// A signal doesn't cut the wait short: the first one already ended the
	// command, and a second ends the process.
	deadline, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()

	if a.background.finish(deadline) {
		warn("Stopped background work still in progress after %s.", timeout)
	}
}
