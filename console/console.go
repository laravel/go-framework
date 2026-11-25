// Package console is a command's terminal: the results it prints, the
// messages it shows while it works, and the questions it asks.
//
// A command writes its results with [Console.Line] and [Console.Table],
// and messages such as [Console.Info] and [Console.Success], each with a
// colored marker, to standard output. Warnings and errors, from
// [Console.Warn] and [Console.Error], go to standard error, so a script
// that runs the command sees problems apart from its output:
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
package console

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"sync/atomic"

	"go.laravel.com/internal/terminal"
)

// Verbosity says which of a command's output shows.
type Verbosity int

const (
	// Quiet shows only errors. The -q option sets it.
	Quiet Verbosity = iota - 1
	// Normal shows results and messages. It is the default.
	Normal
	// Verbose also shows the messages of [Console.Verbose]. The -v option
	// sets it.
	Verbose
	// VeryVerbose also shows the messages of [Console.VeryVerbose]. The -vv
	// option sets it.
	VeryVerbose
	// Debug also shows the messages of [Console.Debug]. The -vvv option
	// sets it.
	Debug
)

// A Console is a command's terminal. Laravel gives each command one, with
// the options every command accepts already applied: -q, -v, -vv, -vvv,
// and -n.
type Console struct {
	// Args are the command's arguments, after its options.
	Args []string
	// Verbosity says which output shows. Compare it to check a level
	// before working out an expensive detail:
	//
	//	if c.Verbosity >= console.Verbose {
	//		c.Verbosef("%d users before the import", count(ctx))
	//	}
	Verbosity Verbosity
	// Signals receives the signals that the command traps, which its
	// Signals method lists, in place of ending its context. It is nil for
	// a command that traps none.
	Signals <-chan os.Signal
	// Input is where prompts read their answers. Nil means nobody can
	// answer, so each prompt takes its default, as with -n.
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

// New returns a console that writes results and messages to stdout,
// warnings, errors, and prompts to stderr, and reads answers to its
// prompts from stdin.
//
// A stdin that is a file but not a terminal, such as a pipe from a deploy
// script, leaves Input nil, so nobody is asked. When stdin has a method
// Answer(question string) (string, error), as laraveltest's scripted
// answers do, each prompt asks it instead of reading a line.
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

// Stdout returns the stream that results and messages go to, for code that writes to an
// [io.Writer], such as an encoding/csv writer. Under -q it discards what it
// receives.
func (c *Console) Stdout() io.Writer {
	if c.Verbosity == Quiet {
		return io.Discard
	}

	return c.stdout
}

// Stderr returns the stream that warnings go to. Under -q it discards what
// it receives.
func (c *Console) Stderr() io.Writer {
	if c.Verbosity == Quiet {
		return io.Discard
	}

	return c.stderr
}

// Line writes text and a newline to standard output.
func (c *Console) Line(text string) {
	c.above(func() { io.WriteString(c.Stdout(), text+"\n") })
}

// NewLine writes an empty line to standard output.
func (c *Console) NewLine() { c.Line("") }

// Linef writes text formatted as fmt.Sprintf formats it, and a newline, to
// standard output.
func (c *Console) Linef(format string, args ...any) { c.Line(fmt.Sprintf(format, args...)) }

// Table writes rows to standard output as aligned columns under the
// headers. Each row has a cell for each header. A cell that
// [Console.Paint] colored lines up by the text it shows:
//
//	c.Table([]string{"Invoice", "Status"}, [][]string{
//		{"1024", c.Paint(console.Success, "Paid")},
//		{"1025", c.Paint(console.Warning, "Overdue")},
//	})
func (c *Console) Table(headers []string, rows [][]string) {
	c.above(func() { io.WriteString(c.Stdout(), terminal.Table(headers, rows, c.colors.stdout)) })
}

// A Tone is a role in a command's output, with one color that Laravel's
// own commands use too, such as [Success] for the migrations that
// migrate:status shows as ran.
type Tone = terminal.Tone

const (
	// Info is neutral status, the color of [Console.Info]'s marker.
	Info = terminal.Info
	// Success is completed work, the color of [Console.Success]'s marker.
	Success = terminal.Success
	// Warning is work that needs attention, the color of [Console.Warn]'s
	// marker.
	Warning = terminal.Warning
	// Error is failed work, the color of [Console.Error]'s marker.
	Error = terminal.Error
	// Accent is what the reader acts on, such as command names and options.
	Accent = terminal.Accent
	// Muted is supporting detail, such as table headers and durations.
	Muted = terminal.Muted
)

// Paint returns text in the tone, as standard output shows it: colored on
// a terminal, and unchanged otherwise. Pass the result to [Console.Line]
// or [Console.Table], such as for a status that's colored by its value.
func (c *Console) Paint(tone Tone, text string) string {
	return tone.Paint(text, c.colors.stdout)
}

// Info writes a neutral message to standard output, marked with ●.
func (c *Console) Info(message string) { c.message("●", terminal.Info, message) }

// Success writes that the work is done to standard output, marked with ◆.
func (c *Console) Success(message string) { c.message("◆", terminal.Success, message) }

// Step writes that a step is under way to standard output, marked with ◇.
func (c *Console) Step(message string) { c.message("◇", terminal.Success, message) }

// Warn writes a warning to standard error, marked with ▲.
func (c *Console) Warn(message string) {
	c.write(c.Stderr(), c.colors.stderr, c.marks.stderr, "▲", terminal.Warning, message)
}

// Error writes a failure to standard error, marked with ■. Unlike the other
// messages, it shows under -q.
func (c *Console) Error(message string) {
	c.write(c.stderr, c.colors.stderr, c.marks.stderr, "■", terminal.Error, message)
}

// Note writes a titled message to standard output: the title, marked with
// ● as [Console.Info] marks it, and the body under it, such as the next
// steps after an install.
func (c *Console) Note(title, body string) { c.Info(title + "\n" + body) }

// Verbose writes a detail to standard output that only -v and higher show,
// such as each file an import reads.
func (c *Console) Verbose(message string) { c.detail(Verbose, message) }

// VeryVerbose writes a detail to standard output that only -vv and higher
// show.
func (c *Console) VeryVerbose(message string) { c.detail(VeryVerbose, message) }

// Debug writes a detail to standard output that only -vvv shows.
func (c *Console) Debug(message string) { c.detail(Debug, message) }

func (c *Console) detail(level Verbosity, message string) {
	if c.Verbosity >= level {
		c.above(func() { io.WriteString(c.stdout, terminal.Muted.Paint(message, c.colors.stdout)+"\n") })
	}
}

// Infof writes a neutral message formatted as fmt.Sprintf formats it, as
// [Console.Info] does:
//
//	c.Infof("Importing %d users.", len(users))
func (c *Console) Infof(format string, args ...any) { c.Info(fmt.Sprintf(format, args...)) }

// Successf writes a formatted message that the work is done, as
// [Console.Success] does.
func (c *Console) Successf(format string, args ...any) { c.Success(fmt.Sprintf(format, args...)) }

// Stepf writes a formatted message that a step is under way, as
// [Console.Step] does.
func (c *Console) Stepf(format string, args ...any) { c.Step(fmt.Sprintf(format, args...)) }

// Warnf writes a formatted warning, as [Console.Warn] does.
func (c *Console) Warnf(format string, args ...any) { c.Warn(fmt.Sprintf(format, args...)) }

// Errorf writes a formatted failure, as [Console.Error] does.
func (c *Console) Errorf(format string, args ...any) { c.Error(fmt.Sprintf(format, args...)) }

// Verbosef writes a formatted detail that only -v and higher show, as
// [Console.Verbose] does.
func (c *Console) Verbosef(format string, args ...any) { c.Verbose(fmt.Sprintf(format, args...)) }

// VeryVerbosef writes a formatted detail that only -vv and higher show, as
// [Console.VeryVerbose] does.
func (c *Console) VeryVerbosef(format string, args ...any) {
	c.VeryVerbose(fmt.Sprintf(format, args...))
}

// Debugf writes a formatted detail that only -vvv shows, as [Console.Debug]
// does.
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

// An ExitError ends a command with an exit status other than 1. Laravel
// prints Err, when there is one, and exits with Code.
type ExitError struct {
	Code int
	Err  error
}

// Exit returns the error that ends a command with the status code, such
// as 3 for a check that found problems, and prints nothing:
//
//	if len(problems) > 0 {
//		return console.Exit(3)
//	}
func Exit(code int) error {
	return &ExitError{Code: code}
}

func (e *ExitError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}

	return fmt.Sprintf("exit status %d", e.Code)
}

func (e *ExitError) Unwrap() error {
	return e.Err
}
