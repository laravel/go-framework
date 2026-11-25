package rule

import (
	"reflect"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/validation"
)

// RequiredIf makes a field required when another field holds one of the
// values, such as RequiredIf("delivery", "ship"). A bool also matches a
// checked box, so RequiredIf("gift", true) applies to "on" and "1" too.
func RequiredIf[T Scalar](other string, values ...T) validation.Rule {
	return when("required_if", other, holds(values), filled, otherAndValue(other))
}

// RequiredUnless makes a field required unless another field holds one of
// the values.
func RequiredUnless[T Scalar](other string, values ...T) validation.Rule {
	return when("required_unless", other, not(holds(values)), filled, otherAndValues(other, values))
}

// RequiredIfAccepted makes a field required when another field is
// [Accepted].
func RequiredIfAccepted(other string) validation.Rule {
	return when("required_if_accepted", other, accepted, filled, otherLabel(other))
}

// RequiredIfDeclined makes a field required when another field is
// [Declined].
func RequiredIfDeclined(other string) validation.Rule {
	return when("required_if_declined", other, declined, filled, otherLabel(other))
}

// RequiredWith makes a field required when any of the other fields isn't
// empty.
func RequiredWith(others ...string) validation.Rule {
	return withOthers("required_with", others, filled, func(f validation.Field) bool { return countFilled(f, others) > 0 })
}

// RequiredWithAll makes a field required when none of the other fields is
// empty.
func RequiredWithAll(others ...string) validation.Rule {
	return withOthers("required_with_all", others, filled, func(f validation.Field) bool { return countFilled(f, others) == len(others) })
}

// RequiredWithout makes a field required when any of the other fields is
// empty.
func RequiredWithout(others ...string) validation.Rule {
	return withOthers("required_without", others, filled, func(f validation.Field) bool { return countFilled(f, others) < len(others) })
}

// RequiredWithoutAll makes a field required when all the other fields are
// empty.
func RequiredWithoutAll(others ...string) validation.Rule {
	return withOthers("required_without_all", others, filled, func(f validation.Field) bool { return countFilled(f, others) == 0 })
}

// ProhibitedIf makes a field [Prohibited] when another field holds one of
// the values.
func ProhibitedIf[T Scalar](other string, values ...T) validation.Rule {
	return prohibited(when("prohibited_if", other, holds(values), empty, otherAndValue(other)))
}

// ProhibitedUnless makes a field [Prohibited] unless another field holds one
// of the values.
func ProhibitedUnless[T Scalar](other string, values ...T) validation.Rule {
	return prohibited(when("prohibited_unless", other, not(holds(values)), empty, otherAndValues(other, values)))
}

// ProhibitedIfAccepted makes a field [Prohibited] when another field is
// [Accepted].
func ProhibitedIfAccepted(other string) validation.Rule {
	return prohibited(when("prohibited_if_accepted", other, accepted, empty, otherLabel(other)))
}

// ProhibitedIfDeclined makes a field [Prohibited] when another field is
// [Declined].
func ProhibitedIfDeclined(other string) validation.Rule {
	return prohibited(when("prohibited_if_declined", other, declined, empty, otherLabel(other)))
}

// Prohibits requires the other fields to be empty when this one isn't.
func Prohibits(others ...string) validation.Rule {
	return check{
		name:   "prohibits",
		passes: func(f validation.Field) bool { return countFilled(f, others) == 0 },
		replace: func(f validation.Field) map[string]string {
			return map[string]string{"other": labels(f, others, " / ")}
		},
	}
}

// AcceptedIf makes a field [Accepted] when another field holds one of the
// values.
func AcceptedIf[T Scalar](other string, values ...T) validation.Rule {
	return when("accepted_if", other, holds(values), accepted, otherAndValue(other))
}

// DeclinedIf makes a field [Declined] when another field holds one of the
// values.
func DeclinedIf[T Scalar](other string, values ...T) validation.Rule {
	return when("declined_if", other, holds(values), declined, otherAndValue(other))
}

// PresentIf makes a field [Present] when another field holds one of the
// values. Unlike [RequiredIf], it passes a field that the request sends
// empty.
func PresentIf[T Scalar](other string, values ...T) validation.Rule {
	return when("present_if", other, holds(values), present, otherAndValue(other))
}

// PresentUnless makes a field [Present] unless another field holds one of
// the values.
func PresentUnless[T Scalar](other string, values ...T) validation.Rule {
	return when("present_unless", other, not(holds(values)), present, otherAndValueOf(other, values))
}

// PresentWith makes a field [Present] when the request sends any of the
// other fields.
func PresentWith(others ...string) validation.Rule {
	return withOthers("present_with", others, present, func(f validation.Field) bool { return countPresent(f, others) > 0 })
}

// PresentWithAll makes a field [Present] when the request sends every one of
// the other fields.
func PresentWithAll(others ...string) validation.Rule {
	return withOthers("present_with_all", others, present, func(f validation.Field) bool { return countPresent(f, others) == len(others) })
}

// MissingIf makes a field [Missing] when another field holds one of the
// values. Unlike [ProhibitedIf], it fails a field that the request sends
// empty.
func MissingIf[T Scalar](other string, values ...T) validation.Rule {
	return when("missing_if", other, holds(values), missing, otherAndValue(other))
}

// MissingUnless makes a field [Missing] unless another field holds one of
// the values.
func MissingUnless[T Scalar](other string, values ...T) validation.Rule {
	return when("missing_unless", other, not(holds(values)), missing, otherAndValueOf(other, values))
}

// MissingWith makes a field [Missing] when the request sends any of the
// other fields.
func MissingWith(others ...string) validation.Rule {
	return withOthers("missing_with", others, missing, func(f validation.Field) bool { return countPresent(f, others) > 0 })
}

// MissingWithAll makes a field [Missing] when the request sends every one of
// the other fields.
func MissingWithAll(others ...string) validation.Rule {
	return withOthers("missing_with_all", others, missing, func(f validation.Field) bool { return countPresent(f, others) == len(others) })
}

// when returns a rule that applies test to a field when condition holds for
// the other field.
func when(name, other string, condition, test func(validation.Field) bool, replace func(validation.Field) map[string]string) check {
	return check{
		name:     name,
		implicit: true,
		passes: func(f validation.Field) bool {
			return !condition(f.Other(other)) || test(f)
		},
		replace: replace,
	}
}

// withOthers returns a rule that applies test to a field when applies holds
// for the other fields.
func withOthers(name string, others []string, test, applies func(validation.Field) bool) validation.Rule {
	return check{
		name:     name,
		implicit: true,
		passes: func(f validation.Field) bool {
			return !applies(f) || test(f)
		},
		replace: func(f validation.Field) map[string]string {
			return map[string]string{"values": labels(f, others, " / ")}
		},
	}
}

// prohibited returns c as a rule that isn't implicit. An empty field passes
// it anyway, and its failure doesn't stop the field's later rules, as in
// Laravel, so a user who sent a field they shouldn't have also learns
// what's wrong with its value.
func prohibited(c check) check {
	c.implicit = false

	return c
}

func empty(f validation.Field) bool {
	return f.Empty()
}

// holds returns a test of whether a field holds one of values. A bool
// matches how forms send one too, so true matches a checked box's "on" and
// "1", and a number matches the text a form sends for it, such as "2".
func holds[T Scalar](values []T) func(validation.Field) bool {
	wanted := texts(values)
	if reflect.TypeFor[T]().Kind() == reflect.Bool {
		return func(f validation.Field) bool {
			truth, ok := truthOf(f)
			return ok && slices.Contains(wanted, strconv.FormatBool(truth))
		}
	}

	return func(f validation.Field) bool { return slices.Contains(wanted, display(f)) }
}

func not(test func(validation.Field) bool) func(validation.Field) bool {
	return func(f validation.Field) bool { return !test(f) }
}

// truthOf reads a field as a bool, as JSON or a form's checkbox sends one.
func truthOf(f validation.Field) (truth, ok bool) {
	if value, ok := f.Value.(bool); ok {
		return value, true
	}
	switch strings.ToLower(f.String()) {
	case "1", "true", "on", "yes":
		return true, true
	case "0", "false", "off", "no":
		return false, f.Value != nil
	}

	return false, false
}

func countFilled(f validation.Field, others []string) int {
	count := 0
	for _, other := range others {
		if filled(f.Other(other)) {
			count++
		}
	}

	return count
}

func countPresent(f validation.Field, others []string) int {
	count := 0
	for _, other := range others {
		if f.Other(other).Present {
			count++
		}
	}

	return count
}

func otherLabel(other string) func(validation.Field) map[string]string {
	return func(f validation.Field) map[string]string {
		return map[string]string{"other": f.Other(other).Label()}
	}
}

func otherAndValue(other string) func(validation.Field) map[string]string {
	return func(f validation.Field) map[string]string {
		o := f.Other(other)

		return map[string]string{"other": o.Label(), "value": display(o)}
	}
}

func otherAndValues[T Scalar](other string, values []T) func(validation.Field) map[string]string {
	return func(f validation.Field) map[string]string {
		return map[string]string{"other": f.Other(other).Label(), "values": joined(texts(values))}
	}
}

// otherAndValueOf names the values in :value, for a rule whose message reads
// "unless :other is :value".
func otherAndValueOf[T Scalar](other string, values []T) func(validation.Field) map[string]string {
	return func(f validation.Field) map[string]string {
		return map[string]string{"other": f.Other(other).Label(), "value": joined(texts(values))}
	}
}
