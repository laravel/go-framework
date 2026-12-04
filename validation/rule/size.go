package rule

import (
	"cmp"
	"math"
	"math/big"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/internal/scalar"
	"go.laravel.com/numeric"
	"go.laravel.com/validation"
)

var (
	// Numeric requires a finite number or a string that parses as one, useful
	// for fields typed as string or any.
	Numeric = Check{name: "numeric", passes: func(f validation.Field) bool {
		if _, ok := decimalOf(f); ok {
			return true
		}
		if _, ok := bigIntOf(f); ok {
			return true
		}
		_, ok := f.Number()
		return ok
	}}
	// Integer requires a whole number that fits in an int64 (or uint64 for an
	// unsigned field), or a string representation without leading zeros. For
	// example, 42 and "-7" pass, while "042" fails.
	Integer = Check{name: "integer", passes: func(f validation.Field) bool {
		unsigned := f.Type() != nil && isUnsignedKind(f.Type().Kind())
		switch value := f.Value.(type) {
		case int:
			return !unsigned || value >= 0
		case int8:
			return !unsigned || value >= 0
		case int16:
			return !unsigned || value >= 0
		case int32:
			return !unsigned || value >= 0
		case int64:
			return !unsigned || value >= 0
		case uint:
			return unsigned || uint64(value) <= math.MaxInt64
		case uint8, uint16, uint32:
			return true
		case uint64:
			return unsigned || value <= math.MaxInt64
		case numeric.Decimal:
			rat, ok := scalar.ParseRat(value.String())
			if !ok || !rat.IsInt() {
				return false
			}
			if unsigned {
				return rat.Sign() >= 0 && rat.Num().IsUint64()
			}
			return rat.Num().IsInt64()
		case big.Int:
			return !unsigned || value.Sign() >= 0
		case *big.Int:
			return value != nil && (!unsigned || value.Sign() >= 0)
		case float32:
			return isFloatInteger(f, float64(value), unsigned)
		case float64:
			return isFloatInteger(f, value, unsigned)
		case string:
			return isStringInteger(value, unsigned)
		default:
			if f.Value == nil {
				return false
			}
			rv := reflect.ValueOf(f.Value)
			switch {
			case rv.CanInt():
				return !unsigned || rv.Int() >= 0
			case rv.CanUint():
				return unsigned || rv.Uint() <= math.MaxInt64
			case rv.CanFloat():
				return isFloatInteger(f, rv.Float(), unsigned)
			case rv.Kind() == reflect.String:
				return isStringInteger(rv.String(), unsigned)
			}
		}
		return false
	}}
	// Boolean requires true, false, 1, 0, "1", or "0".
	Boolean = Check{name: "boolean", passes: func(f validation.Field) bool {
		return f.Value != nil && slices.Contains([]string{"true", "false", "1", "0"}, f.String())
	}}
	// List requires an array or an object whose keys are consecutive integers
	// starting at 0.
	List = Check{name: "list", passes: func(f validation.Field) bool {
		if !isList(f) {
			return false
		}
		if rv := reflect.ValueOf(f.Value); rv.Kind() == reflect.Map && rv.Type().Key().Kind() != reflect.String {
			return false
		}
		keys, ok := keysOf(f)
		if !ok {
			return false
		}
		for i, key := range keys {
			if key != strconv.Itoa(i) {
				return false
			}
		}
		return true
	}}
	// Distinct requires each element inside [Each] to be unique within its list
	// or map, such as rule.Field(&f.Tags, rule.Each(rule.Distinct)).
	Distinct = Check{name: "distinct", passes: func(f validation.Field) bool {
		return !f.Repeated()
	}}
)

// Min requires a field's size to be at least n: Unicode characters for strings,
// numeric value for numbers, item count for slices and maps, or kilobytes for
// uploaded files.
func Min[T Number](n T) Check {
	limit, text := exactNumber(n)
	limitF := float64(n)

	return sized("min", map[string]string{"min": text},
		func(size float64) bool { return size >= limitF },
		func(size *big.Rat) bool { return limit != nil && size.Cmp(limit) >= 0 },
	)
}

// Max requires a field's size to be at most n: Unicode characters for strings,
// numeric value for numbers, item count for slices and maps, or kilobytes for
// uploaded files.
func Max[T Number](n T) Check {
	limit, text := exactNumber(n)
	limitF := float64(n)

	return sized("max", map[string]string{"max": text},
		func(size float64) bool { return size <= limitF },
		func(size *big.Rat) bool { return limit != nil && size.Cmp(limit) <= 0 },
	)
}

// Between requires a field's size to fall between min and max, inclusive.
func Between[T Number](min, max T) Check {
	low, lowText := exactNumber(min)
	high, highText := exactNumber(max)
	lowF, highF := float64(min), float64(max)

	return sized("between", map[string]string{"min": lowText, "max": highText},
		func(size float64) bool { return size >= lowF && size <= highF },
		func(size *big.Rat) bool {
			return low != nil && high != nil && size.Cmp(low) >= 0 && size.Cmp(high) <= 0
		},
	)
}

// Size requires a field's size to equal n exactly.
func Size[T Number](n T) Check {
	want, text := exactNumber(n)
	wantF := float64(n)

	return sized("size", map[string]string{"size": text},
		func(size float64) bool { return size == wantF },
		func(size *big.Rat) bool { return want != nil && size.Cmp(want) == 0 },
	)
}

// GT requires the field's size to be strictly greater than the field pointed to
// by other. Both fields must have the same [validation.Kind].
func GT[F any](other *F) Check {
	return compared("gt", other, func(size, limit float64) bool { return size > limit })
}

// GTE requires the field's size to be greater than or equal to the field
// pointed to by other. Both fields must have the same [validation.Kind].
func GTE[F any](other *F) Check {
	return compared("gte", other, func(size, limit float64) bool { return size >= limit })
}

// LT requires the field's size to be strictly less than the field pointed to by
// other. Both fields must have the same [validation.Kind].
func LT[F any](other *F) Check {
	return compared("lt", other, func(size, limit float64) bool { return size < limit })
}

// LTE requires the field's size to be less than or equal to the field pointed
// to by other. Both fields must have the same [validation.Kind].
func LTE[F any](other *F) Check {
	return compared("lte", other, func(size, limit float64) bool { return size <= limit })
}

// GreaterThan requires a numeric field to be strictly greater than n, like
// Laravel's gt:0. Non-numeric values fail. Use [GT] to compare with another
// field.
func GreaterThan[T Number](n T) Check {
	return literal("gt", n, func(order int) bool { return order > 0 })
}

// GreaterThanOrEqualTo requires a numeric field to be greater than or equal to
// n, like Laravel's gte:0. Non-numeric values fail. Use [GTE] to compare with
// another field.
func GreaterThanOrEqualTo[T Number](n T) Check {
	return literal("gte", n, func(order int) bool { return order >= 0 })
}

// LessThan requires a numeric field to be strictly less than n, like Laravel's
// lt:100. Non-numeric values fail. Use [LT] to compare with another field.
func LessThan[T Number](n T) Check {
	return literal("lt", n, func(order int) bool { return order < 0 })
}

// LessThanOrEqualTo requires a numeric field to be less than or equal to n,
// like Laravel's lte:100. Non-numeric values fail. Use [LTE] to compare with
// another field.
func LessThanOrEqualTo[T Number](n T) Check {
	return literal("lte", n, func(order int) bool { return order <= 0 })
}

var decimalPlaces = regexp.MustCompile(`^[+-]?\d*\.?(\d*)$`)

// Decimal requires a number with exactly places decimal digits as submitted,
// so Decimal(2) accepts "9.99" and rejects "9.9" and "9".
func Decimal(places int) Check {
	return decimal(strconv.Itoa(places), places, places)
}

// DecimalBetween requires a number with between min and max decimal digits,
// inclusive.
func DecimalBetween(min, max int) Check {
	return decimal(strconv.Itoa(min)+"-"+strconv.Itoa(max), min, max)
}

func decimal(places string, min, max int) Check {
	return Check{
		name: "decimal",
		passes: func(f validation.Field) bool {
			if _, ok := decimalOf(f); !ok {
				if _, ok := bigIntOf(f); !ok {
					if _, ok := f.Number(); !ok {
						return false
					}
				}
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
func MultipleOf[T Number](n T) Check {
	step, text := exactNumber(n)

	return Check{
		name: "multiple_of",
		passes: func(f validation.Field) bool {
			if step == nil || step.Sign() == 0 {
				return false
			}
			var val *big.Rat
			if dec, ok := decimalOf(f); ok {
				val, _ = scalar.ParseRat(dec.String())
			} else if bi, ok := bigIntOf(f); ok {
				val = new(big.Rat).SetInt(bi)
			} else if value, ok := f.Number(); ok {
				val = exact(f, value)
			}
			return val != nil && new(big.Rat).Quo(val, step).IsInt()
		},
		replace: fixed(map[string]string{"value": text}),
	}
}

// Contains requires a list or map field to include every value in values.
//
// On typed collections (such as []int or []bool), values match against the
// bound element values so form strings such as "1" or "on" match 1 or true.
// On untyped fields (such as []any), values are matched as sent by the request.
func Contains[T Scalar](values ...T) Check {
	targets := scalarTargets(values)
	wanted := texts(values)

	return Check{name: "contains", passes: func(f validation.Field) bool {
		if !isList(f) {
			return false
		}
		items := f.Items()
		for _, target := range targets {
			if !slices.ContainsFunc(items, func(item validation.Field) bool {
				return matchesScalar(item, target, false)
			}) {
				return false
			}
		}
		return true
	}, replace: fixed(map[string]string{"values": joined(wanted)})}
}

// DoesntContain requires a list or map field to contain none of values.
func DoesntContain[T Scalar](values ...T) Check {
	targets := scalarTargets(values)
	forbidden := texts(values)

	return Check{name: "doesnt_contain", passes: func(f validation.Field) bool {
		if !isList(f) {
			return false
		}
		items := f.Items()
		for _, target := range targets {
			if slices.ContainsFunc(items, func(item validation.Field) bool {
				return matchesScalar(item, target, false)
			}) {
				return false
			}
		}
		return true
	}, replace: fixed(map[string]string{"values": joined(forbidden)})}
}

// AllowedKeys requires every key in a map or object field to appear in keys,
// such as restricting a settings payload to known options:
//
//	rule.Field(&f.Preferences, rule.AllowedKeys("theme", "locale"))
//
// Custom messages can reference the rejected keys using the :unexpected
// placeholder.
func AllowedKeys(keys ...string) Check {
	return Check{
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
func RequiredKeys(keys ...string) Check {
	return Check{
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
		if !item.Present {
			continue
		}
		keys = append(keys, strings.TrimPrefix(item.Path, f.Path+"."))
	}

	return keys, true
}

func decimalOf(f validation.Field) (numeric.Decimal, bool) {
	if bound, ok := f.Bound(); ok {
		dec, ok := bound.(numeric.Decimal)
		return dec, ok
	}
	dec, ok := f.Value.(numeric.Decimal)

	return dec, ok
}

func bigIntOf(f validation.Field) (*big.Int, bool) {
	if bound, ok := f.Bound(); ok {
		switch v := bound.(type) {
		case big.Int:
			return &v, true
		case *big.Int:
			return v, v != nil
		}
		return nil, false
	}
	switch v := f.Value.(type) {
	case big.Int:
		return &v, true
	case *big.Int:
		return v, v != nil
	}

	return nil, false
}

func isFloatInteger(f validation.Field, v float64, unsigned bool) bool {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return false
	}
	if text := f.NumberText(); text != "" {
		rat, ok := scalar.ParseRat(text)
		if !ok || !rat.IsInt() {
			return false
		}
		if unsigned {
			return rat.Sign() >= 0 && rat.Num().IsUint64()
		}
		return rat.Num().IsInt64()
	}
	if v != math.Trunc(v) {
		return false
	}
	if unsigned {
		return v >= 0 && v < float64(uint64(1)<<63)*2
	}

	return v >= math.MinInt64 && v < math.MaxInt64
}

func isStringInteger(value string, unsigned bool) bool {
	text := strings.TrimSpace(value)
	if text == "" {
		return false
	}
	digits := text
	if digits[0] == '+' || digits[0] == '-' {
		digits = digits[1:]
	}
	if digits == "" || (digits != "0" && digits[0] == '0') {
		return false
	}
	if unsigned {
		if text[0] == '-' {
			return digits == "0"
		}
		_, err := strconv.ParseUint(digits, 10, 64)
		return err == nil
	}
	_, err := strconv.ParseInt(text, 10, 64)

	return err == nil
}

func sized(name string, replace map[string]string, cmpFloat func(size float64) bool, cmpRat func(size *big.Rat) bool) Check {
	return Check{
		name: name,
		passes: func(f validation.Field) bool {
			if dec, ok := decimalOf(f); ok {
				val, ok := scalar.ParseRat(dec.String())
				return ok && cmpRat(val)
			}
			if bi, ok := bigIntOf(f); ok {
				return cmpRat(new(big.Rat).SetInt(bi))
			}
			size, ok := f.Size()
			if !ok {
				return false
			}
			if f.Kind() == validation.Number {
				val := exact(f, size)
				return val != nil && cmpRat(val)
			}
			return cmpFloat(size)
		},
		replace: fixed(replace),
	}
}

func exactNumber[T Number](n T) (*big.Rat, string) {
	v := reflect.ValueOf(n)
	switch {
	case v.CanInt():
		i := v.Int()
		return new(big.Rat).SetInt64(i), strconv.FormatInt(i, 10)
	case v.CanUint():
		u := v.Uint()
		return new(big.Rat).SetInt(new(big.Int).SetUint64(u)), strconv.FormatUint(u, 10)
	default:
		f := v.Float()
		text := strconv.FormatFloat(f, 'f', -1, v.Type().Bits())
		rat, _ := scalar.ParseRat(strconv.FormatFloat(f, 'g', -1, v.Type().Bits()))
		return rat, text
	}
}

func literal[T Number](name string, n T, passes func(order int) bool) Check {
	limit, text := exactNumber(n)

	return Check{
		name: name,
		passes: func(f validation.Field) bool {
			var val *big.Rat
			if dec, ok := decimalOf(f); ok {
				val, _ = scalar.ParseRat(dec.String())
			} else if bi, ok := bigIntOf(f); ok {
				val = new(big.Rat).SetInt(bi)
			} else if value, ok := f.Number(); ok {
				val = exact(f, value)
			}
			return val != nil && limit != nil && passes(val.Cmp(limit))
		},
		replace: fixed(map[string]string{"value": text}),
	}
}

func compared(name string, other any, passes func(size, limit float64) bool) Check {
	return Check{
		name:     name,
		otherPtr: other,
		passesRef: func(f validation.Field, otherPath string) bool {
			o := f.Other(otherPath)
			if o.Kind() != f.Kind() {
				return false
			}
			if f.Kind() == validation.Number {
				da, okA := decimalOf(f)
				db, okB := decimalOf(o)
				if okA && okB {
					return passes(float64(da.Cmp(db)), 0)
				}
				var a, b *big.Rat
				if okA {
					a, _ = scalar.ParseRat(da.String())
				} else if bi, ok := bigIntOf(f); ok {
					a = new(big.Rat).SetInt(bi)
				} else if size, ok := f.Number(); ok {
					a = exact(f, size)
				}
				if okB {
					b, _ = scalar.ParseRat(db.String())
				} else if bi, ok := bigIntOf(o); ok {
					b = new(big.Rat).SetInt(bi)
				} else if limit, ok := o.Number(); ok {
					b = exact(o, limit)
				}
				return a != nil && b != nil && passes(float64(a.Cmp(b)), 0)
			}
			size, ok := f.Size()
			limit, otherOK := o.Size()
			if !ok || !otherOK {
				return false
			}
			return passes(size, limit)
		},
		replaceRef: func(f validation.Field, otherPath string) map[string]string {
			o := f.Other(otherPath)
			if dec, ok := decimalOf(o); ok {
				return map[string]string{"value": cmp.Or(strings.TrimSpace(o.NumberText()), dec.String())}
			}
			if bi, ok := bigIntOf(o); ok {
				return map[string]string{"value": cmp.Or(strings.TrimSpace(o.NumberText()), bi.String())}
			}
			if limit, ok := o.Size(); ok {
				// A number reads as the request sent it, such as 1e3.
				if o.Kind() == validation.Number {
					return map[string]string{"value": strings.TrimSpace(o.NumberText())}
				}
				return map[string]string{"value": format(limit)}
			}
			return map[string]string{"value": o.Label()}
		},
	}
}

// exact reads a field's number as a bounded rational. For bound float32 and
// float64 fields, it uses the rounded float value actually bound to the field
// so inputs that round to the limit (such as 0.99999999999999999 into float64
// or 1e-50 into float32) cannot bypass LT/GT/Max/Min/Between/Size.
func exact(f validation.Field, number float64) *big.Rat {
	if bound, ok := f.Bound(); ok {
		switch v := bound.(type) {
		case numeric.Decimal:
			rat, _ := scalar.ParseRat(v.String())
			return rat
		case big.Int:
			return new(big.Rat).SetInt(&v)
		case *big.Int:
			if v != nil {
				return new(big.Rat).SetInt(v)
			}
			return nil
		}
		rv := reflect.ValueOf(bound)
		switch {
		case rv.CanFloat():
			fv := rv.Float()
			if math.IsNaN(fv) || math.IsInf(fv, 0) {
				return nil
			}
			rat, _ := scalar.ParseRat(strconv.FormatFloat(fv, 'g', -1, rv.Type().Bits()))
			return rat
		case rv.CanInt():
			return new(big.Rat).SetInt64(rv.Int())
		case rv.CanUint():
			return new(big.Rat).SetInt(new(big.Int).SetUint64(rv.Uint()))
		}
	}

	switch value := f.Value.(type) {
	case int:
		return new(big.Rat).SetInt64(int64(value))
	case int8:
		return new(big.Rat).SetInt64(int64(value))
	case int16:
		return new(big.Rat).SetInt64(int64(value))
	case int32:
		return new(big.Rat).SetInt64(int64(value))
	case int64:
		return new(big.Rat).SetInt64(value)
	case uint:
		return new(big.Rat).SetInt(new(big.Int).SetUint64(uint64(value)))
	case uint8:
		return new(big.Rat).SetInt(new(big.Int).SetUint64(uint64(value)))
	case uint16:
		return new(big.Rat).SetInt(new(big.Int).SetUint64(uint64(value)))
	case uint32:
		return new(big.Rat).SetInt(new(big.Int).SetUint64(uint64(value)))
	case uint64:
		return new(big.Rat).SetInt(new(big.Int).SetUint64(value))
	case numeric.Decimal:
		rat, _ := scalar.ParseRat(value.String())
		return rat
	case big.Int:
		return new(big.Rat).SetInt(&value)
	case *big.Int:
		if value != nil {
			return new(big.Rat).SetInt(value)
		}
		return nil
	case float32:
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return nil
		}
		rat, _ := scalar.ParseRat(strconv.FormatFloat(float64(value), 'g', -1, 32))
		return rat
	case string, float64:
		if rat, ok := scalar.ParseRat(f.NumberText()); ok {
			return rat
		}
		return nil
	}
	if rv := reflect.ValueOf(f.Value); rv.IsValid() && rv.Kind() == reflect.String {
		if rat, ok := scalar.ParseRat(f.NumberText()); ok {
			return rat
		}
		return nil
	}

	if math.IsNaN(number) || math.IsInf(number, 0) {
		return nil
	}
	rat, _ := scalar.ParseRat(strconv.FormatFloat(number, 'g', -1, 64))

	return rat
}

func isUnsignedKind(k reflect.Kind) bool {
	switch k {
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	}

	return false
}

func joined(values []string) string {
	return strings.Join(values, ", ")
}

// isList reports whether the field holds a slice, array, or map value.
func isList(f validation.Field) bool {
	if f.Value == nil {
		return false
	}
	switch f.Value.(type) {
	case []any, map[string]any:
		return true
	}
	switch reflect.TypeOf(f.Value).Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		return true
	}

	return false
}
