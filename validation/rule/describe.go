package rule

import (
	"slices"

	"go.laravel.com/validation"
)

// Describe returns the name of r and the arguments it was built with, so
// tools such as API document generators can read a form's rules:
//
//	rule.Describe(rule.Max(255))           // "max", [255]
//	rule.Describe(rule.In("draft", "live")) // "in", ["draft" "live"]
//	rule.Describe(rule.Email)              // "email", nil
//
// The name is the one used to look up the rule's default message. Arguments
// keep their Go values, such as an int for Max(255) or a pattern string for
// [Regex]. Rules that compare against another field ([Same], [GT], [After]
// with a field pointer) report no arguments. [Unique] and [Exists] report
// their table and column, [Password] reports "password", and a custom rule
// reports "custom" unless it has a RuleName() string method.
func Describe(r validation.Rule) (name string, params []any) {
	switch r := r.(type) {
	case Check:
		return r.name, slices.Clone(r.params)
	case customMessage:
		return Describe(r.inner)
	case UniqueRule:
		return "unique", []any{r.table, r.column}
	case ExistsRule:
		return "exists", []any{r.table, r.column}
	case PasswordRule:
		return "password", nil
	case bail:
		return "bail", nil
	case interface{ RuleName() string }:
		return r.RuleName(), nil
	}

	return "custom", nil
}

func (c Check) with(params ...any) Check {
	c.params = params

	return c
}

func anys[T any](values []T) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}

	return out
}
