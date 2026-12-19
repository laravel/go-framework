package console

import (
	"bytes"
	"strings"
	"testing"
)

func TestEditorScrollsSuggestionsWithSelection(t *testing.T) {
	items := []string{"UTC", "EST", "CST", "MST", "PST", "CET", "JST"}
	p := &prompt{
		question: "Timezone?",
		suggest:  func(string) []string { return items },
	}

	var stderr bytes.Buffer
	c := New(nil, &bytes.Buffer{}, &stderr)

	draw := func(e *editor) string {
		stderr.Reset()
		c.drawEditor(e, p)
		return stderr.String()
	}

	e := &editor{selected: -1}
	e.suggest(p)

	out := draw(e)
	if !strings.Contains(out, "○ UTC") || !strings.Contains(out, "○ PST") || strings.Contains(out, "CET") || strings.Contains(out, "●") {
		t.Fatalf("initial draw = %q, want first five unselected suggestions", out)
	}

	// Six Down presses move past the fifth suggestion to "CET".
	for range 6 {
		e.press("\x1b[B", p)
	}
	out = draw(e)
	if !strings.Contains(out, "● CET") || !strings.Contains(out, "○ EST") || strings.Contains(out, "UTC") {
		t.Errorf("after moving to sixth suggestion, draw = %q, want window EST..CET with CET selected", out)
	}

	// Moving down once more highlights "JST".
	e.press("\x1b[B", p)
	out = draw(e)
	if !strings.Contains(out, "● JST") || !strings.Contains(out, "○ CST") || strings.Contains(out, "EST") {
		t.Errorf("after moving to seventh suggestion, draw = %q, want window CST..JST with JST selected", out)
	}

	// Wrapping past the end returns to "UTC".
	e.press("\x1b[B", p)
	out = draw(e)
	if !strings.Contains(out, "● UTC") || !strings.Contains(out, "○ PST") || strings.Contains(out, "CET") {
		t.Errorf("after wrapping to first suggestion, draw = %q, want window UTC..PST with UTC selected", out)
	}

	// Pressing Up from the top wraps to "JST" and scrolls it into view.
	e.press("\x1b[A", p)
	out = draw(e)
	if !strings.Contains(out, "● JST") || !strings.Contains(out, "○ CST") || strings.Contains(out, "EST") {
		t.Errorf("after wrapping up to last suggestion, draw = %q, want window CST..JST with JST selected", out)
	}
}
