// Package processtest answers an application's processes with fakes, and
// records them, so a test never runs a real program. Install a [Fake] on the
// test's client with [New]:
//
//	func TestShowsTheDeployedCommit(t *testing.T) {
//		client := laraveltest.New(t, bootstrap.Options())
//		processes := processtest.New(client).
//			Respond("git log *", processtest.Result{Output: "a1b2c3 Fix the login redirect\n"})
//
//		client.Get("/deploys/current").AssertOK().AssertSee("a1b2c3")
//
//		processes.AssertRan("git log -1 '--format=%h %s'")
//	}
//
// Each application has its own fake, so tests that run in parallel never
// share one.
package processtest

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.laravel.com/internal/fake"
	"go.laravel.com/process"
)

// A Fake answers an application's processes in place of running them, and
// records each one. Every process gets an empty, successful result unless
// a pattern given to [Fake.Respond] matches its command line. It's safe
// for concurrent use.
type Fake struct {
	t testing.TB

	mu       sync.Mutex
	patterns []pattern
	prevent  bool
	ran      []*process.Command
}

type pattern struct {
	match  *regexp.Regexp
	answer Answer
}

// New returns a fake that fails t when an assertion fails.
func New(client interface{ Context() context.Context }) *Fake {
	f := &Fake{}
	f.t = fake.Install(client, "processtest.New", "keep the fake that call returned, and assert on it", func(app interface{ Process() *process.Runner }) bool {
		return app.Process().Fake(f)
	})

	return f
}

// Respond answers processes whose command line matches pattern with
// answer. A pattern matches the whole command line, as
// [process.Command.String] returns it, and * matches anything. The first
// pattern that matches a process answers it:
//
//	fake.Respond("git rev-parse *", processtest.Result{Output: "a1b2c3\n"}).
//		Respond("bash import.sh", processtest.Result{ErrorOutput: "No such file\n", ExitCode: 1})
func (f *Fake) Respond(commandPattern string, answer Answer) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.patterns = append(f.patterns, pattern{match: compile(commandPattern), answer: answer})

	return f
}

// PreventStrayProcesses fails each process that no pattern matches with
// [process.ErrNotFaked], in place of giving it an empty, successful
// result.
func (f *Fake) PreventStrayProcesses() *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prevent = true

	return f
}

// Run answers cmd. The application's runner calls it in place of running
// the process.
func (f *Fake) Run(cmd *process.Command) (*process.Result, error) {
	line := cmd.String()

	f.mu.Lock()
	var answer Answer
	for _, p := range f.patterns {
		if p.match.MatchString(line) {
			answer = p.answer
			break
		}
	}
	prevent := f.prevent
	f.mu.Unlock()

	switch {
	case answer == nil && prevent:
		return nil, fmt.Errorf("%w: no fake matches `%s`, and stray processes are prevented: fake it with Respond", process.ErrNotFaked, line)
	case answer == nil:
		answer = Result{}
	}

	// The answer may call back into the fake, so it runs without the lock...
	res, err := answer.answer(cmd)
	if errors.Is(err, process.ErrNotFaked) {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ran = append(f.ran, cmd)

	return res, err
}

// Ran returns the processes the application ran, in order. A process that
// no fake answered isn't among them.
func (f *Fake) Ran() []*process.Command {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.ran)
}

// AssertRan fails the test unless a process with exactly this command line
// ran.
func (f *Fake) AssertRan(command string) {
	f.t.Helper()
	if f.count(command) == 0 {
		f.t.Errorf("processtest: expected `%s` to run, but it didn't. Ran:\n%s", command, describe(f.Ran()))
	}
}

// AssertRanTimes fails the test unless a process with exactly this command
// line ran times times.
func (f *Fake) AssertRanTimes(command string, times int) {
	f.t.Helper()
	if ran := f.count(command); ran != times {
		f.t.Errorf("processtest: expected `%s` to run %d times, but it ran %d. Ran:\n%s", command, times, ran, describe(f.Ran()))
	}
}

// AssertNotRan fails the test when a process with exactly this command line
// ran.
func (f *Fake) AssertNotRan(command string) {
	f.t.Helper()
	if f.count(command) > 0 {
		f.t.Errorf("processtest: expected `%s` not to run, but it did. Ran:\n%s", command, describe(f.Ran()))
	}
}

// AssertRanInOrder fails the test unless exactly these command lines ran,
// in this order.
func (f *Fake) AssertRanInOrder(commands ...string) {
	f.t.Helper()
	ran := f.Ran()
	lines := make([]string, len(ran))
	for i, cmd := range ran {
		lines[i] = cmd.String()
	}
	if !slices.Equal(lines, commands) {
		f.t.Errorf("processtest: expected exactly these processes to run, in order:\n%s\nRan:\n%s", indent(commands), describe(ran))
	}
}

// AssertRanWhere fails the test unless a process that match accepts ran:
//
//	fake.AssertRanWhere(func(cmd *process.Command) bool {
//		return cmd.Program == "convert" && slices.Equal(cmd.Args, []string{"my photo.png", "thumbnail.png"})
//	})
func (f *Fake) AssertRanWhere(match func(cmd *process.Command) bool) {
	f.t.Helper()
	ran := f.Ran()
	if !slices.ContainsFunc(ran, match) {
		f.t.Errorf("processtest: expected a matching process to run, but none did. Ran:\n%s", describe(ran))
	}
}

// AssertNothingRan fails the test when any process ran.
func (f *Fake) AssertNothingRan() {
	f.t.Helper()
	if ran := f.Ran(); len(ran) > 0 {
		f.t.Errorf("processtest: expected no processes to run, but %d did. Ran:\n%s", len(ran), describe(ran))
	}
}

func (f *Fake) count(command string) int {
	count := 0
	for _, cmd := range f.Ran() {
		if cmd.String() == command {
			count++
		}
	}

	return count
}

func describe(ran []*process.Command) string {
	lines := make([]string, len(ran))
	for i, cmd := range ran {
		lines[i] = cmd.String()
	}

	return indent(lines)
}

func indent(lines []string) string {
	if len(lines) == 0 {
		return "  (nothing)"
	}

	return "  " + strings.Join(lines, "\n  ")
}

// compile returns a pattern that matches a whole command line, where *
// matches anything.
func compile(commandPattern string) *regexp.Regexp {
	parts := strings.Split(commandPattern, "*")
	for i, part := range parts {
		parts[i] = regexp.QuoteMeta(part)
	}

	return regexp.MustCompile("^(?s:" + strings.Join(parts, ".*") + ")$")
}
