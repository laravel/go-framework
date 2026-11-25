// Package process runs other programs, such as git, ffmpeg, or a build
// script, and lets tests fake them.
//
// Run a program with its arguments, or chain options first. The process
// runs with the runner of the application that ctx carries, so a handler
// passes r, and a job, listener, or command passes its ctx:
//
//	res, err := process.Run(r, "git", "log", "-1", "--format=%h")
//	res, err := process.Dir("scripts").Timeout(2*time.Minute).Run(ctx, "bash", "import.sh")
//
// Arguments reach the program without a shell, so input can't change what
// runs. [Runner.Shell] opts in to a shell for pipes and globs. Processes
// start in the application's base path, inherit its environment, and are
// killed after 60 seconds or when their context ends.
//
// A [Runner] never changes: each option returns a new runner, so a runner
// configured for one script is a template that every run starts from.
// processtest fakes the application's processes in tests, wherever a
// runner was started.
//
// On Unix, each process leads its own process group. Signals,
// [Running.Stop], timeouts, and the end of the context reach the whole
// group, so they also stop the programs the process started. Programs it
// leaves running in the background after it exits on its own keep running,
// and a run returns without waiting for them.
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

// A Runner runs processes. The package's functions, such as [Dir] and
// [Run], start one that runs with the runner of the application that each
// run's ctx carries, after its own options. Its options return a new runner
// and leave this one as it is, so a runner may be shared between goroutines
// and kept as a template:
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

// Options are what a runner needs from the application that owns it.
// laravel.New makes the application's runner with them.
type Options struct {
	// BasePath is the directory that processes start in, and that
	// [Runner.Dir] is relative to. Empty means the working directory.
	BasePath string
	// Logger receives a debug line for each process. Nil means
	// [slog.Default].
	Logger *slog.Logger
}

// A Fake answers an application's processes in place of running them, and
// records them, in tests. processtest.New installs one with
// [Runner.Fake].
type Fake interface {
	// Run returns the result that cmd would have, or the error that
	// running it would fail with, such as a [*StartError] or a
	// [*TimeoutError].
	Run(cmd *Command) (*Result, error)
}

// ErrNotFaked is the error of a process that a fake can't answer: no
// pattern matches it while stray processes are prevented, or the sequence
// that answers it has run out.
var ErrNotFaked = errors.New("process: no fake answers the process")

// New returns a runner with the default settings, of its own rather than
// the application's, such as the one laravel.New makes for the
// application.
func New(options Options) *Runner {
	return &Runner{
		logger:   cmp.Or(options.Logger, slog.Default()),
		basePath: options.BasePath,
		fake:     &fake.Slot[Fake]{},
		timeout:  60 * time.Second,
	}
}

// Fake makes f answer the processes of r and of every runner made from it,
// in place of running them, from now on. It reports false, and changes
// nothing, when they have a fake already. processtest.New calls it on the
// application's runner.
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
	next.unset = slices.Clip(r.unset)
	change(&next)

	return &next
}

// Dir returns a runner whose processes start in dir, relative to the
// application's base path unless it's absolute.
func (r *Runner) Dir(dir string) *Runner {
	return r.with(func(r *Runner) { r.dir = dir })
}

// Timeout returns a runner that kills a process once it has run this long,
// in place of 60 seconds. The run fails with a [*TimeoutError]. Zero means
// no limit.
func (r *Runner) Timeout(timeout time.Duration) *Runner {
	return r.with(func(r *Runner) { r.timeout = timeout })
}

// IdleTimeout returns a runner that kills a process once it has gone this
// long without writing any output. The run fails with a [*TimeoutError].
// Zero, the default, means no limit.
func (r *Runner) IdleTimeout(timeout time.Duration) *Runner {
	return r.with(func(r *Runner) { r.idleTimeout = timeout })
}

// Env returns a runner that sets an environment variable for its
// processes, in place of any inherited value.
func (r *Runner) Env(name, value string) *Runner {
	return r.with(func(r *Runner) {
		if r.env == nil {
			r.env = map[string]string{}
		}
		r.env[name] = value
		r.unset = slices.DeleteFunc(r.unset, func(unset string) bool { return unset == name })
	})
}

// UnsetEnv returns a runner whose processes don't inherit this environment
// variable.
func (r *Runner) UnsetEnv(name string) *Runner {
	return r.with(func(r *Runner) {
		delete(r.env, name)
		r.unset = append(r.unset, name)
	})
}

// WithoutInheritingEnv returns a runner whose processes see only the
// variables given with [Runner.Env], wherever this call appears in the
// chain. Set PATH too when the program runs others.
func (r *Runner) WithoutInheritingEnv() *Runner {
	return r.with(func(r *Runner) { r.isolated = true })
}

// Input returns a runner that writes input to each process's standard
// input, then closes it. Without input, standard input is empty.
func (r *Runner) Input(input string) *Runner {
	return r.with(func(r *Runner) { r.input = input })
}

// Stdout returns a runner that also writes each process's standard output
// to w as the process writes it. Writes to w and to the [Runner.Stderr]
// writer happen one at a time. A write that fails doesn't stop the
// process: the run returns the error once the process finishes.
func (r *Runner) Stdout(w io.Writer) *Runner {
	return r.with(func(r *Runner) { r.stdout = w })
}

// Stderr returns a runner that also writes each process's standard error
// to w as the process writes it, as [Runner.Stdout] does.
func (r *Runner) Stderr(w io.Writer) *Runner {
	return r.with(func(r *Runner) { r.stderr = w })
}

// Quietly returns a runner that leaves the output out of each result, so a
// process that writes a lot doesn't hold it all in memory. The
// [Runner.Stdout] and [Runner.Stderr] writers and [Running.WaitUntil]
// still receive it.
func (r *Runner) Quietly() *Runner {
	return r.with(func(r *Runner) { r.quietly = true })
}

// EnsureSuccessful returns a runner whose runs fail with an [*ExitError]
// when the process exits with a code other than 0 or is killed, in place
// of returning the result. It applies to [Runner.Run], [Runner.Shell], and
// [Running.Wait], but not [Running.Stop].
func (r *Runner) EnsureSuccessful() *Runner {
	return r.with(func(r *Runner) { r.ensureSuccessful = true })
}

// Run runs a program with these arguments and waits for it to finish. The
// program receives each argument as it is, without a shell. A non-zero
// exit code is a result, not an error, unless the runner was set to
// [Runner.EnsureSuccessful].
//
// It fails with a [*StartError] when the program can't start, a
// [*TimeoutError] when it runs past a timeout, and the context's error
// when the context ends first. The process is killed in the last two
// cases.
func (r *Runner) Run(ctx context.Context, program string, args ...string) (*Result, error) {
	r = r.in(ctx, "process.Run")

	return r.run(ctx, r.command(program, args, ""))
}

// Shell runs a command line with the system's shell, sh -c on Unix and
// cmd /C on Windows, and waits for it to finish, as [Runner.Run] does. Use
// it for pipes, redirects, and globs. Never build the script from user
// input: pass that to [Runner.Run] as an argument instead.
func (r *Runner) Shell(ctx context.Context, script string) (*Result, error) {
	r = r.in(ctx, "process.Shell")

	return r.run(ctx, r.command("", nil, script))
}

// Start starts a program with these arguments and returns while it runs.
// The process is killed when ctx ends. It fails with a [*StartError] when
// the program can't start.
func (r *Runner) Start(ctx context.Context, program string, args ...string) (*Running, error) {
	r = r.in(ctx, "process.Start")

	return r.start(ctx, r.command(program, args, ""), true)
}

// StartShell starts a command line with the system's shell, as
// [Runner.Shell] runs it, and returns while it runs, as [Runner.Start]
// does.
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
