package process

import (
	"context"
	"io"
	"time"
)

// application returns a runner that runs with the runner of the application
// that each run's ctx carries.
func application() *Runner {
	return &Runner{app: true}
}

// Run executes program with args using the application's [Runner] from ctx,
// following [Runner.Run]:
//
//	res, err := process.Run(r, "git", "log", "-1", "--format=%h")
//
// Run panics if ctx does not carry an application scope.
func Run(ctx context.Context, program string, args ...string) (*Result, error) {
	return application().Run(ctx, program, args...)
}

// Shell executes script through the system shell using the application's
// [Runner] from ctx, following [Runner.Shell]. Shell panics if ctx does not
// carry an application scope.
func Shell(ctx context.Context, script string) (*Result, error) {
	return application().Shell(ctx, script)
}

// Start launches program with args using the application's [Runner] from ctx,
// following [Runner.Start]. Start panics if ctx does not carry an application
// scope.
func Start(ctx context.Context, program string, args ...string) (*Running, error) {
	return application().Start(ctx, program, args...)
}

// StartShell launches script through the system shell using the application's
// [Runner] from ctx, following [Runner.StartShell]. StartShell panics if ctx
// does not carry an application scope.
func StartShell(ctx context.Context, script string) (*Running, error) {
	return application().StartShell(ctx, script)
}

// Dir returns an application-scoped [Runner] configured with [Runner.Dir].
func Dir(dir string) *Runner {
	return application().Dir(dir)
}

// Timeout returns an application-scoped [Runner] configured with
// [Runner.Timeout].
func Timeout(timeout time.Duration) *Runner {
	return application().Timeout(timeout)
}

// IdleTimeout returns an application-scoped [Runner] configured with
// [Runner.IdleTimeout].
func IdleTimeout(timeout time.Duration) *Runner {
	return application().IdleTimeout(timeout)
}

// Env returns an application-scoped [Runner] configured with [Runner.Env].
func Env(name, value string) *Runner {
	return application().Env(name, value)
}

// UnsetEnv returns an application-scoped [Runner] configured with
// [Runner.UnsetEnv].
func UnsetEnv(name string) *Runner {
	return application().UnsetEnv(name)
}

// WithoutInheritingEnv returns an application-scoped [Runner] configured with
// [Runner.WithoutInheritingEnv].
func WithoutInheritingEnv() *Runner {
	return application().WithoutInheritingEnv()
}

// Input returns an application-scoped [Runner] configured with [Runner.Input].
func Input(input string) *Runner {
	return application().Input(input)
}

// Stdout returns an application-scoped [Runner] configured with
// [Runner.Stdout].
func Stdout(w io.Writer) *Runner {
	return application().Stdout(w)
}

// Stderr returns an application-scoped [Runner] configured with
// [Runner.Stderr].
func Stderr(w io.Writer) *Runner {
	return application().Stderr(w)
}

// Quietly returns an application-scoped [Runner] configured with
// [Runner.Quietly].
func Quietly() *Runner {
	return application().Quietly()
}

// EnsureSuccessful returns an application-scoped [Runner] configured with
// [Runner.EnsureSuccessful].
func EnsureSuccessful() *Runner {
	return application().EnsureSuccessful()
}
