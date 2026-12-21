package validation

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/internal/messages"
	"go.laravel.com/internal/translations"
)

// message returns failure's message for field, in the run's language. The
// message and the field's label are translated apart, so one translation of
// the message fits every field.
func (r *run) message(field Field, failure *Failure) string {
	text := r.translate(cmp.Or(failure.Message, defaultMessage(failure.Rule, field.Kind())))
	if strings.IndexByte(text, ':') < 0 {
		return text
	}

	label := field.Label()
	indexVal, posVal, hasPos := field.positionValues()

	return replaceMessage(text, label, true, indexVal, posVal, hasPos, failure.Replace)
}

// replaceMessage fills in each :name placeholder in text with the matching
// replacement, giving failure.Replace priority over built-in placeholders
// (:attribute, :Attribute, :ATTRIBUTE, :index, :position). Longest placeholder
// match wins at each ':', and replacement values are never re-scanned.
func replaceMessage(text, label string, hasLabel bool, indexVal, posVal string, hasPos bool, extra map[string]string) string {
	var b strings.Builder
	last := 0
	for i := 0; i < len(text); {
		colon := strings.IndexByte(text[i:], ':')
		if colon < 0 {
			break
		}
		pos := i + colon
		rest := text[pos+1:]
		bestLen := -1
		var bestVal string

		// Check built-in placeholders first; extra overrides on equal length.
		if hasLabel {
			if strings.HasPrefix(rest, "attribute") {
				bestLen = 9
				bestVal = label
			} else if strings.HasPrefix(rest, "Attribute") {
				bestLen = 9
				bestVal = upperFirst(label)
			} else if strings.HasPrefix(rest, "ATTRIBUTE") {
				bestLen = 9
				bestVal = strings.ToUpper(label)
			}
		}
		if hasPos && bestLen < 8 {
			if strings.HasPrefix(rest, "position") {
				bestLen = 8
				bestVal = posVal
			} else if bestLen < 5 && strings.HasPrefix(rest, "index") {
				bestLen = 5
				bestVal = indexVal
			}
		}

		for name, val := range extra {
			if len(name) >= bestLen && strings.HasPrefix(rest, name) {
				bestLen = len(name)
				bestVal = val
			}
		}

		if bestLen >= 0 {
			if b.Len() == 0 {
				b.Grow(len(text) + 32)
			}
			b.WriteString(text[last:pos])
			b.WriteString(bestVal)
			i = pos + 1 + bestLen
			last = i
		} else {
			i = pos + 1
		}
	}
	if last == 0 {
		return text
	}
	b.WriteString(text[last:])

	return b.String()
}

func (f Field) positionValues() (indexVal, posVal string, ok bool) {
	for _, star := range f.stars {
		if index, err := strconv.Atoi(star); err == nil {
			return star, strconv.Itoa(index + 1), true
		}
	}

	return "", "", false
}

func defaultMessage(rule string, kind Kind) string {
	if text, ok := messages.Validation[rule+"."+kind.messageKey()]; ok {
		return text
	}
	if text, ok := messages.Validation[rule]; ok {
		return text
	}

	return "The :attribute field is invalid."
}

func upperFirst(text string) string {
	for i := range text {
		if i > 0 {
			return strings.ToUpper(text[:i]) + text[i:]
		}
	}

	return strings.ToUpper(text)
}

func (r *run) labelOf(path string, segments []string) string {
	if text, ok := scopedTextAt(r.labels, segments); ok {
		return r.translate(text)
	}

	return r.translate(defaultLabel(path, segments))
}

// translate returns text in the language of the context that the run checks
// its input in.
func (r *run) translate(text string) string {
	return translations.Text(r.ctx, text)
}

func scopedTextAt(entries []scopedText, segments []string) (string, bool) {
	for _, entry := range entries {
		if matchesScopedPattern(entry.base, entry.pattern, segments) {
			return entry.text, true
		}
	}

	return "", false
}

// matchesScopedPattern reports whether concrete path segments match a rule's
// concrete base followed by its dot-separated pattern (where "*" matches any
// single segment).
func matchesScopedPattern(base []string, pattern string, segments []string) bool {
	var patSegs []string
	if pattern != "" {
		patSegs = strings.Split(pattern, ".")
	}
	if len(base)+len(patSegs) != len(segments) {
		return false
	}
	for i, b := range base {
		if b != segments[i] {
			return false
		}
	}
	for i, p := range patSegs {
		if p != "*" && p != segments[len(base)+i] {
			return false
		}
	}

	return true
}

// defaultLabel returns the field's path in lowercase words, so last_name and
// lastName read "last name". A path into a list, such as items.2.quantity,
// stays as it is, as in Laravel.
func defaultLabel(path string, segments []string) string {
	if slices.ContainsFunc(segments, isIndex) {
		return path
	}

	var label strings.Builder
	for i, r := range path {
		if i > 0 && 'A' <= r && r <= 'Z' {
			label.WriteByte(' ')
		}
		if r == '_' {
			r = ' '
		}
		label.WriteRune(r)
	}

	return strings.ToLower(label.String())
}

func isIndex(segment string) bool {
	if len(segment) == 0 || len(segment) > 20 {
		return false
	}
	for i := range len(segment) {
		if segment[i] < '0' || segment[i] > '9' {
			return false
		}
	}
	if len(segment) < 20 {
		return true
	}
	_, err := strconv.ParseUint(segment, 10, 64)

	return err == nil
}
