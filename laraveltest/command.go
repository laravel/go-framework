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

// CommandOption configures how [Client.Command] and [Client.CommandArgs] run
// a console command, such as scripting prompt answers with [Answer] or sending
// signals with [Signal].
type CommandOption func(run *commandRun)

// Answer scripts a response to an interactive console prompt. Provide answers
// in the exact order the command asks them; the test fails if a prompt asks a
// different question or if any scripted answer is unused when the command
// exits:
//
//	client.Command("user:create",
//		laraveltest.Answer("What is the user's name?", "Taylor"),
//		laraveltest.Answer("Create the user?", "yes"),
//	).AssertSuccessful()
//
// When no Answer options are provided, every prompt uses its default value.
// For [console.Console.Search] prompts, use [AnswerSearch].
func Answer(question, answer string) CommandOption {
	return func(run *commandRun) {
		run.answers = append(run.answers, scripted{question: question, answer: answer})
	}
}

// AnswerSearch scripts a response to an interactive [console.Console.Search]
// prompt. The prompt runs its search function with query and picks the item
// matching answer by its label or 1-based position in the returned results:
//
//	client.Command("users:ban",
//		laraveltest.AnswerSearch("Which user?", "tay", "Taylor Otwell"),
//		laraveltest.Answer("Ban this user?", "yes"),
//	).AssertSuccessful()
//
// If the search function itself returns an error, the prompt returns that
// error to the command without failing the scripted answer assertion, so tests
// can verify error handling and recovery.
func AnswerSearch(question, query, answer string) CommandOption {
	return func(run *commandRun) {
		run.answers = append(run.answers, scripted{
			question: question,
			query:    query,
			answer:   answer,
			search:   true,
		})
	}
}

type scripted struct {
	question string
	query    string
	answer   string
	search   bool
}

// Signal delivers sig to the command through [console.Console.Signals] for
// commands that trap signals. The command receives the signal as soon as it
// reads from its signal channel, and the test fails if the command exits
// without reading it:
//
//	client.Command("posts:prune", laraveltest.Signal(os.Interrupt)).AssertSuccessful()
//
// Signals that the command does not trap do not cancel the command's context
// in tests.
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
	if next.search {
		r.t.Errorf("the command asked %q, which isn't a search prompt; answer it with Answer instead of AnswerSearch", question)

		return "", fmt.Errorf("the prompt `%s` isn't a search prompt", question)
	}
	r.answers = r.answers[1:]

	return next.answer, nil
}

// AnswerSearch returns the next scripted search query and answer for a
// [console.Console.Search] prompt.
func (r *commandRun) AnswerSearch(question string) (string, string, error) {
	r.t.Helper()

	if len(r.answers) == 0 {
		r.t.Errorf("the command asked %q, which the test doesn't answer", question)

		return "", "", fmt.Errorf("the prompt `%s` has no answer in the test", question)
	}
	next := r.answers[0]
	if next.question != question {
		r.t.Errorf("the command asked %q, but the test's next answer is to %q", question, next.question)

		return "", "", fmt.Errorf("the prompt `%s` isn't the one the test answers next", question)
	}
	if !next.search {
		r.t.Errorf("the command asked a search prompt %q; answer it with AnswerSearch instead of Answer", question)

		return "", "", fmt.Errorf("the prompt `%s` is a search prompt", question)
	}
	r.answers = r.answers[1:]

	return next.query, next.answer, nil
}

// Read reads nothing. The console asks Answer for each answer instead, so
// commandRun is an io.Reader only to be a console's Input.
func (r *commandRun) Read([]byte) (int, error) {
	return 0, io.EOF
}

// Command runs a console command line against the test application, just as
// you would type it after `go run .`, and returns its captured output and exit
// status in a [*CommandResult]:
//
//	client.Command("posts:prune --days=90").AssertSuccessful().AssertOutputContains("Deleted 2 drafts.")
//
// The command runs in-process with the client's database, so writes stay
// inside the test transaction under [RefreshDatabase]. Arguments are split on
// whitespace, and single or double quotes group words (such as
// "posts:publish 'My first post'"). Command fails the test if line has an
// unclosed quote. To pass pre-split arguments, use [Client.CommandArgs].
func (c *Client) Command(line string, options ...CommandOption) *CommandResult {
	c.t.Helper()

	args, err := splitLine(line)
	if err != nil {
		c.t.Fatalf("the command line %q: %v", line, err)
	}

	return c.CommandArgs(args, options...)
}

// CommandArgs runs a console command with pre-split arguments, such as
// []string{"posts:publish", "My first post"}, and returns its captured output
// and exit status in a [*CommandResult].
func (c *Client) CommandArgs(args []string, options ...CommandOption) *CommandResult {
	c.t.Helper()

	run := &commandRun{t: c.t}
	for _, option := range options {
		option(run)
	}

	var stdout, stderr bytes.Buffer
	cons := console.New(nil, &stdout, &stderr)
	if len(run.answers) > 0 {
		cons.Input = run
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

// CommandResult holds the captured output, error, and exit status of a console
// command run through [Client.Command] or [Client.CommandArgs]. Assertion
// methods report failures on the test and return r for chaining.
type CommandResult struct {
	// Stdout holds the command's results, written to standard output, such
	// as Line and Table output.
	Stdout string
	// Stderr holds the command's messages, written to standard error, such as
	// Info, Success, Warn, and Error output, and the error Run returned.
	Stderr string
	// Err is the error returned by the command, or nil if it succeeded.
	Err error
	// Code is the process exit status code (0 on success).
	Code int

	t testing.TB
}

// AssertSuccessful fails the test unless the command exited with status 0.
func (r *CommandResult) AssertSuccessful() *CommandResult {
	r.t.Helper()

	return r.AssertExitCode(0)
}

// AssertFailed fails the test unless the command exited with a non-zero
// status code.
func (r *CommandResult) AssertFailed() *CommandResult {
	r.t.Helper()

	if r.Code == 0 {
		r.t.Errorf("the command succeeded, want it to fail\n%s", r.output())
	}

	return r
}

// AssertExitCode fails the test unless the command exited with status code.
func (r *CommandResult) AssertExitCode(code int) *CommandResult {
	r.t.Helper()

	if r.Code != code {
		r.t.Errorf("the command exited with status %d, want %d\n%s", r.Code, code, r.output())
	}

	return r
}

// AssertOutputContains fails the test unless standard output contains text.
func (r *CommandResult) AssertOutputContains(text string) *CommandResult {
	r.t.Helper()

	if !strings.Contains(r.Stdout, text) {
		hint := ""
		if strings.Contains(r.Stderr, text) {
			hint = "\nthe text is in its messages, on standard error: check them with AssertErrorOutputContains"
		}
		r.t.Errorf("the command's output doesn't contain %q%s\n%s", text, hint, r.output())
	}

	return r
}

// AssertErrorOutputContains fails the test unless standard error contains
// text.
func (r *CommandResult) AssertErrorOutputContains(text string) *CommandResult {
	r.t.Helper()

	if !strings.Contains(r.Stderr, text) {
		hint := ""
		if strings.Contains(r.Stdout, text) {
			hint = "\nthe text is in its output, on standard output: check it with AssertOutputContains"
		}
		r.t.Errorf("the command's messages don't contain %q%s\n%s", text, hint, r.output())
	}

	return r
}

// AssertOutputMissing fails the test if standard output contains text.
func (r *CommandResult) AssertOutputMissing(text string) *CommandResult {
	r.t.Helper()

	if strings.Contains(r.Stdout, text) {
		r.t.Errorf("the command's output contains %q\n%s", text, r.output())
	}

	return r
}

// AssertErrorOutputMissing fails the test if standard error contains text.
func (r *CommandResult) AssertErrorOutputMissing(text string) *CommandResult {
	r.t.Helper()

	if strings.Contains(r.Stderr, text) {
		r.t.Errorf("the command's messages contain %q\n%s", text, r.output())
	}

	return r
}

// AssertNoOutput fails the test if the command wrote anything to standard
// output or standard error.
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
