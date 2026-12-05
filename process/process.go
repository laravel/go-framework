// Package process executes external programs such as git, ffmpeg, or build
// scripts, and supports faking them in tests.
//
// Call [Run] directly, or chain configuration helpers such as [Dir] and
// [Timeout] before running a command. Commands execute through the [Runner]
// belonging to the application carried in ctx, so HTTP handlers pass r while
// jobs, listeners, and console commands pass their ctx:
//
//	res, err := process.Run(r, "git", "log", "-1", "--format=%h")
//	res, err := process.Dir("scripts").Timeout(2*time.Minute).Run(ctx, "bash", "import.sh")
//
// Arguments are passed directly to the executable without invoking a shell, so
// untrusted input cannot alter command execution. Use [Runner.Shell] when you
// explicitly need shell features such as pipes or globs. By default, processes
// start in the application's base path, inherit its environment, and terminate
// after 60 seconds or when ctx is canceled.
//
// A [Runner] is immutable: every option method returns a new runner so you can
// reuse a configured runner as a shared template across goroutines. In tests,
// install a [Fake] through processtest to intercept commands without spawning
// real processes.
//
// On Unix systems, each process leads its own process group. Signals,
// [Running.Stop], timeouts, and context cancellation apply to the entire group,
// stopping any child processes it spawned. On Windows, each process belongs to
// its own job object, and [Running.Stop], timeouts, and context cancellation
// kill the entire job the same way. On both, this reaches child processes
// whose parent has already exited. Background processes left running after
// the command exits normally continue running without blocking return.
package process

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"go.laravel.com/internal/fake"
	"go.laravel.com/internal/scope"
)

// Runner configures and executes external processes. Package-level helpers such
// as [Dir] and [Run] create a runner bound to the application in ctx and apply
// their options on top of the application's base runner.
//
// Every configuration method returns a new Runner without modifying the
// receiver, so a configured Runner is safe to share across goroutines and reuse
// as a template:
//
//	importer := process.Dir("scripts").Env("IMPORT_PATH", "storage/imports")
//
//	users, err := importer.Run(ctx, "bash", "import.sh", "users")
//	posts, err := importer.Run(ctx, "bash", "import.sh", "posts")
type Runner struct {
	// app reports whether a package function started the runner. Such a
	// runner holds only changes, its options, which each run applies to
	// the runner of the application that its ctx carries.
	app     bool
	changes []func(r *Runner)

	logger   *slog.Logger
	basePath string
	// fake is shared by the runners made from this one, so a fake that a
	// test installs answers them all.
	fake *fake.Slot[Fake]

	dir              string
	timeout          time.Duration
	idleTimeout      time.Duration
	env              map[string]string
	unset            []string
	isolated         bool
	input            string
	stdout, stderr   io.Writer
	quietly          bool
	ensureSuccessful bool
}

// Options configures a standalone [Runner] created with [New], such as the
// runner created by laravel.New for an application.
type Options struct {
	// BasePath is the default working directory for processes and the root
	// against which relative [Runner.Dir] paths are resolved. An empty value
	// uses the current working directory.
	BasePath string
	// Logger receives a debug log entry when each process finishes. When nil,
	// [slog.Default] is used.
	Logger *slog.Logger
}

// Fake intercepts process execution in tests, recording commands and returning
// canned results instead of spawning operating-system processes. Install one
// through [Runner.Fake] or processtest.New.
type Fake interface {
	// Run returns the [Result] or error (such as [*StartError] or
	// [*TimeoutError]) that executing cmd should produce.
	Run(cmd *Command) (*Result, error)
}

// ErrNotFaked is returned when a [Fake] cannot answer a command, either because
// stray processes are blocked and no pattern matched or because a configured
// response sequence has been exhausted.
var ErrNotFaked = errors.New("process: no fake answers the process")

// New creates a standalone [Runner] with a 60-second default timeout using the
// provided [Options].
func New(options Options) *Runner {
	return &Runner{
		logger:   cmp.Or(options.Logger, slog.Default()),
		basePath: options.BasePath,
		fake:     &fake.Slot[Fake]{},
		timeout:  60 * time.Second,
	}
}

// Fake installs f to intercept processes executed by r and any runners derived
// from r. If a fake is already installed, Fake leaves it unchanged and returns
// false.
func (r *Runner) Fake(f Fake) bool {
	return r.fake.Set(f)
}

// with returns a copy of r changed by change. Maps and slices are copied
// before change sees them, so the copy never changes r.
func (r *Runner) with(change func(r *Runner)) *Runner {
	if r.app {
		return &Runner{app: true, changes: append(slices.Clip(r.changes), change)}
	}

	next := *r
	next.env = maps.Clone(r.env)
	next.unset = slices.Clone(r.unset)
	change(&next)

	return &next
}

// Dir returns a [Runner] whose processes start in dir. Relative paths are
// resolved against the application's base path.
func (r *Runner) Dir(dir string) *Runner {
	return r.with(func(r *Runner) { r.dir = dir })
}

// Timeout returns a [Runner] that kills a process if it runs longer than
// timeout, replacing the 60-second default. Exceeding the limit fails the run
// with a [*TimeoutError]. Pass 0 to disable the timeout.
func (r *Runner) Timeout(timeout time.Duration) *Runner {
	return r.with(func(r *Runner) { r.timeout = timeout })
}

// IdleTimeout returns a [Runner] that kills a process if it produces no output
// on standard output or standard error for timeout. Exceeding the limit fails
// the run with a [*TimeoutError] whose Idle field is true. Pass 0 (the default)
// to disable the idle timeout.
func (r *Runner) IdleTimeout(timeout time.Duration) *Runner {
	return r.with(func(r *Runner) { r.idleTimeout = timeout })
}

// Env returns a [Runner] that sets environment variable name to value for its
// processes, overriding any inherited value.
func (r *Runner) Env(name, value string) *Runner {
	return r.with(func(r *Runner) {
		if r.env == nil {
			r.env = map[string]string{}
		}
		r.env[name] = value
		r.unset = slices.DeleteFunc(r.unset, func(unset string) bool { return unset == name })
	})
}

// UnsetEnv returns a [Runner] that removes name from the environment inherited
// by its processes.
func (r *Runner) UnsetEnv(name string) *Runner {
	return r.with(func(r *Runner) {
		delete(r.env, name)
		r.unset = append(r.unset, name)
	})
}

// WithoutInheritingEnv returns a [Runner] whose processes receive only the
// variables explicitly added with [Runner.Env], regardless of where in the
// option chain this method is called. Include PATH if the command spawns other
// executables.
func (r *Runner) WithoutInheritingEnv() *Runner {
	return r.with(func(r *Runner) { r.isolated = true })
}

// Input returns a [Runner] that writes input to each process's standard input
// and then closes the stream. By default, standard input is empty.
func (r *Runner) Input(input string) *Runner {
	return r.with(func(r *Runner) { r.input = input })
}

// Stdout returns a [Runner] that tees each process's standard output to w as it
// arrives. Writes to w and the [Runner.Stderr] writer are serialized. If w
// returns an error, the process continues to completion and the run returns
// that write error afterward.
func (r *Runner) Stdout(w io.Writer) *Runner {
	return r.with(func(r *Runner) { r.stdout = w })
}

// Stderr returns a [Runner] that tees each process's standard error to w as it
// arrives, following the same rules as [Runner.Stdout].
func (r *Runner) Stderr(w io.Writer) *Runner {
	return r.with(func(r *Runner) { r.stderr = w })
}

// Quietly returns a [Runner] that discards buffered output from the returned
// [Result] so high-volume processes do not accumulate output in memory.
// Streaming writers set with [Runner.Stdout] and [Runner.Stderr], as well as
// [Running.Chunks] and [Running.WaitUntil], still receive the output.
func (r *Runner) Quietly() *Runner {
	return r.with(func(r *Runner) { r.quietly = true })
}

// EnsureSuccessful returns a [Runner] that fails with an [*ExitError] whenever
// a process exits with a non-zero status code or is terminated by a signal.
// This applies to [Runner.Run], [Runner.Shell], and [Running.Wait], but not to
// [Running.Stop].
func (r *Runner) EnsureSuccessful() *Runner {
	return r.with(func(r *Runner) { r.ensureSuccessful = true })
}

// Run executes program with args and waits for it to finish. Arguments are
// passed directly to the executable without shell interpretation. A non-zero
// exit code returns a [*Result] and a nil error unless [Runner.EnsureSuccessful]
// is enabled.
//
// Run returns a [*StartError] if the executable cannot be started, a
// [*TimeoutError] if a timeout elapses, or the context error if ctx is
// canceled first (killing the process in the last two cases). If r was created
// via a package-level helper, Run panics when ctx does not carry an application
// scope.
func (r *Runner) Run(ctx context.Context, program string, args ...string) (*Result, error) {
	r = r.in(ctx, "process.Run")

	return r.run(ctx, r.command(program, args, ""))
}

// Shell executes script through the system shell (sh -c on Unix, cmd /S /C on
// Windows) and waits for it to finish, following the same error and timeout
// rules as [Runner.Run]. Use Shell for pipes, redirects, and globs, and never
// interpolate untrusted user input into script; pass user input as separate
// arguments to [Runner.Run] instead.
func (r *Runner) Shell(ctx context.Context, script string) (*Result, error) {
	r = r.in(ctx, "process.Shell")

	return r.run(ctx, r.command("", nil, script))
}

// Start launches program with args and returns a [*Running] handle immediately
// without waiting for the process to exit. The process is killed if ctx is
// canceled. Start returns a [*StartError] if the executable cannot be launched,
// and panics if r was created via a package-level helper and ctx does not carry
// an application scope.
func (r *Runner) Start(ctx context.Context, program string, args ...string) (*Running, error) {
	r = r.in(ctx, "process.Start")

	return r.start(ctx, r.command(program, args, ""), true)
}

// StartShell launches script through the system shell like [Runner.Shell] and
// returns a [*Running] handle immediately like [Runner.Start].
func (r *Runner) StartShell(ctx context.Context, script string) (*Running, error) {
	r = r.in(ctx, "process.StartShell")

	return r.start(ctx, r.command("", nil, script), true)
}

// in returns the runner that runs r's processes: r, or the runner of
// ctx's application with r's options when a package function started r.
// function names the exported function that runs, for the panic when ctx
// carries no application.
func (r *Runner) in(ctx context.Context, function string) *Runner {
	if !r.app {
		return r
	}

	runner := scope.Get[interface{ Process() *Runner }](ctx, function).Process()
	for _, change := range r.changes {
		runner = runner.with(change)
	}

	return runner
}

func (r *Runner) run(ctx context.Context, cmd *Command) (*Result, error) {
	running, err := r.start(ctx, cmd, false)
	if err != nil {
		return nil, err
	}

	return running.Wait()
}

// command returns the command that a run of program or script would be,
// with the runner's options.
func (r *Runner) command(program string, args []string, script string) *Command {
	dir := r.basePath
	if r.dir != "" {
		dir = r.dir
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(r.basePath, dir)
		}
	}

	return &Command{
		Program:     program,
		Args:        slices.Clone(args),
		Script:      script,
		Dir:         dir,
		Timeout:     max(r.timeout, 0),
		IdleTimeout: max(r.idleTimeout, 0),
		Env:         maps.Clone(r.env),
		UnsetEnv:    slices.Clone(r.unset),
		InheritEnv:  !r.isolated,
		Input:       r.input,
	}
}
