package fake

import (
	"encoding/json/v2"
	"fmt"
	"strings"

	"go.laravel.com/internal/modelstate"
)

// Lists and lines longer than these are cut short, so that a failure stays
// readable.
const (
	maxLines = 10
	maxRunes = 300
)

// Describe lists n recorded items for a failure message, each on an indented
// line of its own, with line returning the text of the item at i.
func Describe(n int, line func(i int) string) string {
	lines := make([]string, 0, min(n, maxLines)+1)
	for i := range min(n, maxLines) {
		text := strings.NewReplacer("\r", `\r`, "\n", `\n`).Replace(line(i))
		if runes := []rune(text); len(runes) > maxRunes {
			text = string(runes[:maxRunes]) + "..."
		}
		lines = append(lines, "  "+text)
	}
	if n > maxLines {
		lines = append(lines, fmt.Sprintf("  ... and %d more", n-maxLines))
	}

	return strings.Join(lines, "\n")
}

// Value returns value's type and fields for a failure message. It writes the
// fields as JSON, which follows the pointers that %+v prints as addresses and
// leaves out fields tagged json:"-", such as password hashes. A value with
// nothing to show as JSON, such as one holding a function or only unexported
// fields, is written with %+v.
func Value(value any) string {
	fields, err := json.Marshal(value, modelstate.JSON, json.Deterministic(true))
	if err != nil || string(fields) == "{}" {
		return fmt.Sprintf("%T %+v", value, value)
	}

	return fmt.Sprintf("%T %s", value, fields)
}
