package console

import (
	"context"
	"os"
	"strings"
	"syscall"
	"unicode"

	"go.laravel.com/internal/terminal"
)

// interrupted is Ctrl+C pressed while a menu has the terminal, which then
// sends no signal.
var interrupted = &ExitError{Code: 130}

const maxMenuRows = 10

type item struct{ label, hint string }

func labels(items []item, indexes []int) string {
	names := make([]string, len(indexes))
	for i, index := range indexes {
		names[i] = items[index].label
	}

	return strings.Join(names, ", ")
}

func pickedIndexes(picked []bool) []int {
	var indexes []int
	for i, selected := range picked {
		if selected {
			indexes = append(indexes, i)
		}
	}

	return indexes
}

// A picker tracks the menu while the terminal is in raw mode.
type picker struct {
	items      []item
	searchable bool
	// query, when non-nil, reloads items from the search text on each edit
	// instead of filtering a fixed slice.
	query  func(string) ([]item, error)
	accept func(indexes []int) error
	picked []bool // nil for single selection
	// search is what's typed to filter a searchable menu, and visible the
	// indexes of the choices that match it.
	search  []rune
	visible []int
	// at is the highlighted choice's place in visible.
	at int
	// invalid is why the last answer submitted wasn't accepted.
	invalid string
	// rows is how many rows the last draw took, to redraw over them.
	rows int
}

func (c *Console) menu(ctx context.Context, file *os.File, p *prompt, m *picker, at int) ([]int, error) {
	if err := m.update(); err != nil {
		return nil, err
	}
	m.at = max(at, 0)

	var indexes []int
	err := c.raw(ctx, file, func() { c.drawMenu(m, p) }, func(answer string, cancelled bool) { c.finish(m.rows, p.question, answer, cancelled) },
		func(key string) (string, bool, error) {
			var done bool
			var err error
			if indexes, done, err = m.press(key); err != nil || !done {
				return "", false, err
			}
			return labels(m.items, indexes), true, nil
		})

	return indexes, err
}

// press handles one key, and reports the choices picked once they're
// accepted, or an error when a dynamic search query fails.
func (m *picker) press(key string) ([]int, bool, error) {
	switch key {
	case "\x1b[A", "\x1bOA":
		m.move(-1)
	case "\x1b[B", "\x1bOB", "\t":
		m.move(1)
	case " ":
		if m.picked == nil {
			return nil, false, m.typed(key)
		}
		if len(m.visible) > 0 {
			m.picked[m.visible[m.at]] = !m.picked[m.visible[m.at]]
			m.invalid = ""
		}
	case "\r", "\n":
		var indexes []int
		switch {
		case m.picked != nil:
			indexes = pickedIndexes(m.picked)
		case len(m.visible) == 0:
			if m.query != nil {
				m.invalid = "No results."
			}
			return nil, false, nil
		default:
			indexes = []int{m.visible[m.at]}
		}
		if err := m.accept(indexes); err != nil {
			m.invalid = err.Error()
			return nil, false, nil
		}

		return indexes, true, nil
	case "\x7f", "\b":
		if m.searchable && len(m.search) > 0 {
			m.search = m.search[:len(m.search)-1]
			return nil, false, m.update()
		}
	case "\x15":
		if m.searchable && len(m.search) > 0 {
			m.search = m.search[:0]
			return nil, false, m.update()
		}
	case "\x17":
		if m.searchable && len(m.search) > 0 {
			end := len(m.search)
			for end > 0 && unicode.IsSpace(m.search[end-1]) {
				end--
			}
			for end > 0 && !unicode.IsSpace(m.search[end-1]) {
				end--
			}
			m.search = m.search[:end]
			return nil, false, m.update()
		}
	default:
		return nil, false, m.typed(key)
	}

	return nil, false, nil
}

// typed handles printable keys: they filter a searchable menu, and k and j
// move through another.
func (m *picker) typed(key string) error {
	switch {
	case m.searchable:
		if r := []rune(key); len(r) > 0 && unicode.IsPrint(r[0]) {
			m.search = append(m.search, r...)
			return m.update()
		}
	case key == "k":
		m.move(-1)
	case key == "j":
		m.move(1)
	}

	return nil
}

// update refreshes the visible choices after m.search changes.
func (m *picker) update() error {
	m.invalid = ""
	search := string(m.search)
	if m.query != nil {
		items, err := m.query(search)
		if err != nil {
			return err
		}
		m.items = items
	}

	search = strings.ToLower(search)
	m.visible, m.at = m.visible[:0], 0
	for i, choice := range m.items {
		if m.query != nil || search == "" || strings.Contains(strings.ToLower(choice.label), search) {
			m.visible = append(m.visible, i)
		}
	}

	return nil
}

// move highlights the choice by places after the highlighted one, wrapping
// around the visible choices.
func (m *picker) move(by int) {
	if len(m.visible) > 0 {
		m.at = (m.at + by + len(m.visible)) % len(m.visible)
	}
}

// drawMenu draws the question, the search, and the choices around the
// highlighted one.
func (c *Console) drawMenu(m *picker, p *prompt) {
	colors := c.colors.stderr
	accent := func(text string) string { return terminal.Accent.Paint(text, colors) }
	muted := func(text string) string { return terminal.Muted.Paint(text, colors) }
	markerTone := terminal.Accent
	if m.invalid != "" {
		markerTone = terminal.Warning
	}

	lines := []string{markerTone.Paint("›", colors) + " " + p.question}
	if m.searchable {
		lines[0] += " " + string(m.search)
	}
	column := terminal.Width(lines[0])
	if m.searchable && len(m.search) == 0 && p.placeholder != "" {
		lines[0] += muted(p.placeholder)
	}
	if p.hint != "" {
		lines = append(lines, muted("  "+p.hint))
	}
	if m.invalid != "" {
		lines = append(lines, "  "+terminal.Warning.Paint("▲", colors)+" "+m.invalid)
	}
	if len(m.visible) == 0 && m.invalid == "" {
		empty := "  No matches."
		if m.query != nil {
			empty = "  No results."
		}
		lines = append(lines, muted(empty))
	}

	first := max(0, m.at-maxMenuRows+1)
	for i, index := range m.visible[first:min(len(m.visible), first+maxMenuRows)] {
		selected := i+first == m.at
		marker := "○"
		if m.picked != nil {
			marker = "◻"
			if m.picked[index] {
				marker = "◼"
			}
		} else if selected {
			marker = "●"
		}
		painted := muted(marker)
		if selected {
			painted = accent(marker)
		}
		choice := m.items[index]
		line := "  " + painted + " " + choice.label
		if choice.hint != "" {
			line += "  " + muted(choice.hint)
		}
		lines = append(lines, line)
	}
	if m.picked != nil {
		lines = append(lines, muted("  Press Space to pick, then Enter to submit."))
	}

	m.rows = c.redraw(m.rows, lines, 0, column)
}

// readKey reads the next key pressed, such as \x1b[A for the up arrow, or
// returns early when ctx ends or a trapped SIGINT or SIGTERM arrives.
func (c *Console) readKey(ctx context.Context, file *os.File) (string, error) {
	type read struct {
		key string
		err error
	}
	keys := make(chan read, 1)
	go func() {
		buf := make([]byte, 8)
		n, err := file.Read(buf)
		keys <- read{string(buf[:n]), err}
	}()

	for {
		select {
		case r := <-keys:
			return r.key, r.err
		case <-ctx.Done():
			return "", ctx.Err()
		case sig := <-c.Signals:
			if sig == os.Interrupt || sig == syscall.SIGTERM {
				return "", interrupted
			}
		}
	}
}
