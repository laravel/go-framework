// Package plural chooses the plural form that a number takes in a language,
// by the rules of Unicode's CLDR.
package plural

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

//go:generate go run generate.go

// Categories are the names of the plural forms, in the order people count.
var Categories = []string{"zero", "one", "two", "few", "many", "other"}

var localePattern = regexp.MustCompile(`^[A-Za-z]{2,3}(?:[-_][A-Za-z0-9]{2,8})*$`)

// Forms returns the plural forms that a locale such as pt_BR needs, in order,
// and whether locale is one. The name of a language, such as spanish, isn't.
func Forms(locale string) ([]string, bool) {
	if !localePattern.MatchString(locale) {
		return nil, false
	}
	if r, ok := ruleOf(locale); ok {
		return slices.Clone(r.forms), true
	}

	return []string{"other"}, true
}

// Category returns the plural form of count in locale, such as few for 3 in
// Czech. The count is a decimal number, whose trailing zeros matter in some
// languages. An unknown language has only other.
func Category(count, locale string) string {
	r, ok := ruleOf(locale)
	if !ok {
		return "other"
	}

	return r.category(parse(count))
}

// ruleOf finds the rule of the locale, or else of the locale without its last
// parts, so pt_PT has its own and pt_BR has that of pt.
func ruleOf(locale string) (rule, bool) {
	name := strings.ToLower(strings.ReplaceAll(locale, "-", "_"))
	for {
		if i, ok := languages[name]; ok {
			return rules[i], true
		}
		end := strings.LastIndexByte(name, '_')
		if end < 0 {
			return rule{}, false
		}
		name = name[:end]
	}
}

type rule struct {
	forms    []string
	category func(x number) string
}

// A number holds what CLDR's rules ask of a decimal: its integer digits, how
// many digits its fraction has, and the fraction with and without its
// trailing zeros.
type number struct {
	integer, digits, fraction, trimmed uint64
}

func parse(count string) number {
	integer, fraction, _ := strings.Cut(strings.TrimLeft(count, "+-"), ".")

	return number{
		integer:  tail(integer),
		digits:   uint64(len(fraction)),
		fraction: tail(fraction),
		trimmed:  tail(strings.TrimRight(fraction, "0")),
	}
}

// tail returns the number that digits spell. Of a longer number than a uint64
// holds, it keeps the last 18 digits, which are more than any rule reads, and
// stays above them so the number doesn't pass for a small one.
func tail(digits string) uint64 {
	const kept, above = 18, 1_000_000_000_000_000_000
	digits = strings.TrimLeft(digits, "0")
	if len(digits) <= kept {
		n, _ := strconv.ParseUint(digits, 10, 64)
		return n
	}
	n, _ := strconv.ParseUint(digits[len(digits)-kept:], 10, 64)

	return above + n
}

// A span is a range of whole numbers, both ends included.
type span [2]uint64

func within(value, modulus uint64, spans []span) bool {
	if modulus > 0 {
		value %= modulus
	}

	return slices.ContainsFunc(spans, func(s span) bool { return s[0] <= value && value <= s[1] })
}

// The methods below are the operands of CLDR's rules, by their names there.
// Each reports whether the operand, modulo modulus unless that's 0, is in one
// of the spans.

// n is the number itself, which is in a span only when it's whole.
func (x number) n(modulus uint64, spans ...span) bool {
	return x.trimmed == 0 && within(x.integer, modulus, spans)
}

func (x number) i(modulus uint64, spans ...span) bool { return within(x.integer, modulus, spans) }
func (x number) v(modulus uint64, spans ...span) bool { return within(x.digits, modulus, spans) }
func (x number) f(modulus uint64, spans ...span) bool { return within(x.fraction, modulus, spans) }
func (x number) t(modulus uint64, spans ...span) bool { return within(x.trimmed, modulus, spans) }

// e is the exponent of a number in compact notation, such as 1c6, which
// counts never have.
func (x number) e(modulus uint64, spans ...span) bool { return within(0, modulus, spans) }
