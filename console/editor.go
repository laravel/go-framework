package console

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/term"

	"go.laravel.com/internal/terminal"
)

// maxSuggestions is how many suggestions show under the answer at once.
const maxSuggestions = 5

// editor is the state of a prompt that's answered on a terminal in raw
// mode, for suggestions and answers of several lines.
type editor struct {
	answer []rune
	// suggestions match the answer. selected is the highlighted one, or -1
	// before the arrow keys pick one.
	suggestions []string
	selected    int
	// reviewing shows a multiline answer before it's submitted.
	reviewing bool
	// invalid is why the last answer submitted wasn't accepted.
	invalid string
	// rows is how many rows the last draw took, to redraw over them.
	rows int
}

// edit asks p on a terminal in raw mode, and returns the answer once the
// prompt accepts it.
func (c *Console) edit(ctx context.Context, file *os.File, p *prompt) (string, error) {
	e := &editor{selected: -1}
	e.suggest(p)

	var value string
	err := c.raw(ctx, file, func() { c.drawEditor(e, p) }, func(answer string, cancelled bool) { c.finish(e.rows, p.question, answer, cancelled) },
		func(key string) (string, bool, error) {
			var done bool
			value, done = e.press(key, p)

			return value, done, nil
		})

	return value, err
}

// raw puts the terminal in raw mode and hands each key pressed to press
// until it reports an answer or an error, drawing the prompt first and again
// after each read. finish replaces the prompt with the answer, or with none
// when ctx ends, Ctrl+C cancels it, or press fails.
func (c *Console) raw(ctx context.Context, file *os.File, draw func(), finish func(answer string, cancelled bool), press func(key string) (answer string, done bool, err error)) error {
	c.spaceAfterPrompt()

	fd := int(file.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer term.Restore(fd, state)

	keys := keyReader{file: file, pending: c.pending}
	c.pending = ""
	draw()
	for {
		key, err := keys.next(ctx, c.Signals)
		switch {
		case ctx.Err() != nil:
			finish("", true)
			return ctx.Err()
		case key == "\x03" || errors.Is(err, interrupted):
			finish("", true)
			return interrupted
		case err != nil:
			return err
		}

		answer, done, err := press(key)
		if err != nil {
			finish("", true)
			return err
		}
		if done {
			c.pending = keys.pending
			finish(answer, false)
			return nil
		}
		if keyLength(keys.pending) == 0 {
			draw()
		}
	}
}

// press handles one key, and reports the answer once one is accepted.
func (e *editor) press(key string, p *prompt) (string, bool) {
	switch key {
	case "\x1b":
		if p.multiline {
			e.reviewing = !e.reviewing
		}
	case "\x1b[A":
		if len(e.suggestions) > 0 {
			e.selected = (max(e.selected, 0) + len(e.suggestions) - 1) % len(e.suggestions)
		}
	case "\x1b[B":
		if len(e.suggestions) > 0 {
			e.selected = (e.selected + 1) % len(e.suggestions)
		}
	case "\t":
		if len(e.suggestions) > 0 {
			e.answer = []rune(e.suggestions[max(e.selected, 0)])
			e.suggest(p)
		}
	case "\r", "\n":
		if p.multiline && !e.reviewing {
			e.answer = append(e.answer, '\n')
			break
		}
		answer := string(e.answer)
		if !p.multiline && e.selected >= 0 {
			answer = e.suggestions[e.selected]
		}
		value, invalid := p.check(strings.TrimSpace(answer))
		if invalid == nil {
			return value, true
		}
		e.invalid, e.reviewing = invalid.Error(), false
	case "\x7f", "\b":
		if len(e.answer) > 0 {
			e.answer = e.answer[:len(e.answer)-1]
			e.suggest(p)
		}
	case "\x15":
		e.answer = e.answer[:0]
		e.suggest(p)
	default:
		if r := []rune(key); len(r) > 0 && unicode.IsPrint(r[0]) {
			e.answer = append(e.answer, r...)
			e.reviewing = false
			e.suggest(p)
		}
	}

	return "", false
}

type keyReader struct {
	file    *os.File
	pending string
	reading chan keyRead
}

type keyRead struct {
	text string
	err  error
}

func (k *keyReader) next(ctx context.Context, signals <-chan os.Signal) (string, error) {
	for {
		if n := keyLength(k.pending); n > 0 {
			key := k.pending[:n]
			k.pending = k.pending[n:]
			return key, nil
		}
		if k.reading == nil {
			k.reading = make(chan keyRead, 1)
			go func() {
				var buf [1024]byte
				n, err := k.file.Read(buf[:])
				k.reading <- keyRead{string(buf[:n]), err}
			}()
		}

		// Escape is also a key on its own. If the sequence doesn't
		// arrive in time, keep the same read for the next key.
		var escape <-chan time.Time
		if strings.HasPrefix(k.pending, "\x1b") {
			escape = time.After(50 * time.Millisecond)
		}
		select {
		case r := <-k.reading:
			if r.err != nil {
				return "", r.err
			}
			k.reading = nil
			k.pending += r.text
		case <-escape:
			k.pending = k.pending[1:]
			return "\x1b", nil
		case <-ctx.Done():
			return "", ctx.Err()
		case sig := <-signals:
			if sig == os.Interrupt || sig == syscall.SIGTERM {
				return "", interrupted
			}
		}
	}
}

// keyLength counts the bytes in one control key, escape sequence, or run
// of pasted text. Zero means the first key needs more bytes.
func keyLength(text string) int {
	if text == "" || text == "\x1b" {
		return 0
	}
	if strings.HasPrefix(text, "\x1b[") || strings.HasPrefix(text, "\x1bO") {
		// Bound an unfinished sequence while waiting for its final byte.
		const maxSequence = 64
		for i := 2; i < len(text); i++ {
			if i >= maxSequence || text[i] < 0x20 || text[i] > 0x7e {
				return 1
			}
			if text[i] >= 0x40 {
				return i + 1
			}
		}
		return 0
	}

	for i, r := range text {
		if r < 0x20 || r == 0x7f {
			return max(1, i)
		}
		if r == utf8.RuneError && !utf8.FullRuneInString(text[i:]) {
			return i
		}
	}

	return len(text)
}

// suggest finds the suggestions for the answer so far.
func (e *editor) suggest(p *prompt) {
	e.selected = -1
	if p.suggest == nil {
		return
	}
	e.suggestions = p.suggest(string(e.answer))
	if len(e.suggestions) == 1 && strings.EqualFold(e.suggestions[0], string(e.answer)) {
		e.suggestions = nil
	}
}

// drawEditor draws the question, the answer so far, and the hint, the
// suggestions, or the review hint under it.
func (c *Console) drawEditor(e *editor, p *prompt) {
	colors := c.colors.stderr
	marker := terminal.Accent
	if e.invalid != "" {
		marker = terminal.Warning
	}

	lines := []string{marker.Paint("›", colors) + " " + p.question}
	answer := strings.Split(string(e.answer), "\n")
	if p.multiline {
		for _, line := range answer {
			lines = append(lines, "  "+line)
		}
	} else {
		lines[0] += " " + answer[0]
	}
	cursor := len(lines) - 1
	column := terminal.Width(lines[cursor])
	if len(e.answer) == 0 {
		switch {
		case p.placeholder != "":
			lines[cursor] += terminal.Muted.Paint(p.placeholder, colors)
		case p.fallback != nil && *p.fallback != "":
			lines[cursor] += terminal.Muted.Paint(*p.fallback, colors)
		}
	}

	if p.hint != "" {
		lines = append(lines, terminal.Muted.Paint("  "+p.hint, colors))
	}
	if e.invalid != "" {
		lines = append(lines, "  "+terminal.Warning.Paint("▲", colors)+" "+e.invalid)
	}
	switch {
	case e.reviewing:
		lines = append(lines, terminal.Muted.Paint("  Press Enter to submit, or Escape to keep editing.", colors))
	case p.multiline:
		lines = append(lines, terminal.Muted.Paint("  Press Escape, then Enter, to submit.", colors))
	}
	for i, suggestion := range e.suggestions[:min(len(e.suggestions), maxSuggestions)] {
		if i == e.selected {
			lines = append(lines, "  "+terminal.Accent.Paint("●", colors)+" "+suggestion)
		} else {
			lines = append(lines, "  "+terminal.Muted.Paint("○", colors)+" "+suggestion)
		}
	}

	e.rows = c.redraw(e.rows, lines, cursor, column)
}

// redraw replaces the drawn rows that a prompt last drew with lines, and
// puts the cursor at column of the line at cursor. It returns the rows from
// the first line to the cursor's, for the next redraw to clear.
func (c *Console) redraw(drawn int, lines []string, cursor, column int) int {
	var b strings.Builder
	if drawn > 0 {
		clearRows(&b, drawn)
	}
	// The terminal is raw, so each line returns the cursor itself.
	b.WriteString(strings.Join(lines, "\r\n"))

	below := c.rows(lines[cursor+1:])
	if below > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", below)
	}
	b.WriteString("\r")
	if column %= c.width(); column > 0 {
		fmt.Fprintf(&b, "\x1b[%dC", column)
	}
	io.WriteString(c.stderr, b.String())

	return c.rows(lines) - below
}

// finish replaces the rows that a prompt drew with its question and its
// answer indented two spaces below it. A cancelled prompt uses the error
// tone for its marker and shows no answer.
func (c *Console) finish(rows int, question, answer string, cancelled bool) {
	var b strings.Builder
	clearRows(&b, rows)
	tone := terminal.Muted
	if cancelled {
		tone = terminal.Error
	}
	question = tone.Paint("›", c.colors.stderr) + " " + question
	fmt.Fprintf(&b, "%s\r\n", question)
	if !cancelled && answer != "" {
		for line := range strings.SplitSeq(answer, "\n") {
			fmt.Fprintf(&b, "  %s\r\n", terminal.Muted.Paint(line, c.colors.stderr))
		}
	}
	io.WriteString(c.stderr, b.String())
	if !cancelled {
		c.answered = true
	}
}

// clearRows moves to the first of the rows a prompt drew, from the last of
// them, and clears everything below.
func clearRows(b *strings.Builder, rows int) {
	if rows > 1 {
		fmt.Fprintf(b, "\x1b[%dA", rows-1)
	}
	b.WriteString("\r\x1b[J")
}

// width returns the terminal's width in columns, or 80 when it's unknown.
func (c *Console) width() int {
	return cmp.Or(terminal.Columns(c.stderr), 80)
}

// rows returns how many terminal rows lines take, as they wrap.
func (c *Console) rows(lines []string) int {
	width := c.width()
	rows := 0
	for _, line := range lines {
		rows += max(1, (terminal.Width(line)+width-1)/width)
	}

	return rows
}
