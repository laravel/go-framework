// Package rule holds the validation rules, for the Rules method of a form:
//
//	func (StorePost) Rules() validation.Rules {
//		return validation.Rules{
//			"title":  {rule.Required, rule.Max(255)},
//			"status": {rule.Required, rule.In("draft", "published")},
//		}
//	}
//
// A rule other than a presence rule, such as Required, skips a field that is
// missing, null, or blank. Size rules, such as Max, measure a field by its Go
// type: characters for a string, the value for a number, items for a slice
// or map, and kilobytes for an upload.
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

// A Func is a function that is a rule, for a check that only one form needs:
//
//	"username": {rule.Func(func(ctx context.Context, field validation.Field) error {
//		if field.String() == "admin" {
//			return field.Fail("The :attribute is reserved.")
//		}
//		return nil
//	})},
type Func func(ctx context.Context, field validation.Field) error

// Validate calls fn.
func (fn Func) Validate(ctx context.Context, field validation.Field) error {
	return fn(ctx, field)
}

// Bail stops checking a field after its first failure. Other fields still
// run their rules.
var Bail validation.Rule = bail{}

type bail struct{}

func (bail) Validate(context.Context, validation.Field) error { return nil }
func (bail) Bail() bool                                       { return true }

// A Number is any Go number, so Max(limit) works for an int limit and a
// float64 one alike.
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
