package laraveltest

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"go.laravel.com/console"
)

// A CommandOption changes how [Client.Command] runs a command, such as with
// [Answer].
type CommandOption func(run *commandRun)

// Answer answers the prompt that asks question with answer. Answers must
// come in the order the command asks, and the test fails when a prompt asks
// another question or an answer is left over:
//
//	client.Command("user:create",
//		laraveltest.Answer("What is the user's name?", "Taylor"),
//		laraveltest.Answer("Create the user?", "yes"),
//	).AssertSuccessful()
//
// Without any answers, each prompt takes its default.
func Answer(question, answer string) CommandOption {
	return func(run *commandRun) {
		run.answers = append(run.answers, scripted{question, answer})
	}
}

type scripted struct{ question, answer string }

// Signal sends sig to the command, as though the process received it, for
// a command whose Signals method traps it. The command receives it from
// [console.Console.Signals] as soon as it reads, and the test fails when the
// command never reads it:
//
//	client.Command("posts:prune", laraveltest.Signal(os.Interrupt)).AssertSuccessful()
//
// Signals that the command doesn't trap don't end its context in a test.
func Signal(sig os.Signal) CommandOption {
	return func(run *commandRun) {
		run.signals = append(run.signals, sig)
	}
}

// commandRun answers a command's prompts from the test's script.
type commandRun struct {
	t       testing.TB
	answers []scripted
	signals []os.Signal
}

// Answer returns the next scripted answer, which the console asks for in
// place of reading the terminal.
func (r *commandRun) Answer(question string) (string, error) {
	r.t.Helper()

	if len(r.answers) == 0 {
		r.t.Errorf("the command asked %q, which the test doesn't answer", question)

		return "", fmt.Errorf("the prompt `%s` has no answer in the test", question)
	}
	next := r.answers[0]
	if next.question != question {
		r.t.Errorf("the command asked %q, but the test's next answer is to %q", question, next.question)

		return "", fmt.Errorf("the prompt `%s` isn't the one the test answers next", question)
	}
	r.answers = r.answers[1:]

	return next.answer, nil
}

// Read reads nothing. The console asks Answer for each answer instead, so
// commandRun is an io.Reader only to be a console's Input.
func (r *commandRun) Read([]byte) (int, error) {
	return 0, io.EOF
}

// Command runs a command line, as you'd type it after go run ., in the
// client's application, and returns what it printed and its exit status:
//
//	client.Command("posts:prune --days=90").AssertSuccessful().AssertOutputContains("Deleted 2 drafts.")
//
// The command runs in the test's process, with the client's database, so a
// command that writes rows writes them to the test's transaction. The line
// is split on spaces, and quotes group words, as in "posts:publish 'My
// first post'". To pass exact arguments, use [Client.CommandArgs].
func (c *Client) Command(line string, options ...CommandOption) *CommandResult {
	c.t.Helper()

	args, err := splitLine(line)
	if err != nil {
		c.t.Fatalf("the command line %q: %v", line, err)
	}

	return c.CommandArgs(args, options...)
}

// CommandArgs runs a command with exact arguments, such as
// []string{"posts:publish", "My first post"}, as [Client.Command] does.
func (c *Client) CommandArgs(args []string, options ...CommandOption) *CommandResult {
	c.t.Helper()

	run := &commandRun{t: c.t}
	for _, option := range options {
		option(run)
	}

	var stdout, stderr bytes.Buffer
	var input *commandRun
	if len(run.answers) > 0 {
		input = run
	}
	cons := console.New(nil, &stdout, &stderr)
	if input != nil {
		cons.Input = input
	}
	signals := make(chan os.Signal, len(run.signals))
	for _, sig := range run.signals {
		signals <- sig
	}
	if len(run.signals) > 0 {
		cons.Signals = signals
	}

	err := c.app.Call(c.t.Context(), cons, args...)
	for _, left := range run.answers {
		c.t.Errorf("the command didn't ask %q, which the test answers", left.question)
	}
	for range len(signals) {
		c.t.Errorf("the command didn't receive the signal %v, which the test sends", <-signals)
	}

	// The error ends the command as it ends the process: Laravel prints it on
	// standard error, or an ExitError's Err when there is one, and exits
	// with status 1 or the ExitError's code.
	code := 0
	if err != nil {
		printed := err
		code = 1
		if exit, ok := errors.AsType[*console.ExitError](err); ok {
			code, printed = exit.Code, exit.Err
		}
		if printed != nil {
			cons.Error(printed.Error())
		}
	}

	return &CommandResult{Stdout: stdout.String(), Stderr: stderr.String(), Err: err, Code: code, t: c.t}
}

// A CommandResult is what a command printed and how it exited.
type CommandResult struct {
	// Stdout is what the command printed with Line and Table, and its
	// messages, such as Info and Success.
	Stdout string
	// Stderr is the command's warnings and errors, from Warn and Error,
	// and the error it returned, which Laravel prints as it does when the
	// command runs.
	Stderr string
	// Err is the error the command returned, or nil.
	Err error
	// Code is the status the command would exit with.
	Code int

	t testing.TB
}

// AssertSuccessful asserts that the command exited with status 0.
func (r *CommandResult) AssertSuccessful() *CommandResult {
	r.t.Helper()

	return r.AssertExitCode(0)
}

// AssertFailed asserts that the command exited with a status other than 0.
func (r *CommandResult) AssertFailed() *CommandResult {
	r.t.Helper()

	if r.Code == 0 {
		r.t.Errorf("the command succeeded, want it to fail\n%s", r.output())
	}

	return r
}

// AssertExitCode asserts that the command exited with the status code.
func (r *CommandResult) AssertExitCode(code int) *CommandResult {
	r.t.Helper()

	if r.Code != code {
		r.t.Errorf("the command exited with status %d, want %d\n%s", r.Code, code, r.output())
	}

	return r
}

// AssertOutputContains asserts that the command's standard output contains
// text.
func (r *CommandResult) AssertOutputContains(text string) *CommandResult {
	r.t.Helper()

	if !strings.Contains(r.Stdout, text) {
		hint := ""
		if strings.Contains(r.Stderr, text) {
			hint = "\nthe text is in its warnings and errors, on standard error: check them with AssertErrorOutputContains"
		}
		r.t.Errorf("the command's output doesn't contain %q%s\n%s", text, hint, r.output())
	}

	return r
}

// AssertErrorOutputContains asserts that the command's warnings and
// errors, on standard error, contain text.
func (r *CommandResult) AssertErrorOutputContains(text string) *CommandResult {
	r.t.Helper()

	if !strings.Contains(r.Stderr, text) {
		hint := ""
		if strings.Contains(r.Stdout, text) {
			hint = "\nthe text is in its output, on standard output: check it with AssertOutputContains"
		}
		r.t.Errorf("the command's warnings and errors don't contain %q%s\n%s", text, hint, r.output())
	}

	return r
}

// AssertOutputMissing asserts that the command's standard output doesn't
// contain text.
func (r *CommandResult) AssertOutputMissing(text string) *CommandResult {
	r.t.Helper()

	if strings.Contains(r.Stdout, text) {
		r.t.Errorf("the command's output contains %q\n%s", text, r.output())
	}

	return r
}

// AssertErrorOutputMissing asserts that the command's warnings and errors,
// on standard error, don't contain text.
func (r *CommandResult) AssertErrorOutputMissing(text string) *CommandResult {
	r.t.Helper()

	if strings.Contains(r.Stderr, text) {
		r.t.Errorf("the command's warnings and errors contain %q\n%s", text, r.output())
	}

	return r
}

// AssertNoOutput asserts that the command printed nothing, to either
// stream.
func (r *CommandResult) AssertNoOutput() *CommandResult {
	r.t.Helper()

	if r.Stdout != "" || r.Stderr != "" {
		r.t.Errorf("the command printed output, want none\n%s", r.output())
	}

	return r
}

func (r *CommandResult) output() string {
	return fmt.Sprintf("stdout:\n%s\nstderr:\n%s", r.Stdout, r.Stderr)
}

// splitLine splits a command line into its words, as a shell would without
// expanding anything: spaces separate words, and single or double quotes
// group them.
func splitLine(line string) ([]string, error) {
	var words []string
	var word strings.Builder
	inWord := false
	var quote rune

	for _, r := range line {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			word.WriteRune(r)
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == ' ' || r == '\t':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("the quote %c isn't closed", quote)
	}
	if inWord {
		words = append(words, word.String())
	}

	return words, nil
}
