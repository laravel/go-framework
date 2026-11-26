// Package console provides terminal output, styled markup, interactive prompts,
// and live progress displays for console commands.
//
// Write command output to standard output with [Console.Line], [Console.Table],
// [Console.Markup], and status helpers such as [Console.Info] and
// [Console.Success]. Warnings and errors written with [Console.Warn] and
// [Console.Error] go to standard error so scripts piping stdout can separate
// diagnostics from command results:
//
//	func (p *PrunePosts) Run(ctx context.Context, c *console.Console) error {
//		c.Info("Deleting stale drafts...")
//
//		deleted, err := pruneDrafts(ctx, p.days)
//		if err != nil {
//			return err
//		}
//		c.Successf("Deleted %d drafts.", deleted)
//
//		return nil
//	}
//
// For interactive commands, ask questions with [Console.Ask],
// [Console.Confirm], [Console.Choice], and [Select], and track long-running
// work with [Console.Progress], [Console.Spinner], and [Spin]. Return [Exit]
// to terminate a command with a specific status code.
package console

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"sync/atomic"

	"go.laravel.com/internal/terminal"
)

// Verbosity controls which output levels a [Console] writes.
type Verbosity int

const (
	// Quiet suppresses all output except errors written with [Console.Error].
	// Selected by the -q flag.
	Quiet Verbosity = iota - 1
	// Normal writes standard results and status messages. This is the default.
	Normal
	// Verbose also writes messages from [Console.Verbose]. Selected by the -v
	// flag.
	Verbose
	// VeryVerbose also writes messages from [Console.VeryVerbose]. Selected by
	// the -vv flag.
	VeryVerbose
	// Debug also writes messages from [Console.Debug]. Selected by the -vvv
	// flag.
	Debug
)

// Console represents a command's terminal interface. Laravel passes a
// configured Console to each command after applying the standard verbosity and
// interactivity flags (-q, -v, -vv, -vvv, and -n).
type Console struct {
	// Args holds the positional arguments passed to the command after flags.
	Args []string
	// Verbosity is the active output level. Check it before computing expensive
	// diagnostic details:
	//
	//	if c.Verbosity >= console.Verbose {
	//		c.Verbosef("%d users before the import", count(ctx))
	//	}
	Verbosity Verbosity
	// Signals receives operating-system signals trapped by the command's
	// Signals method instead of canceling its context. It is nil when the
	// command traps no signals.
	Signals <-chan os.Signal
	// Input is the reader used by interactive prompts. When nil (such as with
	// -n or non-terminal standard input), prompts fall back to their configured
	// defaults or return an error.
	Input io.Reader

	stdout, stderr io.Writer
	// colors are the colors each stream shows.
	colors struct{ stdout, stderr terminal.Colors }
	// marks says whether messages on each stream show their markers. A
	// terminal shows them under NO_COLOR too, uncolored.
	marks struct{ stdout, stderr bool }
	// lines reads Input a line at a time.
	lines *bufio.Reader
	// board is the display that's redrawing in place, if any.
	board atomic.Pointer[board]
}

// New creates a [Console] that writes results and status messages to stdout,
// writes warnings, errors, prompts, and progress displays to stderr, and reads
// prompt answers from stdin.
//
// If stdin is an [*os.File] that is not an interactive terminal (such as a pipe
// or redirected file), New leaves Input nil so prompts do not block waiting for
// input. If stdin implements Answer(question string) (string, error), such as
// scripted test input from laraveltest, prompts read answers from that method
// instead of scanning lines.
func New(stdin io.Reader, stdout, stderr io.Writer) *Console {
	c := &Console{
		Input:  stdin,
		stdout: stdout,
		stderr: stderr,
	}
	c.marks.stdout = terminal.IsTerminal(stdout) && os.Getenv("TERM") != "dumb"
	c.marks.stderr = terminal.IsTerminal(stderr) && os.Getenv("TERM") != "dumb"
	if file, ok := stdin.(*os.File); ok && !answerable(file) {
		c.Input = nil
	}
	c.colors.stdout = terminal.Detect(stdout)
	c.colors.stderr = terminal.Detect(stderr)

	return c
}

// answerable reports whether f is a terminal that someone can answer
// prompts on.
func answerable(f *os.File) bool {
	if !terminal.IsTerminal(f) || os.Getenv("TERM") == "dumb" {
		return false
	}
	// The null device is a character device too, as a terminal is.
	info, err := f.Stat()
	if err != nil {
		return false
	}
	null, err := os.Stat(os.DevNull)

	return err != nil || !os.SameFile(info, null)
}

// Stdout returns the standard output [io.Writer] for libraries that stream
// directly to a writer, such as encoding/csv. When [Verbosity] is [Quiet],
// Stdout returns [io.Discard].
func (c *Console) Stdout() io.Writer {
	if c.Verbosity == Quiet {
		return io.Discard
	}

	return c.stdout
}

// Stderr returns the standard error [io.Writer]. When [Verbosity] is [Quiet],
// Stderr returns [io.Discard].
func (c *Console) Stderr() io.Writer {
	if c.Verbosity == Quiet {
		return io.Discard
	}

	return c.stderr
}

// Line writes text followed by a newline to standard output.
func (c *Console) Line(text string) {
	c.above(func() { io.WriteString(c.Stdout(), text+"\n") })
}

// NewLine writes a blank line to standard output.
func (c *Console) NewLine() { c.Line("") }

// Linef formats text with [fmt.Sprintf] and writes it followed by a newline to
// standard output.
func (c *Console) Linef(format string, args ...any) { c.Line(fmt.Sprintf(format, args...)) }

// Table writes rows to standard output as aligned columns under headers. Each
// row should contain one cell per header. Cells styled with [Console.Paint]
// align according to their visible text width:
//
//	c.Table([]string{"Invoice", "Status"}, [][]string{
//		{"1024", c.Paint(console.Success, "Paid")},
//		{"1025", c.Paint(console.Warning, "Overdue")},
//	})
func (c *Console) Table(headers []string, rows [][]string) {
	c.above(func() { io.WriteString(c.Stdout(), terminal.Table(headers, rows, c.colors.stdout)) })
}

// Tone identifies a semantic color role shared with Laravel's built-in
// commands, such as [Success] for completed migrations.
type Tone = terminal.Tone

const (
	// Info represents neutral status, matching the marker color of
	// [Console.Info].
	Info = terminal.Info
	// Success represents completed work, matching the marker color of
	// [Console.Success].
	Success = terminal.Success
	// Warning represents conditions that need attention, matching the marker
	// color of [Console.Warn].
	Warning = terminal.Warning
	// Error represents failures, matching the marker color of [Console.Error].
	Error = terminal.Error
	// Accent highlights actionable text such as command names and flags.
	Accent = terminal.Accent
	// Muted dims supporting details such as table headers and durations.
	Muted = terminal.Muted
)

// Paint styles text with tone when standard output supports color, and returns
// text unchanged otherwise. Pass the result to [Console.Line] or
// [Console.Table] to highlight individual values.
func (c *Console) Paint(tone Tone, text string) string {
	return tone.Paint(text, c.colors.stdout)
}

// Info writes a neutral status message to standard output prefixed with ●.
func (c *Console) Info(message string) { c.message("●", terminal.Info, message) }

// Success writes a completion message to standard output prefixed with ◆.
func (c *Console) Success(message string) { c.message("◆", terminal.Success, message) }

// Step writes an in-progress step message to standard output prefixed with ◇.
func (c *Console) Step(message string) { c.message("◇", terminal.Success, message) }

// Warn writes a warning message to standard error prefixed with ▲.
func (c *Console) Warn(message string) {
	c.write(c.Stderr(), c.colors.stderr, c.marks.stderr, "▲", terminal.Warning, message)
}

// Error writes an error message to standard error prefixed with ■. Unlike
// other output methods, Error still writes when [Verbosity] is [Quiet].
func (c *Console) Error(message string) {
	c.write(c.stderr, c.colors.stderr, c.marks.stderr, "■", terminal.Error, message)
}

// Note writes a titled message to standard output prefixed with ● like
// [Console.Info], placing body on the line beneath title.
func (c *Console) Note(title, body string) { c.Info(title + "\n" + body) }

// Verbose writes a dimmed detail line to standard output when [Verbosity] is
// [Verbose] (-v) or higher.
func (c *Console) Verbose(message string) { c.detail(Verbose, message) }

// VeryVerbose writes a dimmed detail line to standard output when [Verbosity]
// is [VeryVerbose] (-vv) or higher.
func (c *Console) VeryVerbose(message string) { c.detail(VeryVerbose, message) }

// Debug writes a dimmed detail line to standard output when [Verbosity] is
// [Debug] (-vvv).
func (c *Console) Debug(message string) { c.detail(Debug, message) }

func (c *Console) detail(level Verbosity, message string) {
	if c.Verbosity >= level {
		c.above(func() { io.WriteString(c.stdout, terminal.Muted.Paint(message, c.colors.stdout)+"\n") })
	}
}

// Infof formats a message with [fmt.Sprintf] and writes it with
// [Console.Info]:
//
//	c.Infof("Importing %d users.", len(users))
func (c *Console) Infof(format string, args ...any) { c.Info(fmt.Sprintf(format, args...)) }

// Successf formats a message with [fmt.Sprintf] and writes it with
// [Console.Success].
func (c *Console) Successf(format string, args ...any) { c.Success(fmt.Sprintf(format, args...)) }

// Stepf formats a message with [fmt.Sprintf] and writes it with
// [Console.Step].
func (c *Console) Stepf(format string, args ...any) { c.Step(fmt.Sprintf(format, args...)) }

// Warnf formats a message with [fmt.Sprintf] and writes it with
// [Console.Warn].
func (c *Console) Warnf(format string, args ...any) { c.Warn(fmt.Sprintf(format, args...)) }

// Errorf formats a message with [fmt.Sprintf] and writes it with
// [Console.Error].
func (c *Console) Errorf(format string, args ...any) { c.Error(fmt.Sprintf(format, args...)) }

// Verbosef formats a detail line with [fmt.Sprintf] and writes it with
// [Console.Verbose].
func (c *Console) Verbosef(format string, args ...any) { c.Verbose(fmt.Sprintf(format, args...)) }

// VeryVerbosef formats a detail line with [fmt.Sprintf] and writes it with
// [Console.VeryVerbose].
func (c *Console) VeryVerbosef(format string, args ...any) {
	c.VeryVerbose(fmt.Sprintf(format, args...))
}

// Debugf formats a detail line with [fmt.Sprintf] and writes it with
// [Console.Debug].
func (c *Console) Debugf(format string, args ...any) { c.Debug(fmt.Sprintf(format, args...)) }

func (c *Console) message(marker string, tone terminal.Tone, message string) {
	c.write(c.Stdout(), c.colors.stdout, c.marks.stdout, marker, tone, message)
}

// write writes a message to w, which shows colors and marks. On a
// terminal, the marker comes first and the message's later lines are
// indented under its first.
func (c *Console) write(w io.Writer, colors terminal.Colors, marks bool, marker string, tone terminal.Tone, message string) {
	if marks {
		message = terminal.Marked(tone.Paint(marker, colors), message)
	}

	c.above(func() { io.WriteString(w, message+"\n") })
}

// ExitError signals that a command should exit with a specific status code
// other than 1. When a command returns an ExitError, Laravel prints Err (if
// non-nil) and exits with Code.
type ExitError struct {
	Code int
	Err  error
}

// Exit returns an [*ExitError] that terminates a command with the given status
// code without printing an error message:
//
//	if len(problems) > 0 {
//		return console.Exit(3)
//	}
func Exit(code int) error {
	return &ExitError{Code: code}
}

// Error returns the wrapped error's message, or "exit status N" when Err is
// nil.
func (e *ExitError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}

	return fmt.Sprintf("exit status %d", e.Code)
}

// Unwrap returns the underlying error, or nil if none was set.
func (e *ExitError) Unwrap() error {
	return e.Err
}

// UsageError is a mistake on the command line that a command finds itself,
// such as an option's value it doesn't accept. Laravel prints the message
// with the command's usage and exits with status 2, as it does for an
// option the command doesn't have.
type UsageError struct {
	message string
}

// Usagef returns a [*UsageError] whose message it formats with
// [fmt.Sprintf]. Write the message as an error, in lowercase without a
// final period:
//
//	if v.visibility != "public" && v.visibility != "private" {
//		return console.Usagef("`--visibility` must be `public` or `private`, not `%s`", v.visibility)
//	}
func Usagef(format string, args ...any) error {
	return &UsageError{fmt.Sprintf(format, args...)}
}

// Error returns the message, without the usage.
func (e *UsageError) Error() string {
	return e.message
}
