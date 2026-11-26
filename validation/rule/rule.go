// Package rule provides the built-in validation rules used in a form's Rules
// method:
//
//	func (StorePost) Rules() validation.Rules {
//		return validation.Rules{
//			"title":  {rule.Required, rule.Max(255)},
//			"status": {rule.Required, rule.In("draft", "published")},
//		}
//	}
//
// Rules other than implicit presence rules (such as [Required] and [Present])
// skip fields that are missing, null, or blank. Size rules such as [Min] and
// [Max] measure each field by its Go type: Unicode characters for strings,
// numeric value for numbers, item count for slices and maps, and kilobytes for
// uploaded files. Use [Func] for one-off custom checks, [Bail] to stop on a
// field's first failure, and [Unique] or [Exists] for database checks.
package rule

import (
	"context"
	"maps"
	"strconv"
	"strings"

	"go.laravel.com/validation"
)

// check is a rule built from a test. Its name picks its message.
type check struct {
	name     string
	implicit bool
	passes   func(f validation.Field) bool
	// replace returns the values of the message's placeholders.
	replace func(f validation.Field) map[string]string
}

func (c check) Validate(_ context.Context, f validation.Field) error {
	if c.passes(f) {
		return nil
	}

	failure := &validation.Failure{Rule: c.name}
	if c.replace != nil {
		failure.Replace = c.replace(f)
	}

	return failure
}

func (c check) Implicit() bool {
	return c.implicit
}

// fixed returns a replace function for placeholders that don't depend on the
// field.
func fixed(values map[string]string) func(validation.Field) map[string]string {
	return func(validation.Field) map[string]string { return maps.Clone(values) }
}

// Func adapts a function to a [validation.Rule] for one-off checks specific to
// a single form:
//
//	"username": {rule.Func(func(ctx context.Context, field validation.Field) error {
//		if field.String() == "admin" {
//			return field.Fail("The :attribute is reserved.")
//		}
//		return nil
//	})},
type Func func(ctx context.Context, field validation.Field) error

// Validate calls fn with ctx and field.
func (fn Func) Validate(ctx context.Context, field validation.Field) error {
	return fn(ctx, field)
}

// Bail stops evaluating remaining rules on a field after its first failure.
// Other fields still run their rules.
var Bail validation.Rule = bail{}

type bail struct{}

func (bail) Validate(context.Context, validation.Field) error { return nil }
func (bail) Bail() bool                                       { return true }

// Number constrains numeric limits accepted by size rules such as [Min],
// [Max], [Between], [Size], and [MultipleOf], allowing integer and floating-point
// arguments alike.
type Number interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 |
		~float32 | ~float64
}

func format(n float64) string {
	return strconv.FormatFloat(n, 'f', -1, 64)
}

// labels returns the labels of the fields at paths, joined by separator.
func labels(f validation.Field, paths []string, separator string) string {
	names := make([]string, len(paths))
	for i, path := range paths {
		names[i] = f.Other(path).Label()
	}

	return strings.Join(names, separator)
}

// display returns a value as a message shows it.
func display(f validation.Field) string {
	if f.Value == nil {
		return "empty"
	}

	return f.String()
}
