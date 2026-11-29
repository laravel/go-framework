package rule

import (
	"math"
	"math/big"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/validation"
)

var (
	// Numeric requires a finite number or a string that parses as one, useful
	// for fields typed as string or any.
	Numeric validation.Rule = check{name: "numeric", passes: func(f validation.Field) bool {
		_, ok := f.Number()
		return ok
	}}
	// Integer requires a whole number that fits in an int64, or a string
	// representation without leading zeros. For example, 42 and "-7" pass, while
	// "042" fails.
	Integer validation.Rule = check{name: "integer", passes: func(f validation.Field) bool {
		switch value := f.Value.(type) {
		case int64:
			return true
		case float64:
			return value == math.Trunc(value) && value >= math.MinInt64 && value < math.MaxInt64
		case string:
			text := strings.TrimSpace(value)
			_, err := strconv.ParseInt(text, 10, 64)
			digits := strings.TrimLeft(text, "+-")
			return err == nil && (digits == "0" || !strings.HasPrefix(digits, "0"))
		}
		return false
	}}
	// Boolean requires true, false, 1, 0, "1", or "0".
	Boolean validation.Rule = check{name: "boolean", passes: func(f validation.Field) bool {
		return f.Value != nil && slices.Contains([]string{"true", "false", "1", "0"}, f.String())
	}}
	// List requires an array or an object whose keys are consecutive integers
	// starting at 0.
	List validation.Rule = check{name: "list", passes: func(f validation.Field) bool {
		switch value := f.Value.(type) {
		case []any:
			return true
		case map[string]any:
			for i := range len(value) {
				if _, ok := value[strconv.Itoa(i)]; !ok {
					return false
				}
			}
			return true
		}
		return false
	}}
	// Distinct requires each element matched by a wildcard rule to be unique
	// within its list, such as "tags.*": {rule.Distinct}.
	Distinct validation.Rule = check{name: "distinct", passes: func(f validation.Field) bool {
		return !f.Repeated()
	}}
)

// Min requires a field's size to be at least n: Unicode characters for strings,
// numeric value for numbers, item count for slices and maps, or kilobytes for
// uploaded files.
func Min[T Number](n T) validation.Rule {
	limit := float64(n)

	return sized("min", map[string]string{"min": format(limit)}, func(size float64) bool { return size >= limit })
}

// Max requires a field's size to be at most n: Unicode characters for strings,
// numeric value for numbers, item count for slices and maps, or kilobytes for
// uploaded files.
func Max[T Number](n T) validation.Rule {
	limit := float64(n)

	return sized("max", map[string]string{"max": format(limit)}, func(size float64) bool { return size <= limit })
}

// Between requires a field's size to fall between min and max, inclusive.
func Between[T Number](min, max T) validation.Rule {
	low, high := float64(min), float64(max)

	return sized("between", map[string]string{"min": format(low), "max": format(high)}, func(size float64) bool {
		return size >= low && size <= high
	})
}

// Size requires a field's size to equal n exactly.
func Size[T Number](n T) validation.Rule {
	want := float64(n)

	return sized("size", map[string]string{"size": format(want)}, func(size float64) bool { return size == want })
}

// GT requires the field's size to be strictly greater than other's. Both
// fields must have the same [validation.Kind].
func GT(other string) validation.Rule {
	return compared("gt", other, func(size, limit float64) bool { return size > limit })
}

// GTE requires the field's size to be greater than or equal to other's. Both
// fields must have the same [validation.Kind].
func GTE(other string) validation.Rule {
	return compared("gte", other, func(size, limit float64) bool { return size >= limit })
}

// LT requires the field's size to be strictly less than other's. Both fields
// must have the same [validation.Kind].
func LT(other string) validation.Rule {
	return compared("lt", other, func(size, limit float64) bool { return size < limit })
}

// LTE requires the field's size to be less than or equal to other's. Both
// fields must have the same [validation.Kind].
func LTE(other string) validation.Rule {
	return compared("lte", other, func(size, limit float64) bool { return size <= limit })
}

var decimalPlaces = regexp.MustCompile(`^[+-]?\d*\.?(\d*)$`)

// Decimal requires a number with exactly places decimal digits as submitted,
// so Decimal(2) accepts "9.99" and rejects "9.9" and "9".
func Decimal(places int) validation.Rule {
	return decimal(strconv.Itoa(places), places, places)
}

// DecimalBetween requires a number with between min and max decimal digits,
// inclusive.
func DecimalBetween(min, max int) validation.Rule {
	return decimal(strconv.Itoa(min)+"-"+strconv.Itoa(max), min, max)
}

func decimal(places string, min, max int) validation.Rule {
	return check{
		name: "decimal",
		passes: func(f validation.Field) bool {
			if _, ok := f.Number(); !ok {
				return false
			}
			match := decimalPlaces.FindStringSubmatch(f.NumberText())
			return match != nil && len(match[1]) >= min && len(match[1]) <= max
		},
		replace: fixed(map[string]string{"decimal": places}),
	}
}

// MultipleOf requires a number that is an exact multiple of n using rational
// arithmetic, so 0.3 passes MultipleOf(0.1) and 9007199254740993 fails
// MultipleOf(2).
func MultipleOf[T Number](n T) validation.Rule {
	step, _ := new(big.Rat).SetString(format(float64(n)))

	return check{
		name: "multiple_of",
		passes: func(f validation.Field) bool {
			value, ok := f.Number()
			if !ok || step.Sign() == 0 {
				return false
			}
			return new(big.Rat).Quo(exact(f, value), step).IsInt()
		},
		replace: fixed(map[string]string{"value": format(float64(n))}),
	}
}

// Contains requires a list or map field to include every value in values.
//
// Values are matched against items as sent by the request, so Contains(1) does
// not match the string "1". Because HTML forms send all values as strings,
// pass string arguments such as Contains("1") for form submissions.
func Contains[T Scalar](values ...T) validation.Rule {
	wanted := texts(values)

	return check{name: "contains", passes: func(f validation.Field) bool {
		items := itemTexts[T](f)
		return items != nil && !slices.ContainsFunc(wanted, func(value string) bool { return !slices.Contains(items, value) })
	}, replace: fixed(map[string]string{"values": joined(wanted)})}
}

// DoesntContain requires a list or map field to contain none of values.
func DoesntContain[T Scalar](values ...T) validation.Rule {
	forbidden := texts(values)

	return check{name: "doesnt_contain", passes: func(f validation.Field) bool {
		items := itemTexts[T](f)
		return items != nil && !slices.ContainsFunc(forbidden, func(value string) bool { return slices.Contains(items, value) })
	}, replace: fixed(map[string]string{"values": joined(forbidden)})}
}

// AllowedKeys requires every key in a map or object field to appear in keys,
// such as restricting a settings payload to known options:
//
//	"preferences": {rule.AllowedKeys("theme", "locale")},
//
// Custom messages can reference the rejected keys using the :unexpected
// placeholder.
func AllowedKeys(keys ...string) validation.Rule {
	return check{
		name: "allowed_keys",
		passes: func(f validation.Field) bool {
			submitted, ok := keysOf(f)
			return ok && !slices.ContainsFunc(submitted, func(key string) bool { return !slices.Contains(keys, key) })
		},
		replace: func(f validation.Field) map[string]string {
			submitted, _ := keysOf(f)
			unexpected := slices.DeleteFunc(submitted, func(key string) bool { return slices.Contains(keys, key) })
			return map[string]string{"values": joined(keys), "unexpected": joined(unexpected)}
		},
	}
}

// RequiredKeys requires a map or object field to contain every key listed in
// keys. It does not require the field itself to be present, so combine it with
// [Required] when needed.
func RequiredKeys(keys ...string) validation.Rule {
	return check{
		name: "required_keys",
		passes: func(f validation.Field) bool {
			submitted, ok := keysOf(f)
			return ok && !slices.ContainsFunc(keys, func(key string) bool { return !slices.Contains(submitted, key) })
		},
		replace: fixed(map[string]string{"values": joined(keys)}),
	}
}

// keysOf returns the keys of a map or object field, or of a list's indexes.
func keysOf(f validation.Field) ([]string, bool) {
	if !isList(f) {
		return nil, false
	}

	var keys []string
	for _, item := range f.Items() {
		keys = append(keys, strings.TrimPrefix(item.Path, f.Path+"."))
	}

	return keys, true
}

func sized(name string, replace map[string]string, passes func(size float64) bool) validation.Rule {
	return check{
		name: name,
		passes: func(f validation.Field) bool {
			size, ok := f.Size()
			return ok && passes(size)
		},
		replace: fixed(replace),
	}
}

func compared(name, other string, passes func(size, limit float64) bool) validation.Rule {
	return check{
		name: name,
		passes: func(f validation.Field) bool {
			o := f.Other(other)
			size, ok := f.Size()
			limit, otherOK := o.Size()
			if !ok || !otherOK || o.Kind() != f.Kind() {
				return false
			}
			if f.Kind() == validation.Number {
				// Two numbers compare exactly, so 9007199254740993 sent
				// as text is greater than 9007199254740992.
				a, b := exact(f, size), exact(o, limit)
				return passes(float64(a.Cmp(b)), 0)
			}
			return passes(size, limit)
		},
		replace: func(f validation.Field) map[string]string {
			o := f.Other(other)
			if limit, ok := o.Size(); ok {
				// A number reads as the request sent it, such as 1e3.
				if o.Kind() == validation.Number {
					return map[string]string{"value": strings.TrimSpace(o.String())}
				}
				return map[string]string{"value": format(limit)}
			}
			return map[string]string{"value": o.Label()}
		},
	}
}

// exact reads a field's number from its original input when available.
func exact(f validation.Field, number float64) *big.Rat {
	switch value := f.Value.(type) {
	case int64:
		return new(big.Rat).SetInt64(value)
	case string, float64:
		if exact, ok := new(big.Rat).SetString(strings.TrimSpace(f.NumberText())); ok {
			return exact
		}
	}

	exact, _ := new(big.Rat).SetString(format(number))

	return exact
}

// itemTexts returns the items of a list field as [texts] writes values of
// T. When T is text, a number item has no text, so it matches no value.
func itemTexts[T Scalar](f validation.Field) []string {
	if !isList(f) {
		return nil
	}

	text := reflect.TypeFor[T]().Kind() == reflect.String
	items := []string{}
	for _, item := range f.Items() {
		switch item.Value.(type) {
		case nil, []any, map[string]any:
			continue
		case float64, int64:
			if text {
				continue
			}
		}
		items = append(items, item.String())
	}

	return items
}

func joined(values []string) string {
	return strings.Join(values, ", ")
}

// isList reports whether the request sent the field as a list or an object.
func isList(f validation.Field) bool {
	switch f.Value.(type) {
	case []any, map[string]any:
		return true
	}

	return false
}
