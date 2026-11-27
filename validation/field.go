package validation

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"math"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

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

	segments []string
	pointer  jsontext.Pointer
	pattern  string
	stars    []string
	// scope is the pattern of the struct whose rules check the field, such
	// as items.* for an OrderItem's rules, or "" for the form's own.
	scope string
	typ   reflect.Type
	run   *run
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
	case float64, int64:
		return Number
	case []any, map[string]any:
		return List
	case File:
		return Upload
	}

	return Unknown
}

var decimalType = reflect.TypeFor[numeric.Decimal]()

func kindOfType(t reflect.Type) Kind {
	if t == nil {
		return Unknown
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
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
// numeric string such as "42.5". Strings such as "NaN" or "Infinity" return
// false.
func (f Field) Number() (float64, bool) {
	switch value := f.Value.(type) {
	case float64:
		return value, true
	case int64:
		return float64(value), true
	case string:
		number, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		return number, err == nil && !math.IsNaN(number) && !math.IsInf(number, 0)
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
	var typ reflect.Type
	if f.typ != nil {
		place, _ := walk(f.typ, "*")
		typ = place.typ
	}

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
			Path:     f.Path + "." + key,
			Value:    value,
			Present:  true,
			segments: childSegs,
			pointer:  basePtr.AppendToken(key),
			pattern:  f.pattern + ".*",
			stars:    append(f.stars[:len(f.stars):len(f.stars)], key),
			scope:    f.scope,
			typ:      typ,
			run:      f.run,
		}
	}

	return items
}

// Other looks up a sibling field relative to the struct whose Rules method is
// currently running, such as a field used for comparison. Each * segment in
// path expands to the same index or key as in f.Path: from "items.2.price",
// Other("items.*.cost") resolves to "items.2.cost", and inside an OrderItem's
// own Rules method, Other("cost") resolves to "items.2.cost".
func (f Field) Other(path string) Field {
	stars := f.stars[min(strings.Count(f.scope, "*"), len(f.stars)):]
	segments := strings.Split(path, ".")
	for i, segment := range segments {
		if segment == "*" && len(stars) > 0 {
			segments[i], stars = stars[0], stars[1:]
		}
	}
	base := f.baseSegments()
	concrete := make([]string, 0, len(base)+len(segments))
	concrete = append(concrete, base...)
	concrete = append(concrete, segments...)
	ptr := pointerOf(concrete)

	other := Field{
		Path:     strings.Join(concrete, "."),
		segments: concrete,
		pointer:  ptr,
		pattern:  join(f.scope, path),
		stars:    f.stars,
		scope:    f.scope,
		run:      f.run,
	}
	if f.run != nil {
		other.Value, other.Present = lookupSegments(f.run.data, concrete)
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
// rule on an OrderItem at "items.2.quantity" sees "quantity", whereas a rule
// on the root form for "items.*.quantity" sees "items.*.quantity".
func (f Field) Name() string {
	if f.pattern != "" {
		if f.scope == "" {
			return f.pattern
		}
		return strings.TrimPrefix(f.pattern, f.scope+".")
	}
	if f.scope == "" {
		return f.Path
	}

	return strings.Join(f.pathSegments()[len(f.baseSegments()):], ".")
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

// baseSegments returns the exact path segments of the struct whose Rules
// method checks the field, such as ["items", "2"] for an OrderItem's rule at
// items.2.quantity, or nil for the form's own rules.
func (f Field) baseSegments() []string {
	if f.scope == "" {
		return nil
	}
	segments := f.pathSegments()
	n := strings.Count(f.scope, ".") + 1
	if n > len(segments) {
		return segments
	}

	return segments[:n]
}

// Repeated reports whether another field matched by the same wildcard rule key
// holds the same value, such as another "items.*.sku" entry matching
// "items.2.sku". Inside a nested struct's Rules method, comparisons stay
// within that struct instance (so a track's "artists.*" compares only against
// that track's artists). Scalars compare by their string representation so "1"
// and 1 count as equal, while slices and maps compare structurally.
func (f Field) Repeated() bool {
	if f.run == nil {
		return false
	}

	var base jsontext.Pointer
	var start any = f.run.data
	pattern := f.pattern
	if f.scope != "" {
		baseSegs := f.baseSegments()
		base = pointerOf(baseSegs)
		start, _ = lookupSegments(f.run.data, baseSegs)
		pattern = strings.TrimPrefix(f.pattern, f.scope+".")
	}

	key := repeatKey{base: base, pattern: pattern}
	counts, ok := f.run.counts[key]
	if !ok {
		counts = map[string]int{}
		for _, found := range expandFrom(start, pattern) {
			counts[sameness(found.value)]++
		}
		f.run.counts[key] = counts
	}

	return counts[sameness(f.Value)] > 1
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
// matching entry from [Labels], with its :index and :position filled in, or
// the field path converted to lowercase words (so "last_name" and
// "lastName" become "last name").
func (f Field) Label() string {
	var labels Labels
	var keys []string
	if f.run != nil {
		labels = f.run.labels
		keys = f.run.sortedLabelKeys()
	}

	return replace(labels.of(f.Path, f.pathSegments(), keys), f.positions())
}

// Fail returns a [*Failure] with the given message template for use in custom
// [Rule] implementations. The message may contain :attribute for the field's
// label.
func (f Field) Fail(message string) error {
	return &Failure{Message: message}
}
