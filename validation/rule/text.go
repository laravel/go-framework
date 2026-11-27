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

// Scalar constrains values compared by rules such as [In], [NotIn], [Contains],
// and [RequiredIf]: strings, booleans, numbers, or defined types with one of
// those underlying types (such as enum types). Every argument in a single call
// must share one type, so pass a typed slice such as []string rather than
// []any:
//
//	colors := []string{"gray", "red"}
//	"color": {rule.Required, rule.In(colors...)},
type Scalar interface {
	~string | ~bool | Number
}

var (
	// String requires the field's value to be a string, useful for fields typed
	// as any.
	String validation.Rule = check{name: "string", passes: func(f validation.Field) bool {
		_, ok := f.Value.(string)
		return ok
	}}
	// Alpha requires text containing only Unicode letters and marks.
	Alpha validation.Rule = matching("alpha", regexp.MustCompile(`^[\pL\pM]+$`))
	// AlphaNum requires text containing only Unicode letters, marks, and digits.
	AlphaNum validation.Rule = matching("alpha_num", regexp.MustCompile(`^[\pL\pM\pN]+$`))
	// AlphaDash requires text containing only Unicode letters, marks, digits,
	// hyphens, and underscores.
	AlphaDash validation.Rule = matching("alpha_dash", regexp.MustCompile(`^[\pL\pM\pN_-]+$`))
	// ASCII requires text containing only 7-bit ASCII characters.
	ASCII validation.Rule = check{name: "ascii", passes: func(f validation.Field) bool {
		text, ok := f.Value.(string)
		return ok && !strings.ContainsFunc(text, func(r rune) bool { return r >= utf8.RuneSelf })
	}}
	// Lowercase requires text that equals its lowercase form.
	Lowercase validation.Rule = check{name: "lowercase", passes: func(f validation.Field) bool {
		text, ok := f.Value.(string)
		return ok && strings.ToLower(text) == text
	}}
	// Uppercase requires text that equals its uppercase form.
	Uppercase validation.Rule = check{name: "uppercase", passes: func(f validation.Field) bool {
		text, ok := f.Value.(string)
		return ok && strings.ToUpper(text) == text
	}}
	// Confirmed requires the field to match a sibling field named with a
	// "_confirmation" suffix, such as "password_confirmation" for "password".
	Confirmed validation.Rule = check{name: "confirmed", passes: func(f validation.Field) bool {
		return equal(f.Value, f.Other(f.Name()+"_confirmation").Value)
	}}
)

// In requires the field to equal one of values. For a list or map field, every
// element must equal one of values.
//
// Enum constants work directly: In compares each value using its MarshalText
// output if it implements [encoding.TextMarshaler], or its underlying number,
// boolean, or string otherwise. For example, In(StatusDraft, StatusPublished)
// on an int enum accepts 0 and 1 regardless of any String method. All arguments
// must share one type, so pass a typed slice such as []string rather than
// []any.
func In[T Scalar](values ...T) validation.Rule {
	allowed := texts(values)

	return check{name: "in", passes: func(f validation.Field) bool {
		return !f.Empty() && everyItem(f, func(item validation.Field) bool { return chosen(allowed, item) })
	}}
}

// NotIn requires the field not to equal any of values. For a list or map
// field, none of its elements may equal any of values.
func NotIn[T Scalar](values ...T) validation.Rule {
	forbidden := texts(values)

	return check{name: "not_in", passes: func(f validation.Field) bool {
		return everyItem(f, func(item validation.Field) bool { return !chosen(forbidden, item) })
	}}
}

// Same requires the field to equal other.
func Same(other string) validation.Rule {
	return check{
		name:    "same",
		passes:  func(f validation.Field) bool { return equal(f.Value, f.Other(other).Value) },
		replace: otherLabel(other),
	}
}

// Different requires the field to differ from other, or passes if other is
// absent.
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

// StartsWith requires text that begins with at least one of prefixes.
func StartsWith(prefixes ...string) validation.Rule {
	return affix("starts_with", prefixes, strings.HasPrefix, true)
}

// EndsWith requires text that ends with at least one of suffixes.
func EndsWith(suffixes ...string) validation.Rule {
	return affix("ends_with", suffixes, strings.HasSuffix, true)
}

// DoesntStartWith requires text that begins with none of prefixes.
func DoesntStartWith(prefixes ...string) validation.Rule {
	return affix("doesnt_start_with", prefixes, strings.HasPrefix, false)
}

// DoesntEndWith requires text that ends with none of suffixes.
func DoesntEndWith(suffixes ...string) validation.Rule {
	return affix("doesnt_end_with", suffixes, strings.HasSuffix, false)
}

// Digits requires a value consisting of exactly n ASCII digits, such as a PIN.
func Digits(n int) validation.Rule {
	return digits("digits", map[string]string{"digits": strconv.Itoa(n)}, func(count int) bool { return count == n })
}

// DigitsBetween requires a value consisting of between min and max ASCII
// digits, inclusive.
func DigitsBetween(min, max int) validation.Rule {
	return digits("digits_between", map[string]string{"min": strconv.Itoa(min), "max": strconv.Itoa(max)}, func(count int) bool {
		return count >= min && count <= max
	})
}

// MinDigits requires a value consisting of at least n ASCII digits.
func MinDigits(n int) validation.Rule {
	return digits("min_digits", map[string]string{"min": strconv.Itoa(n)}, func(count int) bool { return count >= n })
}

// MaxDigits requires a value consisting of at most n ASCII digits.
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
	switch value := f.Value.(type) {
	case nil, []any, map[string]any:
		return false
	case bool:
		if slices.Contains(values, map[bool]string{true: "1", false: ""}[value]) {
			return true
		}
	}

	return slices.Contains(values, f.String())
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
