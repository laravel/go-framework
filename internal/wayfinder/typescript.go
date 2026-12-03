// Package wayfinder writes Wayfinder's TypeScript for a set of routes, byte
// for byte as PHP Wayfinder writes it for the same route data.
package wayfinder

import (
	_ "embed"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// Helper is the runtime module written to wayfinder/index.ts, the same file
// that PHP Wayfinder ships.
//
//go:embed resources/wayfinder.ts
var Helper string

// reserved are the JavaScript words that can't name a const.
var reserved = map[string]bool{
	"await": true, "break": true, "case": true, "catch": true, "class": true,
	"const": true, "continue": true, "debugger": true, "default": true,
	"delete": true, "do": true, "else": true, "enum": true, "export": true,
	"extends": true, "false": true, "finally": true, "for": true,
	"function": true, "if": true, "implements": true, "import": true,
	"in": true, "instanceof": true, "interface": true, "let": true,
	"new": true, "null": true, "package": true, "private": true,
	"protected": true, "public": true, "return": true, "static": true,
	"super": true, "switch": true, "this": true, "throw": true, "true": true,
	"try": true, "typeof": true, "var": true, "void": true, "while": true,
	"with": true, "yield": true,
}

// SafeMethod returns name as a valid JavaScript identifier, as PHP Wayfinder's
// TypeScript::safeMethod does, using suffix for reserved words.
func SafeMethod(name, suffix string) string {
	method := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.Is(unicode.Nd, r) || r == '_' || r == '$' || r == '-' {
			return r
		}

		return '_'
	}, name)
	if strings.Contains(method, "-") {
		method = camel(method)
	}

	suffix = strings.ToLower(suffix)
	if reserved[method] {
		return method + upperFirst(suffix)
	}
	if method != "" && method[0] >= '0' && method[0] <= '9' {
		return suffix + method
	}

	return method
}

// camel matches Laravel's Str::camel, which splits words on dashes,
// underscores, and spaces.
func camel(value string) string {
	words := strings.FieldsFunc(value, func(r rune) bool {
		return r == '-' || r == '_' || unicode.IsSpace(r)
	})
	for i, word := range words {
		words[i] = upperFirst(word)
	}

	return lowerFirst(strings.Join(words, ""))
}

// upperFirst matches PHP's mb_ucfirst, whose full case mapping turns ß into
// Ss, which unicode.ToTitle can't.
func upperFirst(s string) string {
	if s == "" {
		return s
	}
	if c := s[0]; c < utf8.RuneSelf {
		return strings.ToUpper(s[:1]) + s[1:]
	}

	_, size := utf8.DecodeRuneInString(s)

	return cases.Title(language.Und, cases.NoLower).String(s[:size]) + s[size:]
}

// lowerFirst matches PHP's mb_lcfirst, which uses full case mapping.
func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	if c := s[0]; c < utf8.RuneSelf {
		return strings.ToLower(s[:1]) + s[1:]
	}

	_, size := utf8.DecodeRuneInString(s)

	return cases.Lower(language.Und).String(s[:size]) + s[size:]
}
