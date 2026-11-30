package rule

import (
	"encoding"
	"math/big"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.laravel.com/date"
	"go.laravel.com/internal/datetime"
	"go.laravel.com/internal/dot"
	"go.laravel.com/internal/scalar"
	"go.laravel.com/numeric"
	"go.laravel.com/validation"
)

// Scalar constrains values compared by rules such as [In], [NotIn], and
// [Contains]: strings, booleans, numbers, or defined types with one of those
// underlying types (such as enum types). Every argument in a single call must
// share one type, so pass a typed slice such as []string rather than []any:
//
//	colors := []string{"gray", "red"}
//	rule.Field(&f.Color, rule.Required, rule.In(colors...))
type Scalar interface {
	~string | ~bool | Number
}

var (
	// String requires the field's value to be a string, useful for fields typed
	// as any.
	String = Check{name: "string", passes: func(f validation.Field) bool {
		_, ok := f.Value.(string)
		return ok
	}}
	// Alpha requires text containing only Unicode letters and marks.
	Alpha = matching("alpha", regexp.MustCompile(`^[\pL\pM]+$`))
	// AlphaNum requires text containing only Unicode letters, marks, and digits.
	AlphaNum = matching("alpha_num", regexp.MustCompile(`^[\pL\pM\pN]+$`))
	// AlphaDash requires text containing only Unicode letters, marks, digits,
	// hyphens, and underscores.
	AlphaDash = matching("alpha_dash", regexp.MustCompile(`^[\pL\pM\pN_-]+$`))
	// ASCII requires text containing only 7-bit ASCII characters.
	ASCII = Check{name: "ascii", passes: func(f validation.Field) bool {
		text, ok := f.Value.(string)
		return ok && !strings.ContainsFunc(text, func(r rune) bool { return r >= utf8.RuneSelf })
	}}
	// Lowercase requires text that equals its lowercase form.
	Lowercase = Check{name: "lowercase", passes: func(f validation.Field) bool {
		text, ok := f.Value.(string)
		return ok && strings.ToLower(text) == text
	}}
	// Uppercase requires text that equals its uppercase form.
	Uppercase = Check{name: "uppercase", passes: func(f validation.Field) bool {
		text, ok := f.Value.(string)
		return ok && strings.ToUpper(text) == text
	}}
	// Confirmed requires the field to match a sibling field named with a
	// "_confirmation" suffix, such as "password_confirmation" for "password".
	Confirmed = Check{name: "confirmed", passes: func(f validation.Field) bool {
		return equalFields(f, f.Other(f.Name()+"_confirmation"))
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
func In[T Scalar](values ...T) Check {
	allowed := scalarTargets(values)

	return Check{name: "in", passes: func(f validation.Field) bool {
		return !f.Empty() && everyItem(f, func(item validation.Field) bool { return chosen(allowed, item) })
	}}
}

// NotIn requires the field not to equal any of values. For a list or map
// field, none of its elements may equal any of values.
func NotIn[T Scalar](values ...T) Check {
	forbidden := scalarTargets(values)

	return Check{name: "not_in", passes: func(f validation.Field) bool {
		return everyItem(f, func(item validation.Field) bool { return !chosen(forbidden, item) })
	}}
}

// Same requires the field to equal the field pointed to by other.
func Same[F any](other *F) Check {
	return Check{
		name:     "same",
		otherPtr: other,
		passesRef: func(f validation.Field, otherPath string) bool {
			return equalFields(f, f.Other(otherPath))
		},
		replaceRef: otherLabelRef,
	}
}

// Different requires the field to differ from the field pointed to by other, or
// passes if other is absent.
func Different[F any](other *F) Check {
	return Check{
		name:     "different",
		otherPtr: other,
		passesRef: func(f validation.Field, otherPath string) bool {
			o := f.Other(otherPath)
			return !o.Present || !equalFields(f, o)
		},
		replaceRef: otherLabelRef,
	}
}

// StartsWith requires text that begins with at least one of prefixes.
func StartsWith(prefixes ...string) Check {
	return affix("starts_with", prefixes, strings.HasPrefix, true)
}

// EndsWith requires text that ends with at least one of suffixes.
func EndsWith(suffixes ...string) Check {
	return affix("ends_with", suffixes, strings.HasSuffix, true)
}

// DoesntStartWith requires text that begins with none of prefixes.
func DoesntStartWith(prefixes ...string) Check {
	return affix("doesnt_start_with", prefixes, strings.HasPrefix, false)
}

// DoesntEndWith requires text that ends with none of suffixes.
func DoesntEndWith(suffixes ...string) Check {
	return affix("doesnt_end_with", suffixes, strings.HasSuffix, false)
}

// Digits requires a value consisting of exactly n ASCII digits, such as a PIN.
func Digits(n int) Check {
	return digits("digits", map[string]string{"digits": strconv.Itoa(n)}, func(count int) bool { return count == n })
}

// DigitsBetween requires a value consisting of between min and max ASCII
// digits, inclusive.
func DigitsBetween(min, max int) Check {
	return digits("digits_between", map[string]string{"min": strconv.Itoa(min), "max": strconv.Itoa(max)}, func(count int) bool {
		return count >= min && count <= max
	})
}

// MinDigits requires a value consisting of at least n ASCII digits.
func MinDigits(n int) Check {
	return digits("min_digits", map[string]string{"min": strconv.Itoa(n)}, func(count int) bool { return count >= n })
}

// MaxDigits requires a value consisting of at most n ASCII digits.
func MaxDigits(n int) Check {
	return digits("max_digits", map[string]string{"max": strconv.Itoa(n)}, func(count int) bool { return count <= n })
}

func matching(name string, pattern *regexp.Regexp) Check {
	return Check{name: name, passes: func(f validation.Field) bool {
		text, ok := textOf(f)
		return ok && pattern.MatchString(text)
	}}
}

func affix(name string, affixes []string, has func(s, affix string) bool, want bool) Check {
	return Check{
		name: name,
		passes: func(f validation.Field) bool {
			text, ok := textOf(f)
			return ok && slices.ContainsFunc(affixes, func(affix string) bool { return affix != "" && has(text, affix) }) == want
		},
		replace: fixed(map[string]string{"values": strings.Join(affixes, ", ")}),
	}
}

var allDigits = regexp.MustCompile(`^[0-9]+$`)

func digits(name string, replace map[string]string, count func(int) bool) Check {
	return Check{
		name: name,
		passes: func(f validation.Field) bool {
			text, ok := textOf(f)
			return ok && allDigits.MatchString(text) && count(len(text))
		},
		replace: fixed(replace),
	}
}

// textOf returns a field's text: a string, or a number as submitted.
func textOf(f validation.Field) (string, bool) {
	switch f.Value.(type) {
	case string, float64, float32, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, numeric.Decimal:
		return f.NumberText(), true
	}

	return "", false
}

var (
	timeType            = reflect.TypeFor[time.Time]()
	dateType            = reflect.TypeFor[date.Date]()
	decimalType         = reflect.TypeFor[numeric.Decimal]()
	textMarshalerType   = reflect.TypeFor[encoding.TextMarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

type scalarTarget struct {
	text     string
	rat      *big.Rat
	isString bool
	isBool   bool
	boolVal  bool
	invalid  bool
}

func scalarTargets[T Scalar](values []T) []scalarTarget {
	out := make([]scalarTarget, len(values))
	for i, value := range values {
		v := reflect.ValueOf(value)
		if marshaler, ok := textMarshalerOf(v); ok {
			if text, err := marshaler.MarshalText(); err == nil {
				out[i] = scalarTarget{text: string(text)}
			} else {
				out[i] = scalarTarget{invalid: true}
			}
			continue
		}

		switch {
		case v.Kind() == reflect.String:
			out[i] = scalarTarget{text: v.String(), isString: true}
		case v.Kind() == reflect.Bool:
			b := v.Bool()
			out[i] = scalarTarget{text: strconv.FormatBool(b), isBool: true, boolVal: b}
		case v.CanInt():
			n := v.Int()
			out[i] = scalarTarget{text: strconv.FormatInt(n, 10), rat: new(big.Rat).SetInt64(n)}
		case v.CanUint():
			n := v.Uint()
			out[i] = scalarTarget{text: strconv.FormatUint(n, 10), rat: new(big.Rat).SetInt(new(big.Int).SetUint64(n))}
		default:
			text := strconv.FormatFloat(v.Float(), 'f', -1, v.Type().Bits())
			rat, _ := scalar.ParseRat(strconv.FormatFloat(v.Float(), 'g', -1, v.Type().Bits()))
			out[i] = scalarTarget{text: text, rat: rat}
		}
	}

	return out
}

func unmarshalTextField(f validation.Field) (any, bool) {
	typ := f.Type()
	if typ == nil || typ.Kind() == reflect.Interface || typ == decimalType {
		return nil, false
	}
	switch typ {
	case timeType:
		switch v := f.Value.(type) {
		case time.Time:
			return v, true
		case string:
			if parsed, ok := datetime.Time(v); ok {
				return parsed, true
			}
		}
		return nil, false
	case dateType:
		switch v := f.Value.(type) {
		case date.Date:
			return v, true
		case string:
			if parsed, ok := datetime.Date(v); ok {
				return date.Of(parsed), true
			}
		}
		return nil, false
	}
	if !reflect.PointerTo(typ).Implements(textUnmarshalerType) {
		return nil, false
	}
	text, ok := textOf(f)
	if !ok {
		return nil, false
	}
	dst := reflect.New(typ)
	if dst.Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(text)) != nil {
		return nil, false
	}

	return dst.Elem().Interface(), true
}

func matchesBoundScalar(bound any, f validation.Field, target scalarTarget, allowCheckbox bool) (matched, handled bool) {
	switch v := bound.(type) {
	case numeric.Decimal:
		if fr, ok := scalar.ParseRat(v.String()); ok {
			if target.rat != nil {
				return fr.Cmp(target.rat) == 0, true
			}
			if tr, ok := scalar.ParseRat(target.text); ok {
				return fr.Cmp(tr) == 0, true
			}
		}
		return v.String() == target.text, true
	case time.Time:
		if parsed, ok := datetime.Time(target.text); ok {
			return v.Equal(parsed), true
		}
		return f.String() == target.text, true
	}

	rv := reflect.ValueOf(bound)
	if tm, ok := textMarshalerOf(rv); ok {
		text, err := tm.MarshalText()
		return err == nil && string(text) == target.text, true
	}

	switch {
	case rv.Kind() == reflect.Bool:
		b := rv.Bool()
		if target.isBool {
			return b == target.boolVal, true
		}
		if target.text == strconv.FormatBool(b) {
			return true, true
		}
		return allowCheckbox && target.text == map[bool]string{true: "1", false: ""}[b], true
	case rv.Kind() == reflect.String:
		return rv.String() == target.text, true
	case rv.CanInt(), rv.CanUint(), rv.CanFloat():
		if br := boundRat(rv); br != nil {
			if target.rat != nil {
				return br.Cmp(target.rat) == 0, true
			}
			if tr, ok := scalar.ParseRat(target.text); ok {
				return br.Cmp(tr) == 0, true
			}
		}
		return canonicalNumberString(rv) == target.text, true
	}

	return false, false
}

// matchesScalar reports whether f's value matches target. For concrete Go field
// types, comparisons use the bound (or coerced) typed value so form strings and
// non-canonical spellings cannot bypass membership checks.
func matchesScalar(f validation.Field, target scalarTarget, allowCheckbox bool) bool {
	if target.invalid {
		return false
	}
	switch f.Value.(type) {
	case nil, []any, map[string]any:
		return false
	}

	if bound, ok := f.Bound(); ok {
		if matched, handled := matchesBoundScalar(bound, f, target, allowCheckbox); handled {
			return matched
		}
	} else if unmarshaled, ok := unmarshalTextField(f); ok {
		if matched, handled := matchesBoundScalar(unmarshaled, f, target, allowCheckbox); handled {
			return matched
		}
	} else if _, isTime := f.Value.(time.Time); isTime {
		if matched, handled := matchesBoundScalar(f.Value, f, target, allowCheckbox); handled {
			return matched
		}
	} else if _, isDate := f.Value.(date.Date); isDate {
		if matched, handled := matchesBoundScalar(f.Value, f, target, allowCheckbox); handled {
			return matched
		}
	}

	if typ := f.Type(); typ != nil && typ.Kind() != reflect.Interface {
		switch {
		case typ.Kind() == reflect.Bool:
			if b, ok := scalar.ParseBool(f.Value); ok {
				if target.isBool {
					return b == target.boolVal
				}
				if target.text == strconv.FormatBool(b) {
					return true
				}
				return allowCheckbox && target.text == map[bool]string{true: "1", false: ""}[b]
			}
		case typ == decimalType || (f.Kind() == validation.Number && !implementsTextMarshaler(typ)):
			var fr *big.Rat
			if dec, ok := decimalOf(f); ok {
				fr, _ = scalar.ParseRat(dec.String())
			} else if n, ok := f.Number(); ok {
				fr = exact(f, n)
			}
			if fr != nil {
				if target.rat != nil {
					return fr.Cmp(target.rat) == 0
				}
				if tr, ok := scalar.ParseRat(target.text); ok {
					return fr.Cmp(tr) == 0
				}
			}
		case typ.Kind() == reflect.String && !implementsTextMarshaler(typ):
			text, ok := f.Value.(string)
			return ok && text == target.text
		}
	}

	if !allowCheckbox {
		if target.isString {
			switch f.Value.(type) {
			case float64, float32, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, numeric.Decimal:
				return false
			}
		}
		return f.String() == target.text
	}

	if b, ok := f.Value.(bool); ok {
		if target.text == map[bool]string{true: "1", false: ""}[b] {
			return true
		}
	}

	return f.String() == target.text
}

// equalFields compares two fields for Same, Different, and Confirmed. Concrete
// Go field types compare by their bound (or coerced) values so 42, "42", "042",
// and "+42" are equal for integer fields, and true, "yes", "on", and "TRUE" are
// equal for boolean fields. Untyped any fields compare as sent by the request.
func equalFields(a, b validation.Field) bool {
	if !a.Present || !b.Present {
		return !a.Present && !b.Present
	}
	if a.Value == nil || b.Value == nil {
		return a.Value == nil && b.Value == nil
	}

	ab, aOK := a.Bound()
	if !aOK {
		ab, aOK = unmarshalTextField(a)
	}
	bb, bOK := b.Bound()
	if !bOK {
		bb, bOK = unmarshalTextField(b)
	}
	if aOK && bOK {
		return equalBoundValues(ab, bb)
	}

	at, bt := a.Type(), b.Type()
	if at != nil && bt != nil && at.Kind() != reflect.Interface && bt.Kind() != reflect.Interface {
		switch {
		case at.Kind() == reflect.Bool && bt.Kind() == reflect.Bool:
			if ba, okA := scalar.ParseBool(a.Value); okA {
				if bb, okB := scalar.ParseBool(b.Value); okB {
					return ba == bb
				}
			}
		case isNumericField(a) && isNumericField(b):
			da, okDecA := decimalOf(a)
			db, okDecB := decimalOf(b)
			if okDecA && okDecB {
				return da.Equal(db)
			}
			var ra, rb *big.Rat
			if okDecA {
				ra, _ = scalar.ParseRat(da.String())
			} else if na, okA := a.Number(); okA {
				ra = exact(a, na)
			}
			if okDecB {
				rb, _ = scalar.ParseRat(db.String())
			} else if nb, okB := b.Number(); okB {
				rb = exact(b, nb)
			}
			if ra != nil && rb != nil {
				return ra.Cmp(rb) == 0
			}
		case at == reflect.TypeFor[time.Time]() && bt == reflect.TypeFor[time.Time]():
			if ta, okA := instant(a.Value); okA {
				if tb, okB := instant(b.Value); okB {
					return ta.Equal(tb)
				}
			}
		}
	}

	if ta, okA := a.Value.(time.Time); okA {
		if tb, okB := b.Value.(time.Time); okB {
			return ta.Equal(tb)
		}
	}

	return reflect.DeepEqual(a.Value, b.Value)
}

type seenPair struct {
	a, b uintptr
	typ  reflect.Type
}

func equalBoundValues(a, b any) bool {
	return equalBoundReflect(reflect.ValueOf(a), reflect.ValueOf(b), map[seenPair]bool{})
}

func equalBoundReflect(av, bv reflect.Value, seen map[seenPair]bool) bool {
	for av.IsValid() && av.Kind() == reflect.Interface {
		if av.IsNil() {
			av = reflect.Value{}
			break
		}
		av = av.Elem()
	}
	for bv.IsValid() && bv.Kind() == reflect.Interface {
		if bv.IsNil() {
			bv = reflect.Value{}
			break
		}
		bv = bv.Elem()
	}
	if !av.IsValid() || !bv.IsValid() {
		return av.IsValid() == bv.IsValid()
	}

	if av.Kind() == reflect.Pointer || bv.Kind() == reflect.Pointer {
		if av.Kind() == reflect.Pointer && bv.Kind() == reflect.Pointer {
			if av.IsNil() || bv.IsNil() {
				return av.IsNil() && bv.IsNil()
			}
			if av.Type() == bv.Type() {
				key := seenPair{a: av.Pointer(), b: bv.Pointer(), typ: av.Type()}
				if seen[key] {
					return true
				}
				seen[key] = true
			}
			return equalBoundReflect(av.Elem(), bv.Elem(), seen)
		}
		if av.Kind() == reflect.Pointer {
			if av.IsNil() {
				return false
			}
			return equalBoundReflect(av.Elem(), bv, seen)
		}
		if bv.IsNil() {
			return false
		}
		return equalBoundReflect(av, bv.Elem(), seen)
	}

	if dot.Sometimes(av.Type()) && dot.Sometimes(bv.Type()) {
		ap, bp := av.Field(1).Bool(), bv.Field(1).Bool()
		if ap != bp {
			return false
		}
		if !ap {
			return true
		}
		return equalBoundReflect(av.Field(0), bv.Field(0), seen)
	}

	if av.CanInterface() && bv.CanInterface() {
		ai, bi := av.Interface(), bv.Interface()
		if ta, ok := ai.(time.Time); ok {
			if tb, ok := bi.(time.Time); ok {
				return ta.Equal(tb)
			}
		}
		if da, ok := ai.(numeric.Decimal); ok {
			if db, ok := bi.(numeric.Decimal); ok {
				return da.Equal(db)
			}
		}
		if ra, okA := numericRat(ai); okA {
			if rb, okB := numericRat(bi); okB {
				return ra.Cmp(rb) == 0
			}
		}
		if av.Type() == bv.Type() {
			if ta, okA := textMarshalerOf(av); okA {
				if tb, okB := textMarshalerOf(bv); okB {
					ab, errA := ta.MarshalText()
					bb, errB := tb.MarshalText()
					if errA == nil && errB == nil {
						return string(ab) == string(bb)
					}
				}
			}
		}
	}

	switch av.Kind() {
	case reflect.Bool:
		return bv.Kind() == reflect.Bool && av.Bool() == bv.Bool()
	case reflect.String:
		if bv.Kind() != reflect.String {
			return false
		}
		_, aMarshaler := textMarshalerOf(av)
		_, bMarshaler := textMarshalerOf(bv)
		if !aMarshaler && !bMarshaler {
			return av.String() == bv.String()
		}
	case reflect.Slice:
		if bv.Kind() != reflect.Slice || av.IsNil() != bv.IsNil() || av.Len() != bv.Len() {
			return false
		}
		for i := range av.Len() {
			if !equalBoundReflect(av.Index(i), bv.Index(i), seen) {
				return false
			}
		}
		return true
	case reflect.Array:
		if bv.Kind() != reflect.Array || av.Len() != bv.Len() {
			return false
		}
		for i := range av.Len() {
			if !equalBoundReflect(av.Index(i), bv.Index(i), seen) {
				return false
			}
		}
		return true
	case reflect.Map:
		if bv.Kind() != reflect.Map || av.Type().Key() != bv.Type().Key() || av.IsNil() != bv.IsNil() || av.Len() != bv.Len() {
			return false
		}
		iter := av.MapRange()
		for iter.Next() {
			mv := bv.MapIndex(iter.Key())
			if !mv.IsValid() || !equalBoundReflect(iter.Value(), mv, seen) {
				return false
			}
		}
		return true
	case reflect.Struct:
		if bv.Kind() != reflect.Struct || av.Type() != bv.Type() {
			return false
		}
		t := av.Type()
		unexported := false
		for i := range t.NumField() {
			if !t.Field(i).IsExported() {
				unexported = true
				continue
			}
			if !equalBoundReflect(av.Field(i), bv.Field(i), seen) {
				return false
			}
		}
		if !unexported {
			return true
		}
		if !av.CanInterface() || !bv.CanInterface() {
			return false
		}
		return reflect.DeepEqual(unexportedOnly(av), unexportedOnly(bv))
	}

	if av.CanInterface() && bv.CanInterface() {
		return reflect.DeepEqual(av.Interface(), bv.Interface())
	}

	return false
}

func unexportedOnly(v reflect.Value) any {
	cp := reflect.New(v.Type()).Elem()
	cp.Set(v)
	t := v.Type()
	for i := range t.NumField() {
		if t.Field(i).IsExported() {
			cp.Field(i).SetZero()
		}
	}

	return cp.Interface()
}

func implementsTextMarshaler(t reflect.Type) bool {
	return t != nil && (t.Implements(textMarshalerType) || reflect.PointerTo(t).Implements(textMarshalerType))
}

func textMarshalerOf(rv reflect.Value) (encoding.TextMarshaler, bool) {
	if !rv.IsValid() || !rv.CanInterface() || (rv.Kind() == reflect.Pointer && rv.IsNil()) {
		return nil, false
	}
	if tm, ok := rv.Interface().(encoding.TextMarshaler); ok {
		return tm, true
	}
	if rv.CanAddr() && rv.Addr().CanInterface() {
		if tm, ok := rv.Addr().Interface().(encoding.TextMarshaler); ok {
			return tm, true
		}
	}
	if reflect.PointerTo(rv.Type()).Implements(textMarshalerType) {
		cp := reflect.New(rv.Type())
		cp.Elem().Set(rv)
		return cp.Interface().(encoding.TextMarshaler), true
	}

	return nil, false
}

func isNumericField(f validation.Field) bool {
	t := f.Type()
	if t == nil {
		return false
	}

	return t == decimalType || (f.Kind() == validation.Number && !implementsTextMarshaler(t))
}

func numericRat(v any) (*big.Rat, bool) {
	if dec, ok := v.(numeric.Decimal); ok {
		return scalar.ParseRat(dec.String())
	}
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return nil, false
	}
	if _, ok := textMarshalerOf(rv); ok {
		return nil, false
	}
	rat := boundRat(rv)

	return rat, rat != nil
}

func boundRat(rv reflect.Value) *big.Rat {
	switch {
	case rv.CanInt():
		return new(big.Rat).SetInt64(rv.Int())
	case rv.CanUint():
		return new(big.Rat).SetInt(new(big.Int).SetUint64(rv.Uint()))
	case rv.CanFloat():
		text := strconv.FormatFloat(rv.Float(), 'g', -1, rv.Type().Bits())
		rat, _ := scalar.ParseRat(text)
		return rat
	}

	return nil
}

func canonicalNumberString(rv reflect.Value) string {
	switch {
	case rv.CanInt():
		return strconv.FormatInt(rv.Int(), 10)
	case rv.CanUint():
		return strconv.FormatUint(rv.Uint(), 10)
	case rv.CanFloat():
		return strconv.FormatFloat(rv.Float(), 'f', -1, rv.Type().Bits())
	}

	return ""
}

// chosen reports whether a field's value matches any target in values.
func chosen(values []scalarTarget, f validation.Field) bool {
	return slices.ContainsFunc(values, func(target scalarTarget) bool {
		return matchesScalar(f, target, true)
	})
}

func everyItem(f validation.Field, passes func(validation.Field) bool) bool {
	if isList(f) {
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
		v := reflect.ValueOf(value)
		if marshaler, ok := textMarshalerOf(v); ok {
			if text, err := marshaler.MarshalText(); err == nil {
				texts[i] = string(text)
				continue
			}
		}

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
