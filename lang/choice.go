package lang

import (
	"cmp"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

var (
	// condition matches a form that starts with a {n} or [from,to] condition,
	// capturing the condition and the form's text.
	condition = regexp.MustCompile(`(?s)^\s*[\{\[]\s*([-?\d|*,\.*]*)\s*[\}\]](.*)`)
	// conditionPrefix matches the condition at the start of a form.
	conditionPrefix = regexp.MustCompile(`^\s*[\{\[]\s*[-?\d|*,\.*]*\s*[\}\]]`)
)

// choose returns the form of line that suits count in locale, as Laravel's
// MessageSelector does: the first form whose condition count meets, and
// otherwise the form that the locale's plural rules pick by position, with
// its condition removed. A line with one form, or too few for the rule's
// pick, gives its first form.
func choose(line string, count int, locale string) string {
	forms := strings.Split(line, "|")
	for _, form := range forms {
		if text, ok := meets(form, count); ok {
			// PHP's trim, which leaves other Unicode spaces alone.
			return strings.Trim(text, " \t\n\r\x00\x0b")
		}
	}
	index := pluralIndex(locale, count)
	if index >= len(forms) {
		index = 0
	}

	return conditionPrefix.ReplaceAllLiteralString(forms[index], "")
}

// meets returns the text of form and true when form has a condition that
// count meets: {n} for a count of n, or [from,to] for counts from from to to,
// where * leaves a side open.
func meets(form string, count int) (string, bool) {
	match := condition.FindStringSubmatch(form)
	if match == nil {
		return "", false
	}
	from, to, isRange := strings.Cut(match[1], ",")
	if !isRange {
		c, ok := compare(count, from)

		return match[2], ok && c == 0
	}
	low, lowOK := compare(count, from)
	high, highOK := compare(count, to)

	return match[2], (from == "*" || lowOK && low >= 0) && (to == "*" || highOK && high <= 0)
}

// compare compares count with the number that text spells, such as 1, 1.5, or
// -2, as [cmp.Compare] does, and reports whether text spells one. Whole
// numbers compare exactly. As in PHP, a number too large for a float64 is
// infinite.
func compare(count int, text string) (int, bool) {
	if n, err := strconv.Atoi(text); err == nil {
		return cmp.Compare(count, n), true
	}
	n, err := strconv.ParseFloat(text, 64)

	return cmp.Compare(float64(count), n), err == nil || errors.Is(err, strconv.ErrRange)
}

// pluralIndex returns the position of the form that suits count in a line
// translated into locale, by the plural rules that Laravel applies to the
// locale's language. A language that Laravel has no rules for, or that has
// one form, such as Japanese, always takes the first form.
func pluralIndex(locale string, count int) int {
	language, _, _ := strings.Cut(strings.ReplaceAll(locale, "-", "_"), "_")
	n := count
	if n < 0 {
		n = -n
	}

	switch language {
	case "af", "bg", "bn", "ca", "da", "de", "el", "en", "eo", "es", "et", "eu", "fa", "fi", "fo", "fur", "fy", "gl", "gu", "ha", "he", "hu", "is", "it", "ku", "lb", "ml", "mn", "mr", "nah", "nb", "ne", "nl", "nn", "no", "om", "or", "pa", "pap", "ps", "pt", "so", "sq", "sv", "sw", "ta", "te", "tk", "ur", "zu":
		return pick(n != 1)
	case "am", "bh", "fil", "fr", "gun", "hi", "hy", "ln", "mg", "nso", "ti", "wa", "xbr":
		return pick(n > 1)
	case "be", "bs", "hr", "ru", "sr", "uk":
		switch {
		case n%10 == 1 && n%100 != 11:
			return 0
		case n%10 >= 2 && n%10 <= 4 && (n%100 < 10 || n%100 >= 20):
			return 1
		}

		return 2
	case "cs", "sk":
		switch {
		case n == 1:
			return 0
		case n >= 2 && n <= 4:
			return 1
		}

		return 2
	case "ga":
		switch n {
		case 1:
			return 0
		case 2:
			return 1
		}

		return 2
	case "lt":
		switch {
		case n%10 == 1 && n%100 != 11:
			return 0
		case n%10 >= 2 && (n%100 < 10 || n%100 >= 20):
			return 1
		}

		return 2
	case "sl":
		switch n % 100 {
		case 1:
			return 0
		case 2:
			return 1
		case 3, 4:
			return 2
		}

		return 3
	case "mk":
		return pick(n%10 != 1)
	case "mt":
		switch {
		case n == 1:
			return 0
		case n == 0 || (n%100 > 1 && n%100 < 11):
			return 1
		case n%100 > 10 && n%100 < 20:
			return 2
		}

		return 3
	case "lv":
		switch {
		case n == 0:
			return 0
		case n%10 == 1 && n%100 != 11:
			return 1
		}

		return 2
	case "pl":
		switch {
		case n == 1:
			return 0
		case n%10 >= 2 && n%10 <= 4 && (n%100 < 12 || n%100 > 14):
			return 1
		}

		return 2
	case "cy":
		switch n {
		case 1:
			return 0
		case 2:
			return 1
		case 8, 11:
			return 2
		}

		return 3
	case "ro":
		switch {
		case n == 1:
			return 0
		case n == 0 || (n%100 > 0 && n%100 < 20):
			return 1
		}

		return 2
	case "ar":
		switch {
		case n == 0, n == 1, n == 2:
			return n
		case n%100 >= 3 && n%100 <= 10:
			return 3
		case n%100 >= 11:
			return 4
		}

		return 5
	}

	return 0
}

// pick returns the position of the second form when plural is true, and of
// the first form otherwise.
func pick(plural bool) int {
	if plural {
		return 1
	}

	return 0
}
