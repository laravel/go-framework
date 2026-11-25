package console

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.laravel.com/internal/terminal"
)

// A Progress shows how far along a command's work is, as a bar that fills
// as the work advances, or as a spinner while work of unknown length runs.
// [Console.Progress] and [Console.Spinner] start one, and Finish, Cancel,
// or Fail ends it with a message.
//
// On a terminal, the display redraws in place on standard error. Elsewhere,
// such as in a log file or a test, it shows only the message it ends with.
// Messages the command writes while it runs, such as [Console.Warn], appear
// above it.
type Progress struct {
	b *board
	// total is how much work there is, or -1 for a spinner.
	total int

	// These change under b.mu.
	done    int
	message string
	hint    string
	ended   bool
}

// A ProgressGroup shows several bars and spinners at once, under one
// heading, such as for work that runs in several goroutines.
// [Console.ProgressGroup] starts one. End each of its bars and spinners,
// then end the group with Finish, Cancel, or Fail.
//
// A bar or spinner of the group that ends leaves the group, and its message
// appears above it. A group whose bar or spinner was cancelled or failed
// ends cancelled or failed, even with Finish.
type ProgressGroup struct {
	b       *board
	message string

	// These change under b.mu.
	outcome outcome
	ended   bool
}

// outcome is how a display ended, from best to worst.
type outcome int

const (
	finished outcome = iota
	cancelled
	failed
)

// A board is what redraws in place below the command's output: a lone bar
// or spinner, or a group's heading and its bars and spinners.
type board struct {
	c *Console
	// group is the group the board shows, or nil for a lone display.
	group *ProgressGroup

	mu    sync.Mutex
	bars  []*Progress
	frame int
	drawn time.Time
	// rows is how many rows the last draw took, to redraw over them.
	rows int
	// stop ends the animation, and stopped closes once it has.
	stop, stopped chan struct{}
	// hide stops the log's lines from going above the board, for a board
	// on the process's standard error.
	hide func()
}

// progressWidth is the bar's width, in cells.
const progressWidth = 24

// progressFrames are the spinner's frames, which advance with each redraw.
var progressFrames = []string{"◒", "◐", "◓", "◑"}

// Progress starts a progress bar for total units of work, labeled with
// message. Advance it as each unit is done, and end it once the work is:
//
//	bar := c.Progress(len(drafts), "Deleting drafts...")
//	for _, draft := range drafts {
//		if err := model.Delete(ctx, &draft); err != nil {
//			bar.Fail("Couldn't delete the drafts.")
//			return err
//		}
//		bar.Advance(1)
//	}
//	bar.Finish("Drafts deleted.")
//
// Show one display at a time. To show several at once, start a
// [Console.ProgressGroup].
func (c *Console) Progress(total int, message string) *Progress {
	return c.lone(max(total, 0), message)
}

// Spinner starts a spinner for work whose length isn't known, labeled with
// message, and animates it until it ends. End it with Finish, Cancel, or
// Fail, or use [Spin], which ends it for you.
func (c *Console) Spinner(message string) *Progress {
	return c.lone(-1, message)
}

// ProgressGroup starts a group of bars and spinners shown together under
// message, its heading:
//
//	group := c.ProgressGroup("Preparing the application...")
//	assets := group.Spinner("Building assets...")
//	records := group.Progress(len(rows), "Importing records...")
//
//	// Advance and end each one, from as many goroutines as you like...
//
//	group.Finish("Application ready.")
func (c *Console) ProgressGroup(message string) *ProgressGroup {
	b := &board{c: c}
	g := &ProgressGroup{b: b, message: message}
	b.group = g
	b.show(true)

	return g
}

// Spin shows a spinner labeled with message while work runs, and returns
// work's result. The spinner finishes with message, or fails with it when
// work returns an error:
//
//	users, err := console.Spin(c, "Loading users...", func() ([]models.User, error) {
//		return model.Query[models.User]().Get(ctx)
//	})
func Spin[T any](c *Console, message string, work func() (T, error)) (T, error) {
	spinner := c.Spinner(message)
	value, err := work()
	if err != nil {
		spinner.Fail(message)

		return value, err
	}
	spinner.Finish(message)

	return value, nil
}

// ProgressEach runs work for each item in turn, under a progress bar
// labeled with message that advances after each one, and finishes the bar
// with message:
//
//	err := console.ProgressEach(c, "Deleting drafts...", drafts, func(draft models.Post, bar *console.Progress) error {
//		bar.Message("Deleting " + draft.Title + "...")
//
//		return model.Delete(ctx, &draft)
//	})
//
// work may change the bar's label, as this one does. The first error stops
// the loop, and ProgressEach returns it. The bar then fails with its label,
// or is cancelled when the error is the context's.
func ProgressEach[T any](c *Console, message string, items []T, work func(item T, bar *Progress) error) error {
	bar := c.Progress(len(items), message)
	for _, item := range items {
		if err := work(item, bar); err != nil {
			ending := failed
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				ending = cancelled
			}
			bar.end(ending, bar.label())

			return err
		}
		bar.Advance(1)
	}
	bar.Finish(message)

	return nil
}

// Progress starts a progress bar for total units of work in the group, as
// [Console.Progress] does.
func (g *ProgressGroup) Progress(total int, message string) *Progress {
	return g.add(max(total, 0), message)
}

// Spinner starts a spinner in the group, as [Console.Spinner] does.
func (g *ProgressGroup) Spinner(message string) *Progress {
	return g.add(-1, message)
}

func (g *ProgressGroup) add(total int, message string) *Progress {
	p := &Progress{b: g.b, total: total, message: message}

	g.b.mu.Lock()
	defer g.b.mu.Unlock()
	if g.ended {
		p.ended = true
		return p
	}
	g.b.bars = append(g.b.bars, p)
	if g.b.shown() {
		g.b.draw()
	}

	return p
}

// Finish ends the group with a message that its work is done, marked with
// ◆, unless one of its bars or spinners was cancelled or failed.
func (g *ProgressGroup) Finish(message string) { g.end(finished, message) }

// Cancel ends the group with a message that its work stopped early, marked
// with ▲, unless one of its bars or spinners failed.
func (g *ProgressGroup) Cancel(message string) { g.end(cancelled, message) }

// Fail ends the group with a message that its work failed, marked with ■.
// To fail the command, return an error from it too.
func (g *ProgressGroup) Fail(message string) { g.end(failed, message) }

// end stops the group's display and writes message in its place. The bars
// and spinners still running leave without a message. Only the first end
// writes.
func (g *ProgressGroup) end(ending outcome, message string) {
	g.b.mu.Lock()
	if g.ended {
		g.b.mu.Unlock()
		return
	}
	g.ended = true
	ending = max(ending, g.outcome)
	for _, p := range g.b.bars {
		p.ended = true
	}
	g.b.bars = nil
	g.b.mu.Unlock()

	g.b.close()
	g.b.c.ended(ending)(message)
}

func (c *Console) lone(total int, message string) *Progress {
	b := &board{c: c}
	p := &Progress{b: b, total: total, message: message}
	b.bars = []*Progress{p}
	b.show(total < 0)

	return p
}

// show draws the board and keeps it below the output, on a terminal. An
// animated board redraws itself as its spinners turn.
func (b *board) show(animate bool) {
	if !b.c.animates() {
		return
	}

	b.c.board.Store(b)
	if b.c.stderr == io.Writer(os.Stderr) {
		b.hide = terminal.Show(b.c.above)
	}
	b.mu.Lock()
	b.draw()
	b.mu.Unlock()
	if animate {
		b.stop, b.stopped = make(chan struct{}), make(chan struct{})
		go b.spin()
	}
}

// animates reports whether displays redraw in place: on a terminal, unless
// the command is quiet.
func (c *Console) animates() bool {
	return c.marks.stderr && c.Verbosity != Quiet
}

func (b *board) spin() {
	defer close(b.stopped)

	ticker := time.NewTicker(80 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-b.stop:
			return
		case <-ticker.C:
			b.mu.Lock()
			if b.shown() {
				b.draw()
			}
			b.mu.Unlock()
		}
	}
}

// shown reports whether the board is the console's display.
func (b *board) shown() bool {
	return b.c.board.Load() == b
}

// close stops the board's animation and clears it from the terminal.
func (b *board) close() {
	if b.stop != nil {
		close(b.stop)
		<-b.stopped
	}
	if b.hide != nil {
		b.hide()
	}
	if b.c.board.CompareAndSwap(b, nil) {
		b.mu.Lock()
		var clear strings.Builder
		b.clear(&clear)
		io.WriteString(b.c.stderr, clear.String())
		b.mu.Unlock()
	}
}

// Advance records n more units of work done. It's safe to call from
// several goroutines at once.
func (p *Progress) Advance(n int) {
	p.b.mu.Lock()
	defer p.b.mu.Unlock()

	p.done += n
	// A redraw for every unit would flood the terminal in a fast loop.
	if p.b.shown() && !p.ended && (p.done >= p.total || time.Since(p.b.drawn) >= 50*time.Millisecond) {
		p.b.draw()
	}
}

// Message changes the display's label, such as to name the item at hand.
func (p *Progress) Message(message string) {
	p.b.mu.Lock()
	defer p.b.mu.Unlock()

	p.message = message
	if p.b.shown() && !p.ended {
		p.b.draw()
	}
}

// Hint shows dimmed text under the display, such as the file at hand while
// the label names the step. An empty hint removes it.
func (p *Progress) Hint(text string) {
	p.b.mu.Lock()
	defer p.b.mu.Unlock()

	p.hint = text
	if p.b.shown() && !p.ended {
		p.b.draw()
	}
}

func (p *Progress) label() string {
	p.b.mu.Lock()
	defer p.b.mu.Unlock()

	return p.message
}

// Finish ends the display with a message that the work is done, marked
// with ◆, as [Console.Success] writes it.
func (p *Progress) Finish(message string) { p.end(finished, message) }

// Cancel ends the display with a message that the work stopped early,
// marked with ▲, as [Console.Warn] writes it.
func (p *Progress) Cancel(message string) { p.end(cancelled, message) }

// Fail ends the display with a message that the work failed, marked with
// ■, as [Console.Error] writes it. To fail the command, return an error
// from it too.
func (p *Progress) Fail(message string) { p.end(failed, message) }

// end stops the display and writes message in its place. A bar or spinner
// of a group leaves the group instead, and its message appears above it.
// Only the first end writes.
func (p *Progress) end(ending outcome, message string) {
	b := p.b
	b.mu.Lock()
	if p.ended {
		b.mu.Unlock()
		return
	}
	p.ended = true
	b.bars = slices.DeleteFunc(b.bars, func(other *Progress) bool { return other == p })
	if b.group != nil {
		b.group.outcome = max(b.group.outcome, ending)
	}
	b.mu.Unlock()

	if b.group == nil {
		b.close()
	}
	b.c.ended(ending)(message)
}

// ended returns the function that writes a display's last message.
func (c *Console) ended(ending outcome) func(message string) {
	switch ending {
	case cancelled:
		return c.Warn
	case failed:
		return c.Error
	}

	return c.Success
}

// draw replaces the board's rows. The caller holds b.mu.
func (b *board) draw() {
	colors := b.c.colors.stderr
	frame := terminal.Accent.Paint(progressFrames[b.frame%len(progressFrames)], colors)
	b.frame++
	b.drawn = time.Now()

	var lines []string
	indent := ""
	if b.group != nil {
		lines = append(lines, frame+" "+oneLine(b.group.message))
		indent = "  "
	}
	for _, p := range b.bars {
		lines = append(lines, indent+p.line(frame, colors))
		if p.hint != "" {
			lines = append(lines, indent+"  "+terminal.Muted.Paint(oneLine(p.hint), colors))
		}
	}

	var out strings.Builder
	b.clear(&out)
	out.WriteString(strings.Join(lines, "\n"))
	b.rows = b.c.rows(lines)
	io.WriteString(b.c.stderr, out.String())
}

// line returns the display's row: a spinner's frame and label, and a bar's
// fill and count.
func (p *Progress) line(frame string, colors terminal.Colors) string {
	line := frame + " " + oneLine(p.message)
	if p.total < 0 {
		return line
	}

	filled := progressWidth
	if p.total > 0 {
		filled = min(p.done, p.total) * progressWidth / p.total
	}

	return line + "  " + terminal.Accent.Paint(strings.Repeat("━", filled), colors) +
		terminal.Muted.Paint(strings.Repeat("━", progressWidth-filled), colors) +
		"  " + strconv.Itoa(p.done) + "/" + strconv.Itoa(p.total)
}

func oneLine(text string) string {
	return strings.ReplaceAll(text, "\n", " ")
}

// clear moves to the board's first row and clears it and the rows below.
// The caller holds b.mu.
func (b *board) clear(w *strings.Builder) {
	if b.rows > 1 {
		fmt.Fprintf(w, "\x1b[%dA", b.rows-1)
	}
	w.WriteString("\r\x1b[2K")
	if b.rows > 1 {
		w.WriteString("\x1b[J")
	}
	b.rows = 0
}

// above writes with the active display, if any, cleared first and redrawn
// after, so the output appears above it.
func (c *Console) above(write func()) {
	b := c.board.Load()
	if b == nil {
		write()
		return
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	var clear strings.Builder
	b.clear(&clear)
	io.WriteString(c.stderr, clear.String())
	write()
	if b.shown() {
		b.draw()
	}
}
