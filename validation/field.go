package validation

import (
	"cmp"
	"encoding"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"math"
	"math/big"
	"reflect"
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
)

// Kind classifies a field's value so size rules measure it appropriately:
// character count for [Text], numeric value for [Number], element count for
// [List], and kilobytes for [Upload].
type Kind int

const (
	// Unknown represents a field whose type and value have no size measure, such
	// as a bool.
	Unknown Kind = iota
	// Text represents a string field measured in Unicode characters.
	Text
	// Number represents an integer, float, or [numeric.Decimal] field measured
	// by its numeric value.
	Number
	// List represents a slice, array, or map field measured by its item count.
	List
	// Upload represents an uploaded [File] measured in kilobytes.
	Upload
)

func (k Kind) messageKey() string {
	switch k {
	case Number:
		return "numeric"
	case List:
		return "array"
	case Upload:
		return "file"
	}

	return "string"
}

// Field carries the path, value, and context of a single field being checked
// by a [Rule].
type Field struct {
	// Path is the field's dot-separated path in the input, such as "items.2.sku".
	Path string
	// Value is the raw value sent by the request: nil, string, float64, bool,
	// []any, map[string]any, or [File]. HTML forms send all scalar values as
	// strings, so a form number arrives here as a string.
	Value any
	// Present reports whether the request included the field, even with a null
	// value.
	Present bool

	segments   []string
	pointer    jsontext.Pointer
	relPattern string
	stars      []string
	// base holds the exact concrete path segments of the struct instance whose
	// Rules method checks the field (such as ["items", "2"]), or nil for the
	// root form.
	base []string
	typ  reflect.Type
	run  *run
}

// Kind returns the field's [Kind], inferred from the target Go struct field
// type or from f.Value when the target type does not specify one (such as an
// any field).
func (f Field) Kind() Kind {
	if kind := kindOfType(f.typ); kind != Unknown {
		return kind
	}

	switch f.Value.(type) {
	case string:
		return Text
	case float64, float32, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, numeric.Decimal:
		return Number
	case []any, map[string]any:
		return List
	case File:
		return Upload
	}

	return Unknown
}

var (
	stringType          = reflect.TypeFor[string]()
	timeType            = reflect.TypeFor[time.Time]()
	dateType            = reflect.TypeFor[date.Date]()
	decimalType         = reflect.TypeFor[numeric.Decimal]()
	textMarshalerType   = reflect.TypeFor[encoding.TextMarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// Type returns the unwrapped target Go type of the field, or nil when
// validating without a struct type or below an interface field.
func (f Field) Type() reflect.Type {
	return f.typ
}

// Bound returns the typed Go value bound into Input.Target for this field when
// Input.Target is set, the field is present and non-null, did not fail binding,
// and has a concrete (non-interface) Go type. Pointers and [Sometimes] wrappers
// are unwrapped.
func (f Field) Bound() (any, bool) {
	if f.run == nil || !f.Present || f.Value == nil {
		return nil, false
	}

	return f.run.boundAt(f.pathSegments(), f.pointer, f.typ)
}

func (r *run) boundAt(segments []string, ptr jsontext.Pointer, typ reflect.Type) (any, bool) {
	if !r.target.IsValid() || typ == nil || typ.Kind() == reflect.Interface {
		return nil, false
	}
	if ptr == "" && len(segments) > 0 {
		ptr = pointerOf(segments)
	}
	if ptr != "" && r.hasInvalidUnder(ptr) {
		return nil, false
	}

	v := r.target
	var dataNode any = r.data
	for _, seg := range segments {
		for {
			if !v.IsValid() {
				return nil, false
			}
			if v.Kind() == reflect.Pointer {
				if v.IsNil() {
					return nil, false
				}
				v = v.Elem()
				continue
			}
			if dot.Sometimes(v.Type()) {
				if !v.Field(1).Bool() {
					return nil, false
				}
				v = v.Field(0)
				continue
			}
			break
		}

		switch v.Kind() {
		case reflect.Struct:
			field, ok := fieldNamed(v.Type(), seg)
			if !ok {
				return nil, false
			}
			fv, err := v.FieldByIndexErr(field.Index)
			if err != nil {
				return nil, false
			}
			v = fv
		case reflect.Slice:
			if keys := keysOf(dataNode); len(keys) == v.Len() {
				i := slices.Index(keys, seg)
				if i < 0 {
					return nil, false
				}
				v = v.Index(i)
			} else {
				i, err := strconv.Atoi(seg)
				if err != nil || i < 0 || i >= v.Len() {
					return nil, false
				}
				v = v.Index(i)
			}
		case reflect.Array:
			if keys := keysOf(dataNode); len(keys) <= v.Len() && allIndexKeys(keys) {
				i := slices.Index(arrayKeys(keys, v.Len()), seg)
				if i < 0 {
					return nil, false
				}
				v = v.Index(i)
			} else {
				i, err := strconv.Atoi(seg)
				if err != nil || i < 0 || i >= v.Len() {
					return nil, false
				}
				v = v.Index(i)
			}
		case reflect.Map:
			if v.Type().Key().Kind() != reflect.String || v.IsNil() {
				return nil, false
			}
			mv := v.MapIndex(reflect.ValueOf(seg).Convert(v.Type().Key()))
			if !mv.IsValid() {
				return nil, false
			}
			v = mv
		default:
			return nil, false
		}
		dataNode, _ = childOf(dataNode, seg)
	}

	for {
		if !v.IsValid() {
			return nil, false
		}
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return nil, false
			}
			v = v.Elem()
			continue
		}
		if dot.Sometimes(v.Type()) {
			if !v.Field(1).Bool() {
				return nil, false
			}
			v = v.Field(0)
			continue
		}
		break
	}
	if v.Kind() == reflect.Interface {
		return nil, false
	}

	return v.Interface(), true
}

func kindOfType(t reflect.Type) Kind {
	if t == nil {
		return Unknown
	}
	if t == decimalType {
		return Number
	}

	switch t.Kind() {
	case reflect.String:
		return Text
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return Number
	case reflect.Slice, reflect.Array, reflect.Map:
		return List
	}

	return Unknown
}

// String returns the field's value as text: strings verbatim, numbers and
// booleans formatted as text, and an empty string for all other types.
func (f Field) String() string {
	switch value := f.Value.(type) {
	case string:
		return value
	case float64:
		return strconv.FormatFloat(value, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(value), 'f', -1, 32)
	case int:
		return strconv.FormatInt(int64(value), 10)
	case int8:
		return strconv.FormatInt(int64(value), 10)
	case int16:
		return strconv.FormatInt(int64(value), 10)
	case int32:
		return strconv.FormatInt(int64(value), 10)
	case int64:
		return strconv.FormatInt(value, 10)
	case uint:
		return strconv.FormatUint(uint64(value), 10)
	case uint8:
		return strconv.FormatUint(uint64(value), 10)
	case uint16:
		return strconv.FormatUint(uint64(value), 10)
	case uint32:
		return strconv.FormatUint(uint64(value), 10)
	case uint64:
		return strconv.FormatUint(value, 10)
	case numeric.Decimal:
		return value.String()
	case time.Time:
		return value.Format(time.RFC3339Nano)
	case date.Date:
		return value.String()
	case bool:
		return strconv.FormatBool(value)
	}

	return ""
}

// NumberText returns the original spelling of a submitted number when
// available, or [Field.String] otherwise.
func (f Field) NumberText() string {
	if _, number := f.Value.(float64); number && f.run != nil {
		if text, ok := f.run.numbers[f.pointer]; ok {
			return text
		}
	}

	return f.String()
}

// Number parses the field's value as a finite float64 from a JSON number or a
// numeric string such as "42.5". Non-finite floats (NaN, +Inf, -Inf) and
// strings such as "NaN", "Infinity", "1_000", or "0x1p10" return false.
func (f Field) Number() (float64, bool) {
	switch value := f.Value.(type) {
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return 0, false
		}
		return value, true
	case float32:
		v := float64(value)
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return v, true
	case int:
		return float64(value), true
	case int8:
		return float64(value), true
	case int16:
		return float64(value), true
	case int32:
		return float64(value), true
	case int64:
		return float64(value), true
	case uint:
		return float64(value), true
	case uint8:
		return float64(value), true
	case uint16:
		return float64(value), true
	case uint32:
		return float64(value), true
	case uint64:
		return float64(value), true
	case numeric.Decimal:
		return scalar.ParseFloat(value.String())
	case string:
		return scalar.ParseFloat(value)
	}

	return 0, false
}

// Size returns the field's size according to its [Kind]: Unicode characters
// for [Text], numeric value for [Number], element count for [List], or
// kilobytes for [Upload]. It returns false when f.Value does not match its
// kind, such as non-numeric text in a number field.
func (f Field) Size() (float64, bool) {
	switch f.Kind() {
	case Text:
		text, ok := f.Value.(string)
		return float64(utf8.RuneCountInString(text)), ok
	case Number:
		return f.Number()
	case List:
		switch value := f.Value.(type) {
		case []any:
			return float64(len(value)), true
		case map[string]any:
			return float64(len(value)), true
		}
	case Upload:
		if file, ok := f.File(); ok {
			return float64(file.Size()) / 1024, true
		}
	}

	return 0, false
}

// File returns the uploaded [File] held by the field and reports whether
// f.Value is a File.
func (f Field) File() (File, bool) {
	file, ok := f.Value.(File)

	return file, ok
}

// Empty reports whether the field is missing, null, whitespace-only text, or
// an empty slice or map. Zero numbers and false booleans are not empty.
func (f Field) Empty() bool {
	switch value := f.Value.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(value) == ""
	case []any:
		return len(value) == 0
	case map[string]any:
		return len(value) == 0
	}

	return false
}

// Items returns the child fields of a list or map field in order. For a
// fixed-size array field whose value is a list or index map with fewer items
// than the array's length, Items also includes the unsubmitted slots with
// Present false and Value nil.
func (f Field) Items() []Field {
	place, _ := walk(f.typ, "*")
	baseSegs := f.pathSegments()
	basePtr := f.pointer
	if basePtr == "" && len(baseSegs) > 0 {
		basePtr = pointerOf(baseSegs)
	}
	keys := keysOf(f.Value)
	if f.typ != nil && f.typ.Kind() == reflect.Array && isListNode(f.Value) && len(keys) < f.typ.Len() && allIndexKeys(keys) {
		keys = arrayKeys(keys, f.typ.Len())
	}
	items := make([]Field, len(keys))
	for i, key := range keys {
		value, present := childOf(f.Value, key)
		childSegs := append(baseSegs[:len(baseSegs):len(baseSegs)], key)
		items[i] = Field{
			Path:       f.Path + "." + key,
			Value:      value,
			Present:    present,
			segments:   childSegs,
			pointer:    basePtr.AppendToken(key),
			relPattern: f.relPattern + ".*",
			stars:      append(f.stars[:len(f.stars):len(f.stars)], key),
			base:       f.base,
			typ:        place.typ,
			run:        f.run,
		}
	}

	return items
}

// Other looks up a sibling field relative to the struct whose Rules method is
// currently running, such as a field used for comparison. Inside an OrderItem's
// own Rules method at "items.2.price", Other("cost") resolves to "items.2.cost".
func (f Field) Other(path string) Field {
	segments := strings.Split(path, ".")
	concrete := make([]string, 0, len(f.base)+len(segments))
	concrete = append(concrete, f.base...)
	concrete = append(concrete, segments...)
	ptr := pointerOf(concrete)

	other := Field{
		Path:       strings.Join(concrete, "."),
		segments:   concrete,
		pointer:    ptr,
		relPattern: path,
		stars:      f.stars,
		base:       f.base,
		run:        f.run,
	}
	if f.run != nil {
		other.Value, other.Present = lookupSegments(f.run.data, concrete)
		fromData := other.Present
		if (!other.Present || other.Value == nil) && len(f.run.defaults) > 0 {
			if defVal, ok := lookupSegments(f.run.defaults, concrete); ok {
				other.Value, other.Present = defVal, true
				fromData = false
			}
		}
		if dc := f.run.defaultCheck; dc != nil {
			dc.called = true
			if fromData || (other.Present && !isBlank(other.Value)) {
				dc.anyFound = true
			}
			if fromData && !slices.Contains(dc.submitted, other.Path) {
				dc.submitted = append(dc.submitted, other.Path)
			}
		}
		place, _ := walkSegments(f.run.root, concrete)
		other.typ = place.typ
	}

	return other
}

// Input returns the full input map, including uploaded files at their dot
// paths, so a rule can inspect fields outside the current nested struct (such
// as a top-level currency from inside an OrderItem rule).
func (f Field) Input() map[string]any {
	if f.run == nil {
		return nil
	}

	return f.run.data
}

// Name returns the field's path relative to the struct whose Rules method is
// checking it, matching the path format used by [Field.Other]. For example, a
// rule on an OrderItem at "items.2.quantity" sees "quantity".
func (f Field) Name() string {
	return cmp.Or(f.relPattern, f.Path)
}

func (f Field) pathSegments() []string {
	if len(f.segments) > 0 {
		return f.segments
	}
	if f.Path == "" {
		return nil
	}

	return strings.Split(f.Path, ".")
}

// Repeated reports whether another field matched by the same wildcard rule
// holds the same value, such as another entry of a slice validated with
// rule.Each(rule.Distinct). Inside a nested struct's Rules method, comparisons
// stay within that struct instance (so a track's artists compare only against
// that track's artists). Scalars compare by their string representation so "1"
// and 1 count as equal, while slices and maps compare structurally.
func (f Field) Repeated() bool {
	if f.run == nil {
		return false
	}

	var base jsontext.Pointer
	var start any = f.run.data
	var defStart any = f.run.defaults
	baseType := f.run.root
	if len(f.base) > 0 {
		base = pointerOf(f.base)
		start, _ = lookupSegments(f.run.data, f.base)
		defStart, _ = lookupSegments(f.run.defaults, f.base)
		place, _ := walkSegments(f.run.root, f.base)
		baseType = place.typ
	}
	pattern := f.relPattern

	key := repeatKey{base: base, pattern: pattern}
	counts, ok := f.run.counts[key]
	if !ok {
		counts = map[any]int{}
		for _, found := range expandScoped(start, defStart, baseType, nil, true, pattern) {
			fullSegs := found.segments
			if len(f.base) > 0 {
				fullSegs = append(slices.Clip(f.base), found.segments...)
			}
			if f.run.hasInvalidUnder(pointerOf(fullSegs)) {
				continue
			}
			val := found.value
			if isBlank(val) && len(f.run.defaults) > 0 {
				if defVal, ok := lookupSegments(f.run.defaults, fullSegs); ok && !isBlank(defVal) {
					val = defVal
				}
			}
			counts[f.run.samenessKey(fullSegs, val, f.typ)]++
		}
		f.run.counts[key] = counts
	}

	segs := f.pathSegments()
	if f.run.hasInvalidUnder(pointerOf(segs)) {
		return false
	}

	return counts[f.run.samenessKey(segs, f.Value, f.typ)] > 1
}

// hasInvalidUnder reports whether ptr, any ancestor of ptr, or any descendant
// under ptr failed binding, so unbound or partially unbound values are not
// treated as cleanly bound or hashed for distinctness.
func (r *run) hasInvalidUnder(ptr jsontext.Pointer) bool {
	if len(r.invalidInputs) == 0 {
		return false
	}
	if _, invalid := r.invalidInputs[ptr]; invalid {
		return true
	}
	s := string(ptr)
	prefix := s + "/"
	for p := range r.invalidInputs {
		ps := string(p)
		if strings.HasPrefix(ps, prefix) || (ps != "" && strings.HasPrefix(s, ps+"/")) {
			return true
		}
	}

	return false
}

type comparableBound struct {
	typ reflect.Type
	val any
}

// samenessKey returns a comparable key that two values share when Repeated
// counts them as the same. For concrete Go field types, values that bind to the
// same typed value (such as 1, "1", "01", and "+1" for int, true, "yes", "on",
// and "TRUE" for bool, or structs/slices/maps whose bound values match) share
// one key.
func (r *run) samenessKey(segments []string, value any, typ reflect.Type) any {
	if typ != nil && typ.Kind() != reflect.Interface && typ != stringType {
		ptr := pointerOf(segments)
		if bound, ok := r.boundAt(segments, ptr, typ); ok {
			if key, ok := boundSamenessKey(bound); ok {
				return key
			}
		}
	}
	if value == nil {
		return "="
	}
	if typ == nil || typ.Kind() == reflect.Interface || typ == stringType {
		return sameness(value)
	}

	switch value.(type) {
	case []any, map[string]any:
		return sameness(value)
	}

	ptr := pointerOf(segments)
	switch {
	case typ == timeType:
		switch v := value.(type) {
		case time.Time:
			if key, ok := boundSamenessKey(v); ok {
				return key
			}
		case string:
			if parsed, ok := datetime.Time(v); ok {
				if key, ok := boundSamenessKey(parsed); ok {
					return key
				}
			}
		}
	case typ == dateType:
		switch v := value.(type) {
		case date.Date:
			if key, ok := boundSamenessKey(v); ok {
				return key
			}
		case string:
			if parsed, ok := datetime.Date(v); ok {
				if key, ok := boundSamenessKey(date.Of(parsed)); ok {
					return key
				}
			}
		}
	case typ.Kind() == reflect.Bool:
		if b, ok := scalar.ParseBool(value); ok {
			return "B:" + strconv.FormatBool(b) + ";"
		}
	case typ == decimalType || (kindOfType(typ) == Number && !implementsTextMarshaler(typ)):
		if rat, ok := parseExactRat(value, r.numbers[ptr]); ok {
			return "N:" + rat.RatString() + ";"
		}
	case reflect.PointerTo(typ).Implements(textUnmarshalerType):
		var text string
		switch value.(type) {
		case string, float64, float32, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, numeric.Decimal:
			text = Field{Value: value, pointer: ptr, run: r}.NumberText()
		default:
			return sameness(value)
		}
		dst := reflect.New(typ)
		if dst.Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(text)) == nil {
			if key, ok := boundSamenessKey(dst.Elem().Interface()); ok {
				return key
			}
		}
	}

	return sameness(value)
}

func boundSamenessKey(bound any) (any, bool) {
	if key, ok := canonicalKey(bound); ok {
		return key, true
	}
	rv := reflect.ValueOf(bound)
	if rv.IsValid() && isSafelyComparableType(rv.Type()) {
		return comparableBound{typ: rv.Type(), val: bound}, true
	}

	return nil, false
}

func canonicalKey(bound any) (string, bool) {
	var b strings.Builder
	if !writeCanonicalKey(&b, reflect.ValueOf(bound), map[uintptr]bool{}) {
		return "", false
	}

	return b.String(), true
}

func writeCanonicalKey(b *strings.Builder, rv reflect.Value, seen map[uintptr]bool) bool {
	if !rv.IsValid() {
		b.WriteString("nil;")
		return true
	}

	for {
		switch rv.Kind() {
		case reflect.Pointer:
			if rv.IsNil() {
				b.WriteString("nil;")
				return true
			}
			ptr := rv.Pointer()
			if seen[ptr] {
				b.WriteString("cycle;")
				return true
			}
			seen[ptr] = true
			defer delete(seen, ptr)
			rv = rv.Elem()
			continue
		case reflect.Interface:
			if rv.IsNil() {
				b.WriteString("nil;")
				return true
			}
			rv = rv.Elem()
			continue
		}
		break
	}

	if dot.Sometimes(rv.Type()) {
		if !rv.Field(1).Bool() {
			b.WriteString("absent;")
			return true
		}
		b.WriteString("present(")
		if !writeCanonicalKey(b, rv.Field(0), seen) {
			return false
		}
		b.WriteString(");")
		return true
	}

	if rv.CanInterface() {
		switch v := rv.Interface().(type) {
		case time.Time:
			b.WriteString("T:")
			b.WriteString(v.UTC().Format(time.RFC3339Nano))
			b.WriteByte(';')
			return true
		case numeric.Decimal:
			b.WriteString("N:")
			if rat, ok := scalar.ParseRat(v.String()); ok {
				b.WriteString(rat.RatString())
			} else {
				b.WriteString(v.String())
			}
			b.WriteByte(';')
			return true
		}
		if tm, ok := textMarshalerOf(rv); ok {
			if text, err := tm.MarshalText(); err == nil {
				writeTagged(b, 'M', string(text))
				return true
			}
		}
	} else if t := rv.Type(); t == timeType || t == decimalType || t.Implements(textMarshalerType) || reflect.PointerTo(t).Implements(textMarshalerType) {
		if rv.IsZero() {
			b.WriteString("zero;")
			return true
		}
		return false
	}

	switch rv.Kind() {
	case reflect.Bool:
		b.WriteString("B:")
		b.WriteString(strconv.FormatBool(rv.Bool()))
		b.WriteByte(';')
	case reflect.String:
		writeTagged(b, 'S', rv.String())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		b.WriteString("N:")
		b.WriteString(strconv.FormatInt(rv.Int(), 10))
		b.WriteString("/1;")
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		b.WriteString("N:")
		b.WriteString(strconv.FormatUint(rv.Uint(), 10))
		b.WriteString("/1;")
	case reflect.Float32, reflect.Float64:
		text := strconv.FormatFloat(rv.Float(), 'g', -1, rv.Type().Bits())
		if rat, ok := scalar.ParseRat(text); ok {
			b.WriteString("N:")
			b.WriteString(rat.RatString())
			b.WriteByte(';')
		} else {
			writeTagged(b, 'F', text)
		}
	case reflect.Slice:
		if rv.IsNil() {
			b.WriteString("nil;")
			return true
		}
		return writeSequenceKey(b, rv, seen)
	case reflect.Array:
		return writeSequenceKey(b, rv, seen)
	case reflect.Map:
		if rv.IsNil() {
			b.WriteString("nil;")
			return true
		}
		type entry struct {
			key   string
			value reflect.Value
		}
		entries := make([]entry, 0, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			var kb strings.Builder
			if !writeCanonicalKey(&kb, iter.Key(), seen) {
				return false
			}
			entries = append(entries, entry{key: kb.String(), value: iter.Value()})
		}
		slices.SortFunc(entries, func(a, c entry) int { return strings.Compare(a.key, c.key) })
		b.WriteString("D:")
		b.WriteString(strconv.Itoa(len(entries)))
		b.WriteString(":{")
		for _, e := range entries {
			b.WriteString(e.key)
			b.WriteByte('=')
			if !writeCanonicalKey(b, e.value, seen) {
				return false
			}
		}
		b.WriteString("};")
	case reflect.Struct:
		t := rv.Type()
		b.WriteString("O:{")
		for i := range t.NumField() {
			f := t.Field(i)
			if f.Name == "_" {
				continue
			}
			writeTagged(b, 'K', strconv.Itoa(i)+":"+f.Name)
			b.WriteByte('=')
			if !writeCanonicalKey(b, rv.Field(i), seen) {
				return false
			}
		}
		b.WriteString("};")
	default:
		if rv.IsZero() {
			b.WriteString("zero;")
			return true
		}
		return false
	}

	return true
}

// isSafelyComparableType reports whether values of type t can be used as map
// keys without panicking or comparing by pointer/time-location/decimal-scale
// identity.
func isSafelyComparableType(t reflect.Type) bool {
	if t == timeType || t == decimalType {
		return false
	}
	switch t.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64,
		reflect.Complex64, reflect.Complex128,
		reflect.Chan, reflect.UnsafePointer:
		return true
	case reflect.Array:
		return isSafelyComparableType(t.Elem())
	case reflect.Struct:
		for i := range t.NumField() {
			if !isSafelyComparableType(t.Field(i).Type) {
				return false
			}
		}
		return true
	}

	return false
}

func writeSequenceKey(b *strings.Builder, rv reflect.Value, seen map[uintptr]bool) bool {
	b.WriteString("L:")
	b.WriteString(strconv.Itoa(rv.Len()))
	b.WriteString(":[")
	for i := range rv.Len() {
		if !writeCanonicalKey(b, rv.Index(i), seen) {
			return false
		}
	}
	b.WriteString("];")

	return true
}

func writeTagged(b *strings.Builder, tag byte, s string) {
	b.WriteByte(tag)
	b.WriteByte(':')
	b.WriteString(strconv.Itoa(len(s)))
	b.WriteByte(':')
	b.WriteString(s)
	b.WriteByte(';')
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

func parseExactRat(value any, numberText string) (*big.Rat, bool) {
	switch v := value.(type) {
	case int:
		return new(big.Rat).SetInt64(int64(v)), true
	case int8:
		return new(big.Rat).SetInt64(int64(v)), true
	case int16:
		return new(big.Rat).SetInt64(int64(v)), true
	case int32:
		return new(big.Rat).SetInt64(int64(v)), true
	case int64:
		return new(big.Rat).SetInt64(v), true
	case uint:
		return new(big.Rat).SetInt(new(big.Int).SetUint64(uint64(v))), true
	case uint8:
		return new(big.Rat).SetInt(new(big.Int).SetUint64(uint64(v))), true
	case uint16:
		return new(big.Rat).SetInt(new(big.Int).SetUint64(uint64(v))), true
	case uint32:
		return new(big.Rat).SetInt(new(big.Int).SetUint64(uint64(v))), true
	case uint64:
		return new(big.Rat).SetInt(new(big.Int).SetUint64(v)), true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, false
		}
		text := cmp.Or(numberText, strconv.FormatFloat(v, 'g', -1, 64))
		return scalar.ParseRat(text)
	case float32:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, false
		}
		return scalar.ParseRat(strconv.FormatFloat(f, 'g', -1, 32))
	case numeric.Decimal:
		return scalar.ParseRat(v.String())
	case string:
		return scalar.ParseRat(v)
	}

	return nil, false
}

// sameness returns a key that two values share when Repeated counts them as
// the same.
func sameness(value any) string {
	switch v := value.(type) {
	case time.Time:
		return "T:" + v.UTC().Format(time.RFC3339Nano) + ";"
	case date.Date:
		return "D:" + v.String() + ";"
	case []any, map[string]any:
		raw, _ := json.Marshal(value, json.Deterministic(true))
		return string(raw)
	}

	return "=" + Field{Value: value}.String()
}

// Label returns the human-readable field name used in error messages: the
// label set on the field (with its :index and :position filled in), or the
// field path converted to lowercase words (so "last_name" and "lastName"
// become "last name").
func (f Field) Label() string {
	var text string
	if f.run != nil {
		text = f.run.labelOf(f.Path, f.pathSegments())
	} else {
		text = defaultLabel(f.Path, f.pathSegments())
	}

	return replace(text, f.positions())
}

// Fail returns a [*Failure] with the given message template for use in custom
// [Rule] implementations. The message may contain :attribute for the field's
// label.
func (f Field) Fail(message string) error {
	return &Failure{Message: message}
}
