package validation

import (
	"cmp"
	"encoding"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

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
	case float64, int64, uint64:
		return Number
	case []any, map[string]any:
		return List
	case File:
		return Upload
	}

	return Unknown
}

var (
	decimalType       = reflect.TypeFor[numeric.Decimal]()
	textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()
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
			if keys := keysOf(dataNode); len(keys) > 0 && len(keys) <= v.Len() {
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
	case int64:
		return strconv.FormatInt(value, 10)
	case uint64:
		return strconv.FormatUint(value, 10)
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
// numeric string such as "42.5". Strings such as "NaN", "Infinity", "1_000",
// or "0x1p10" return false.
func (f Field) Number() (float64, bool) {
	switch value := f.Value.(type) {
	case float64:
		return value, true
	case int64:
		return float64(value), true
	case uint64:
		return float64(value), true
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

// Items returns the child fields of a list or map field in order.
func (f Field) Items() []Field {
	place, _ := walk(f.typ, "*")
	baseSegs := f.pathSegments()
	basePtr := f.pointer
	if basePtr == "" && len(baseSegs) > 0 {
		basePtr = pointerOf(baseSegs)
	}
	keys := keysOf(f.Value)
	items := make([]Field, len(keys))
	for i, key := range keys {
		value, _ := childOf(f.Value, key)
		childSegs := append(baseSegs[:len(baseSegs):len(baseSegs)], key)
		items[i] = Field{
			Path:       f.Path + "." + key,
			Value:      value,
			Present:    true,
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
		if (!other.Present || other.Value == nil) && len(f.run.defaults) > 0 {
			if defVal, ok := lookupSegments(f.run.defaults, concrete); ok {
				other.Value, other.Present = defVal, true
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
	if len(f.base) > 0 {
		base = pointerOf(f.base)
		start, _ = lookupSegments(f.run.data, f.base)
	}
	pattern := f.relPattern

	key := repeatKey{base: base, pattern: pattern}
	counts, ok := f.run.counts[key]
	if !ok {
		counts = map[string]int{}
		for _, found := range expand(start, pattern) {
			fullSegs := found.segments
			if len(f.base) > 0 {
				fullSegs = append(slices.Clip(f.base), found.segments...)
			}
			if f.run.hasInvalidUnder(pointerOf(fullSegs)) {
				continue
			}
			counts[f.run.samenessKey(fullSegs, found.value, f.typ)]++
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

// samenessKey returns a key that two values share when Repeated counts them as
// the same. For concrete Go field types, values that bind to the same typed
// value (such as 1, "1", "01", and "+1" for int, true, "yes", "on", and "TRUE"
// for bool, or structs/slices/maps whose bound values match) share one key.
func (r *run) samenessKey(segments []string, value any, typ reflect.Type) string {
	if value == nil {
		return "="
	}
	if typ == nil || typ.Kind() == reflect.Interface {
		return sameness(value)
	}
	if typ.Kind() == reflect.String && !typ.Implements(textMarshalerType) {
		return sameness(value)
	}

	ptr := pointerOf(segments)
	if bound, ok := r.boundAt(segments, ptr, typ); ok {
		return canonicalKey(bound)
	}

	switch value.(type) {
	case []any, map[string]any:
		return sameness(value)
	}

	switch {
	case typ.Kind() == reflect.Bool:
		if b, ok := scalar.ParseBool(value); ok {
			return "B:" + strconv.FormatBool(b) + ";"
		}
	case typ == decimalType || (kindOfType(typ) == Number && !typ.Implements(textMarshalerType)):
		if rat, ok := parseExactRat(value, r.numbers[ptr]); ok {
			return "N:" + rat.RatString() + ";"
		}
	}

	return sameness(value)
}

func canonicalKey(bound any) string {
	var b strings.Builder
	writeCanonicalKey(&b, reflect.ValueOf(bound), map[uintptr]bool{})

	return b.String()
}

func writeCanonicalKey(b *strings.Builder, rv reflect.Value, seen map[uintptr]bool) {
	if !rv.IsValid() {
		b.WriteString("nil;")
		return
	}

	for {
		switch rv.Kind() {
		case reflect.Pointer:
			if rv.IsNil() {
				b.WriteString("nil;")
				return
			}
			ptr := rv.Pointer()
			if seen[ptr] {
				b.WriteString("cycle;")
				return
			}
			seen[ptr] = true
			defer delete(seen, ptr)
			rv = rv.Elem()
			continue
		case reflect.Interface:
			if rv.IsNil() {
				b.WriteString("nil;")
				return
			}
			rv = rv.Elem()
			continue
		}
		break
	}

	if dot.Sometimes(rv.Type()) {
		if !rv.Field(1).Bool() {
			b.WriteString("absent;")
			return
		}
		b.WriteString("present(")
		writeCanonicalKey(b, rv.Field(0), seen)
		b.WriteString(");")
		return
	}

	if rv.CanInterface() {
		switch v := rv.Interface().(type) {
		case time.Time:
			b.WriteString("T:")
			b.WriteString(v.UTC().Format(time.RFC3339Nano))
			b.WriteByte(';')
			return
		case numeric.Decimal:
			b.WriteString("N:")
			if rat, ok := scalar.ParseRat(v.String()); ok {
				b.WriteString(rat.RatString())
			} else {
				b.WriteString(v.String())
			}
			b.WriteByte(';')
			return
		}
		if tm, ok := textMarshalerOf(rv); ok {
			if text, err := tm.MarshalText(); err == nil {
				writeTagged(b, 'M', string(text))
				return
			}
		}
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
			return
		}
		writeSequenceKey(b, rv, seen)
	case reflect.Array:
		writeSequenceKey(b, rv, seen)
	case reflect.Map:
		if rv.IsNil() {
			b.WriteString("nil;")
			return
		}
		type entry struct {
			key   string
			value reflect.Value
		}
		entries := make([]entry, 0, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			var kb strings.Builder
			writeCanonicalKey(&kb, iter.Key(), seen)
			entries = append(entries, entry{key: kb.String(), value: iter.Value()})
		}
		slices.SortFunc(entries, func(a, c entry) int { return strings.Compare(a.key, c.key) })
		b.WriteString("D:")
		b.WriteString(strconv.Itoa(len(entries)))
		b.WriteString(":{")
		for _, e := range entries {
			b.WriteString(e.key)
			b.WriteByte('=')
			writeCanonicalKey(b, e.value, seen)
		}
		b.WriteString("};")
	case reflect.Struct:
		t := rv.Type()
		b.WriteString("O:{")
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			writeTagged(b, 'K', f.Name)
			b.WriteByte('=')
			writeCanonicalKey(b, rv.Field(i), seen)
		}
		b.WriteString("};")
	default:
		if rv.CanInterface() {
			writeTagged(b, 'X', sameness(rv.Interface()))
		} else {
			b.WriteString("unknown;")
		}
	}
}

func writeSequenceKey(b *strings.Builder, rv reflect.Value, seen map[uintptr]bool) {
	b.WriteString("L:")
	b.WriteString(strconv.Itoa(rv.Len()))
	b.WriteString(":[")
	for i := range rv.Len() {
		writeCanonicalKey(b, rv.Index(i), seen)
	}
	b.WriteString("];")
}

func writeTagged(b *strings.Builder, tag byte, s string) {
	b.WriteByte(tag)
	b.WriteByte(':')
	b.WriteString(strconv.Itoa(len(s)))
	b.WriteByte(':')
	b.WriteString(s)
	b.WriteByte(';')
}

func textMarshalerOf(rv reflect.Value) (encoding.TextMarshaler, bool) {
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
	case int64:
		return new(big.Rat).SetInt64(v), true
	case uint64:
		return new(big.Rat).SetInt(new(big.Int).SetUint64(v)), true
	case float64:
		text := cmp.Or(numberText, strconv.FormatFloat(v, 'g', -1, 64))
		return scalar.ParseRat(text)
	case string:
		return scalar.ParseRat(v)
	}

	return nil, false
}

// sameness returns a key that two values share when Repeated counts them as
// the same.
func sameness(value any) string {
	switch value.(type) {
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
