package rule

import (
	"encoding"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.laravel.com/validation"
)

// A Scalar is a value that rules such as [In] and [RequiredIf] compare a
// field with: a string, a bool, or a number, or a type built on one, such
// as an enum's. The values in one call share a type, so pass a []string
// rather than a []any:
//
//	colors := []string{"gray", "red"}
//	"color": {rule.Required, rule.In(colors...)},
type Scalar interface {
	~string | ~bool | Number
}

var (
	// String fails a value that isn't text, for a field of type any.
	String validation.Rule = check{name: "string", passes: func(f validation.Field) bool {
		_, ok := f.Value.(string)
		return ok
	}}
	// Alpha passes letters only.
	Alpha validation.Rule = matching("alpha", regexp.MustCompile(`^[\pL\pM]+$`))
	// AlphaNum passes letters and numbers.
	AlphaNum validation.Rule = matching("alpha_num", regexp.MustCompile(`^[\pL\pM\pN]+$`))
	// AlphaDash passes letters, numbers, dashes, and underscores.
	AlphaDash validation.Rule = matching("alpha_dash", regexp.MustCompile(`^[\pL\pM\pN_-]+$`))
	// ASCII passes text of ASCII characters only.
	ASCII validation.Rule = check{name: "ascii", passes: func(f validation.Field) bool {
		text, ok := f.Value.(string)
		return ok && !strings.ContainsFunc(text, func(r rune) bool { return r >= utf8.RuneSelf })
	}}
	// Lowercase passes text that is already lowercase.
	Lowercase validation.Rule = check{name: "lowercase", passes: func(f validation.Field) bool {
		text, ok := f.Value.(string)
		return ok && strings.ToLower(text) == text
	}}
	// Uppercase passes text that is already uppercase.
	Uppercase validation.Rule = check{name: "uppercase", passes: func(f validation.Field) bool {
		text, ok := f.Value.(string)
		return ok && strings.ToUpper(text) == text
	}}
	// Confirmed passes a field equal to its confirmation, the field whose
	// name adds _confirmation, as password_confirmation does for password.
	Confirmed validation.Rule = check{name: "confirmed", passes: func(f validation.Field) bool {
		return equal(f.Value, f.Other(f.Name()+"_confirmation").Value)
	}}
)

// In passes one of the values. A list passes when every item is one of them.
//
// The values may be the constants of an enum type. In compares each one as a
// request sends it: its MarshalText form if the type has one, otherwise its
// number or string. So In(StatusDraft, StatusPublished) on an int enum
// passes 0 and 1, whatever the type's String method returns. The values share
// one type, so spread a []string into In rather than a []any.
func In[T Scalar](values ...T) validation.Rule {
	allowed := texts(values)

	return check{name: "in", passes: func(f validation.Field) bool {
		return !f.Empty() && everyItem(f, func(item validation.Field) bool { return chosen(allowed, item) })
	}}
}

// NotIn passes none of the values. A list passes when none of its items is
// one of them.
func NotIn[T Scalar](values ...T) validation.Rule {
	forbidden := texts(values)

	return check{name: "not_in", passes: func(f validation.Field) bool {
		return everyItem(f, func(item validation.Field) bool { return !chosen(forbidden, item) })
	}}
}

// Same passes a field equal to another field.
func Same(other string) validation.Rule {
	return check{
		name:    "same",
		passes:  func(f validation.Field) bool { return equal(f.Value, f.Other(other).Value) },
		replace: otherLabel(other),
	}
}

// Different passes a field that differs from another field, or whose other
// field is missing.
func Different(other string) validation.Rule {
	return check{
		name: "different",
		passes: func(f validation.Field) bool {
			o := f.Other(other)
			return !o.Present || !equal(f.Value, o.Value)
		},
		replace: otherLabel(other),
	}
}

// StartsWith passes text that starts with one of the prefixes.
func StartsWith(prefixes ...string) validation.Rule {
	return affix("starts_with", prefixes, strings.HasPrefix, true)
}

// EndsWith passes text that ends with one of the suffixes.
func EndsWith(suffixes ...string) validation.Rule {
	return affix("ends_with", suffixes, strings.HasSuffix, true)
}

// DoesntStartWith passes text that starts with none of the prefixes.
func DoesntStartWith(prefixes ...string) validation.Rule {
	return affix("doesnt_start_with", prefixes, strings.HasPrefix, false)
}

// DoesntEndWith passes text that ends with none of the suffixes.
func DoesntEndWith(suffixes ...string) validation.Rule {
	return affix("doesnt_end_with", suffixes, strings.HasSuffix, false)
}

// Digits passes exactly n digits, such as a PIN.
func Digits(n int) validation.Rule {
	return digits("digits", map[string]string{"digits": strconv.Itoa(n)}, func(count int) bool { return count == n })
}

// DigitsBetween passes from min to max digits.
func DigitsBetween(min, max int) validation.Rule {
	return digits("digits_between", map[string]string{"min": strconv.Itoa(min), "max": strconv.Itoa(max)}, func(count int) bool {
		return count >= min && count <= max
	})
}

// MinDigits passes at least n digits.
func MinDigits(n int) validation.Rule {
	return digits("min_digits", map[string]string{"min": strconv.Itoa(n)}, func(count int) bool { return count >= n })
}

// MaxDigits passes at most n digits.
func MaxDigits(n int) validation.Rule {
	return digits("max_digits", map[string]string{"max": strconv.Itoa(n)}, func(count int) bool { return count <= n })
}

func matching(name string, pattern *regexp.Regexp) validation.Rule {
	return check{name: name, passes: func(f validation.Field) bool {
		text, ok := textOf(f)
		return ok && pattern.MatchString(text)
	}}
}

func affix(name string, affixes []string, has func(s, affix string) bool, want bool) validation.Rule {
	return check{
		name: name,
		passes: func(f validation.Field) bool {
			text, ok := textOf(f)
			return ok && slices.ContainsFunc(affixes, func(affix string) bool { return affix != "" && has(text, affix) }) == want
		},
		replace: fixed(map[string]string{"values": strings.Join(affixes, ", ")}),
	}
}

var allDigits = regexp.MustCompile(`^[0-9]+$`)

func digits(name string, replace map[string]string, count func(int) bool) validation.Rule {
	return check{
		name: name,
		passes: func(f validation.Field) bool {
			text, ok := textOf(f)
			return ok && allDigits.MatchString(text) && count(len(text))
		},
		replace: fixed(replace),
	}
}

// textOf returns a field's text: a string, or a number as a form writes it.
func textOf(f validation.Field) (string, bool) {
	switch f.Value.(type) {
	case string, float64, int64:
		return f.String(), true
	}

	return "", false
}

// equal compares two input values as the request sent them, so "1" and 1
// differ.
func equal(a, b any) bool {
	return reflect.DeepEqual(a, b)
}

// chosen reports whether a field's value is one of values. A bool is also
// one of "1" and "" for true and false, as a form's checkbox would send it.
func chosen(values []string, f validation.Field) bool {
	if truth, ok := f.Value.(bool); ok && slices.Contains(values, map[bool]string{true: "1", false: ""}[truth]) {
		return true
	}

	return slices.Contains(values, display(f))
}

func everyItem(f validation.Field, passes func(validation.Field) bool) bool {
	switch f.Value.(type) {
	case []any, map[string]any:
		return !slices.ContainsFunc(f.Items(), func(item validation.Field) bool { return !passes(item) })
	}

	return passes(f)
}

// texts returns values as a request sends them: in their MarshalText form,
// or else as their number, bool, or string, whatever their String methods
// say.
func texts[T Scalar](values []T) []string {
	texts := make([]string, len(values))
	for i, value := range values {
		if marshaler, ok := any(value).(encoding.TextMarshaler); ok {
			if text, err := marshaler.MarshalText(); err == nil {
				texts[i] = string(text)
				continue
			}
		}

		v := reflect.ValueOf(value)
		switch {
		case v.Kind() == reflect.String:
			texts[i] = v.String()
		case v.Kind() == reflect.Bool:
			texts[i] = strconv.FormatBool(v.Bool())
		case v.CanInt():
			texts[i] = strconv.FormatInt(v.Int(), 10)
		case v.CanUint():
			texts[i] = strconv.FormatUint(v.Uint(), 10)
		default:
			texts[i] = strconv.FormatFloat(v.Float(), 'f', -1, v.Type().Bits())
		}
	}

	return texts
}
