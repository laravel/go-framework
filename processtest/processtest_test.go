package processtest_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/laraveltest"
	"go.laravel.com/process"
	"go.laravel.com/processtest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// recorder is a testing.TB that keeps the failures reported to it.
type recorder struct {
	testing.TB
	failures []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

// current is a handler that shows the deployed commit.
func current(r *web.Request) *web.Response {
	res, err := process.EnsureSuccessful().Run(r, "git", "log", "-1", "--format=%h %s")
	if err != nil {
		return web.Fail(err)
	}

	return web.Text(res.Output)
}

// pull is a command that pulls the release with the application's runner.
type pull struct{}

func (pull) Name() string        { return "deploy:pull" }
func (pull) Description() string { return "Pull the release" }

func (pull) Run(ctx context.Context, c *console.Console) error {
	_, err := process.Dir("releases").EnsureSuccessful().Run(ctx, "git", "pull")

	return err
}

func app(t *testing.T) *laraveltest.Client {
	return laraveltest.New(t, laravel.Options{Commands: []laravel.Command{pull{}}, Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
		route.Get("/deploys/current", current)
	}}})
}

// deployerDir returns the absolute path used by deployer.
func deployerDir() string {
	dir, _ := filepath.Abs("/srv/app")

	return dir
}

// deployer returns a client of an application at /srv/app, whose processes
// a test runs with the process package's functions.
func deployer(t testing.TB) *laraveltest.Client {
	cfg := laraveltest.Config()
	cfg.App.BasePath = deployerDir()

	return laraveltest.New(t, laravel.Options{Config: cfg})
}

func TestEachApplicationHasItsOwnFake(t *testing.T) {
	for _, commit := range []string{"a1b2c3 Fix the login redirect", "d4e5f6 Add teams", "0a1b2c Bump Go"} {
		t.Run(commit, func(t *testing.T) {
			t.Parallel()
			client := app(t)
			processes := processtest.New(client).Respond("git log *", processtest.Result{Output: commit + "\n"})

			for range 3 {
				client.Get("/deploys/current").AssertOK().AssertSee(commit)
			}

			processes.AssertRanTimes("git log -1 '--format=%h %s'", 3)
		})
	}
}

func TestCommandsAndTestsReachTheSameFake(t *testing.T) {
	client := app(t)
	processes := processtest.New(client).Respond("git pull", processtest.Result{ErrorOutput: "fatal: not a git repository\n", ExitCode: 128})

	_, err := process.EnsureSuccessful().Run(client.Context(), "git", "pull")

	var failed *process.ExitError
	if !errors.As(err, &failed) || failed.Result.ExitCode != 128 {
		t.Fatalf("got %v", err)
	}
	if want := "process: `git pull` failed with exit code 128\n\nError output:\nfatal: not a git repository"; err.Error() != want {
		t.Errorf("got %q", err.Error())
	}
	client.Get("/deploys/current").AssertOK()
	client.Command("deploy:pull").AssertFailed()
	processes.AssertRanInOrder("git pull", "git log -1 '--format=%h %s'", "git pull")
	processes.AssertRanWhere(func(cmd *process.Command) bool {
		return cmd.String() == "git pull" && filepath.Base(cmd.Dir) == "releases"
	})
}

func TestRunningWithoutTheApplicationsContextPanics(t *testing.T) {
	defer func() {
		if p := fmt.Sprint(recover()); !strings.HasPrefix(p, "process.Run needs the application's context") {
			t.Errorf("got the panic %q", p)
		}
	}()

	_, _ = process.Dir("releases").Run(t.Context(), "git", "pull")
}

func TestTheFirstMatchingPatternAnswers(t *testing.T) {
	client := deployer(t)
	fake := processtest.New(client).
		Respond("git rev-parse *", processtest.Result{Output: "a1b2c3\n"}).
		Respond("bash import.sh", processtest.Result{Output: "Importing...\n", ExitCode: 1}).
		Respond("convert * thumbnail.png", processtest.Result{Output: "converted\n"}).
		Respond("*", processtest.Result{Output: "anything\n"})

	tests := []struct {
		args     []string
		output   string
		exitCode int
	}{
		{[]string{"git", "rev-parse", "HEAD"}, "a1b2c3\n", 0},
		{[]string{"bash", "import.sh"}, "Importing...\n", 1},
		{[]string{"bash", "import.sh", "--dry-run"}, "anything\n", 0},
		{[]string{"convert", "my photo.png", "thumbnail.png"}, "converted\n", 0},
		{[]string{"git", "rev-parse"}, "anything\n", 0},
	}
	for _, test := range tests {
		res, err := process.Run(client.Context(), test.args[0], test.args[1:]...)
		if err != nil || res.Output != test.output || res.ExitCode != test.exitCode {
			t.Errorf("%v: got %+v, %v; want %q with %d", test.args, res, err, test.output, test.exitCode)
		}
	}

	fake.AssertRan("convert 'my photo.png' thumbnail.png")
	fake.AssertRanWhere(func(cmd *process.Command) bool {
		return cmd.Program == "convert" && slices.Equal(cmd.Args, []string{"my photo.png", "thumbnail.png"}) && cmd.Dir == deployerDir()
	})
}

func TestUnmatchedProcessesSucceedUnlessPrevented(t *testing.T) {
	client := deployer(t)
	processtest.New(client)
	res, err := process.Shell(client.Context(), "rm -rf storage/cache")
	if err != nil || !res.Successful() || res.Output != "" {
		t.Errorf("got %+v, %v, want an empty success", res, err)
	}

	other := deployer(t)
	prevented := processtest.New(other).Respond("git *", processtest.Result{}).PreventStrayProcesses()
	_, err = process.Run(other.Context(), "rm", "-rf", "storage")

	if !errors.Is(err, process.ErrNotFaked) || !strings.Contains(err.Error(), "no fake matches `rm -rf storage`") {
		t.Errorf("got %v, want a stray process error", err)
	}
	prevented.AssertNothingRan()
}

func TestSequencesAnswerInTurn(t *testing.T) {
	client := deployer(t)
	fake := processtest.New(client).
		Respond("rsync *", processtest.NewSequence(processtest.TimedOut(processtest.Result{}), processtest.Result{Output: "synced\n"})).
		Respond("ls", processtest.NewSequence(processtest.Result{Output: "first\n"}).WhenEmpty(processtest.Result{Output: "empty\n"}))

	var outputs []string
	for range 3 {
		res, err := process.Run(client.Context(), "rsync", "-a", "storage/", "backup:")
		if err != nil {
			outputs = append(outputs, err.Error())
			continue
		}
		outputs = append(outputs, res.Output)
	}
	want := []string{
		"process: `rsync -a storage/ backup:` ran past its timeout of 1m0s and was killed",
		"synced\n",
		"process: no fake answers the process: the fake sequence for `rsync -a storage/ backup:` has no answers left: add more, or one for WhenEmpty",
	}
	if diff := cmp.Diff(want, outputs); diff != "" {
		t.Error(diff)
	}
	fake.AssertRanTimes("rsync -a storage/ backup:", 2)

	for _, want := range []string{"first\n", "empty\n", "empty\n"} {
		if res, err := process.Run(client.Context(), "ls"); err != nil || res.Output != want {
			t.Errorf("got %v, %v, want %q", res, err, want)
		}
	}
}

func TestAnswerFuncsReceiveTheCommand(t *testing.T) {
	client := deployer(t)
	processtest.New(client).Respond("wc -l", processtest.AnswerFunc(func(cmd *process.Command) processtest.Answer {
		return processtest.Result{Output: fmt.Sprintf("%d\n", strings.Count(cmd.Input, "\n"))}
	}))

	res, err := process.Input("Taylor\nAbigail\n").Run(client.Context(), "wc", "-l")

	if err != nil || res.Output != "2\n" {
		t.Errorf("got %v, %v", res, err)
	}
}

func TestFakedFailures(t *testing.T) {
	client := deployer(t)
	fake := processtest.New(client).
		Respond("ffmpeg *", processtest.TimedOut(processtest.Result{Output: "frame=120\n"})).
		Respond("convert *", processtest.FailedToStart(exec.ErrNotFound))

	var timedOut *process.TimeoutError
	_, err := process.Timeout(0).IdleTimeout(30*time.Second).Run(client.Context(), "ffmpeg", "-i", "video.mp4", "thumbnail.png")
	if !errors.As(err, &timedOut) || !timedOut.Idle || timedOut.Timeout != 30*time.Second || timedOut.Result.Output != "frame=120\n" || timedOut.Result.ExitCode != -1 {
		t.Errorf("got %v", err)
	}

	var start *process.StartError
	_, err = process.Start(client.Context(), "convert", "photo.png", "thumbnail.png")
	if !errors.As(err, &start) || !errors.Is(err, exec.ErrNotFound) || start.Dir != deployerDir() {
		t.Errorf("got %v", err)
	}
	fake.AssertRan("convert photo.png thumbnail.png")
}

func TestCanceledContextDoesNotStartAFakedProcess(t *testing.T) {
	client := deployer(t)
	fake := processtest.New(client)
	ctx, cancel := context.WithCancel(client.Context())
	cancel()
	if _, err := process.Start(ctx, "npm", "run", "build"); !errors.Is(err, context.Canceled) {
		t.Errorf("Start = %v, want context.Canceled", err)
	}
	fake.AssertNothingRan()
}

func TestFakedOutputArrivesALineAtATime(t *testing.T) {
	client := deployer(t)
	processtest.New(client).Respond("npm run build", processtest.Result{Output: "building\nbuilt\n", ErrorOutput: "warning\n"})
	var out, errOut bytes.Buffer

	running, err := process.Stdout(&out).Stderr(&errOut).Quietly().Start(client.Context(), "npm", "run", "build")
	if err != nil {
		t.Fatal(err)
	}

	var chunks []string
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for chunk := range running.Chunks(ctx) {
		t.Fatalf("canceled iterator consumed %q", chunk)
	}
	running.WaitUntil(t.Context(), func(chunk string) bool {
		chunks = append(chunks, chunk)
		return false
	})
	if diff := cmp.Diff([]string{"building\n", "built\n", "warning\n"}, chunks); diff != "" {
		t.Error(diff)
	}
	res, err := running.Stop(time.Second)
	if err != nil || res.Output != "" || out.String() != "building\nbuilt\n" || errOut.String() != "warning\n" {
		t.Errorf("got %+v, %v; the writers got %q and %q", res, err, out.String(), errOut.String())
	}
	if running.PID() != 0 || running.Signal(nil) != nil {
		t.Error("a faked process has an ID or refused a signal")
	}
}

func TestFailedAssertionsListWhatRan(t *testing.T) {
	r := &recorder{TB: t}
	client := deployer(r)
	fake := processtest.New(client)
	process.Run(client.Context(), "git", "pull")
	process.Shell(client.Context(), "bash import.sh | tee storage/logs/import.log")

	fake.AssertRan("git push")
	fake.AssertRanTimes("git pull", 2)
	fake.AssertNotRan("git pull")
	fake.AssertRanInOrder("bash import.sh | tee storage/logs/import.log", "git pull")
	fake.AssertRanWhere(func(cmd *process.Command) bool { return cmd.Program == "npm" })
	fake.AssertNothingRan()
	fake.AssertRan("git pull")

	ran := "Ran:\n  git pull\n  bash import.sh | tee storage/logs/import.log"
	want := []string{
		"processtest: expected `git push` to run, but it didn't. " + ran,
		"processtest: expected `git pull` to run 2 times, but it ran 1. " + ran,
		"processtest: expected `git pull` not to run, but it did. " + ran,
		"processtest: expected exactly these processes to run, in order:\n  bash import.sh | tee storage/logs/import.log\n  git pull\n" + ran,
		"processtest: expected a matching process to run, but none did. " + ran,
		"processtest: expected no processes to run, but 2 did. " + ran,
	}
	if diff := cmp.Diff(want, r.failures); diff != "" {
		t.Error(diff)
	}
}
