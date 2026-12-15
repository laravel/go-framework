package laravel_test

import (
	"context"
	"errors"
	"flag"
	"sync/atomic"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/console"
	"go.laravel.com/laraveltest"
)

type importUsers struct {
	started chan chan struct{}
	byTeam  bool
	wait    bool
	fail    bool
}

func (*importUsers) Name() string        { return "users:import" }
func (*importUsers) Description() string { return "Import users" }
func (*importUsers) Aliases() []string   { return []string{"import"} }

func (*importUsers) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "TEAM", Required: true}}
}

func (i *importUsers) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&i.byTeam, "by-team", false, "Import one team at a time")
	flags.BoolVar(&i.wait, "wait", false, "Wait for the import to finish")
	flags.BoolVar(&i.fail, "fail", false, "Fail the import")
}

func (i *importUsers) Isolation(args []string) console.Isolation {
	if i.byTeam {
		return console.Isolation{Always: true, ID: args[0], ExpiresAfter: 15 * time.Minute, ExitCode: 8}
	}

	return console.Isolation{}
}

func (i *importUsers) Run(ctx context.Context, c *console.Console) error {
	if i.wait {
		finish := make(chan struct{})
		i.started <- finish
		select {
		case <-finish:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if i.fail {
		return errors.New("import failed")
	}
	c.Line("imported " + c.Args[0])

	return nil
}

// start runs an import that holds its lock until the returned function runs.
func (i *importUsers) start(t *testing.T, client *laraveltest.Client, line string) func() {
	t.Helper()
	result := make(chan *laraveltest.CommandResult, 1)
	go func() { result <- client.Command(line + " --wait") }()
	select {
	case done := <-result:
		t.Fatalf("%s exited before starting: %+v", line, done)
	case finish := <-i.started:
		return func() {
			close(finish)
			(<-result).AssertSuccessful().AssertOutputContains("imported")
		}
	}

	return nil
}

func TestIsolatableCommandsLockOnlyWhenRequested(t *testing.T) {
	command := &importUsers{started: make(chan chan struct{})}
	client := laraveltest.New(t, laravel.Options{Commands: []laravel.Command{command}}).Freeze()
	finish := command.start(t, client, "users:import --isolated 42")
	client.Command("users:import 43").AssertSuccessful().AssertOutputContains("imported 43")
	skipped := client.Command("import 43 --isolated").AssertSuccessful()
	if skipped.Stdout != "The [users:import] command is already running.\n" || skipped.Stderr != "" || skipped.Err != nil {
		t.Errorf("skipped import = %+v", skipped)
	}
	client.Travel(time.Hour - time.Second)
	client.Command("users:import 42 --isolated=255 -q").AssertExitCode(255).AssertOutputMissing("already running")
	client.Travel(time.Second)
	client.Command("users:import 42 --isolated=12").AssertSuccessful().AssertOutputContains("imported 42")
	finish()
}

type dailyImport struct{ importUsers }

func (*dailyImport) Name() string      { return "users:import:daily" }
func (*dailyImport) Aliases() []string { return nil }

func TestACommandNameCannotCollideWithAnotherCommandsLockID(t *testing.T) {
	command := &importUsers{started: make(chan chan struct{})}
	client := laraveltest.New(t, laravel.Options{Commands: []laravel.Command{command, &dailyImport{}}})
	finish := command.start(t, client, "users:import daily --by-team")
	client.Command("users:import:daily 42 --isolated").AssertSuccessful().AssertOutputContains("imported 42")
	finish()
}

func TestAnExpiredCommandCannotReleaseItsSuccessorsLock(t *testing.T) {
	command := &importUsers{started: make(chan chan struct{})}
	client := laraveltest.New(t, laravel.Options{Commands: []laravel.Command{command}}).Freeze()
	first := command.start(t, client, "users:import 42 --by-team")
	client.Command("users:import --by-team 43").AssertSuccessful().AssertOutputContains("imported 43")
	client.Command("import 42 --by-team --isolated=0").AssertSuccessful().AssertOutputContains("already running")
	client.Travel(15*time.Minute - time.Second)
	client.Command("import 42 --by-team --isolated=12").AssertExitCode(12)
	client.Travel(time.Second)
	second := command.start(t, client, "import 42 --by-team")
	first()
	client.Command("users:import 42 --by-team").AssertExitCode(8)
	second()
	client.Command("users:import 42 --by-team --fail").AssertExitCode(1).AssertErrorOutputContains("import failed")
	client.Command("users:import 42 --by-team").AssertSuccessful().AssertOutputContains("imported 42")
}

type watchedImport struct{ importUsers }

func (*watchedImport) LongRunning() bool { return true }
func (*watchedImport) WithTicks() bool   { return true }

func TestSkippedCommandsDoNotRunShutdownTicks(t *testing.T) {
	command := &watchedImport{importUsers{started: make(chan chan struct{})}}
	var shutdowns atomic.Int32
	client := laraveltest.New(t, laravel.Options{
		Commands: []laravel.Command{command},
		Ticks: []laravel.Tick{{
			Name: "flush", Every: time.Hour, RunOnShutdown: true,
			Run: func(context.Context) error { shutdowns.Add(1); return nil },
		}},
	})
	finish := command.start(t, client, "users:import 42 --isolated")
	client.Command("users:import 42 --isolated=12").AssertExitCode(12)
	finish()
	if got := shutdowns.Load(); got != 1 {
		t.Errorf("shutdown tick ran %d times, want 1", got)
	}
}

func TestIsolatedTakesAnOptionalExitCodeOnlyOnIsolatableCommands(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{Commands: []laravel.Command{&importUsers{}}})
	client.Command("help import").AssertSuccessful().AssertOutputContains("--isolated[=<CODE>]")
	client.Command("users:import --help").AssertSuccessful().AssertOutputContains("--isolated[=<CODE>]")
	client.Command("users:import --isolated --by-team").AssertExitCode(2).AssertErrorOutputContains("missing required argument `<TEAM>`")
	client.Command("users:import -- --isolated").AssertSuccessful().AssertOutputContains("imported --isolated")
	client.Command("users:import 42 --isolated --isolated=1").AssertExitCode(2)
	client.Command("route:list --isolated").AssertExitCode(2).AssertErrorOutputContains("unexpected argument `--isolated`")
	for _, code := range []string{"", "true", "false", "-1", "256", "1.5"} {
		client.Command("users:import 42 --isolated=" + code).AssertExitCode(2).AssertErrorOutputContains("expected a number from 0 to 255")
	}
}
