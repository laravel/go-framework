package validation

import (
	"encoding/json/v2"
	"math"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.laravel.com/numeric"
)

// A Kind is what a field holds, which decides how size rules measure it:
// characters for text, the value for a number, items for a list, and
// kilobytes for an upload.
type Kind int

const (
	// Unknown is a field whose type and value say nothing about its size,
	// such as a bool.
	Unknown Kind = iota
	// Text is a string.
	Text
	// Number is an integer, a float, or a numeric.Decimal.
	Number
	// List is a slice, an array, or a map.
	List
	// Upload is an uploaded file.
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

// A Field is the field a rule checks.
type Field struct {
	// Path is the field's dot path in the input, such as items.2.sku.
	Path string
	// Value is the field's value as the request sent it: nil, a string, a
	// float64, a bool, a []any, a map[string]any, or a [File]. A form sends
	// only strings, so a number from a form is a string here.
	Value any
	// Present reports whether the request sent the field, even as null.
	Present bool

	pattern string
	stars   []string
	// scope is the pattern of the struct whose rules check the field, such
	// as items.* for an OrderItem's rules, or "" for the form's own.
	scope string
	typ   reflect.Type
	run   *run
}

// Kind returns what the field holds. It comes from the Go type the field
// binds to, or from the value when the type doesn't say, as for an any
// field.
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

// String returns the field's value as text: a string as it is, and a number
// or a bool as it would be written in a form. It returns "" for anything
// else.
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

// Number returns the field's value as a number, from a JSON number or from
// text such as "42.5". Text such as "NaN" or "Infinity" isn't a number.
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

// Size returns the field's size as its [Kind] measures it: characters, the
// value, items, or kilobytes. It reports false when the value doesn't fit
// the kind, such as text in a number field.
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

// File returns the uploaded file the field holds.
func (f Field) File() (File, bool) {
	file, ok := f.Value.(File)

	return file, ok
}

// Empty reports whether the field is missing, null, blank text, or an empty
// list. Zero and false are not empty.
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

// Items returns the fields inside a list or map field, in order.
func (f Field) Items() []Field {
	var typ reflect.Type
	if f.typ != nil {
		place, _ := walk(f.typ, "*")
		typ = place.typ
	}

	keys := keysOf(f.Value)
	items := make([]Field, len(keys))
	for i, key := range keys {
		value, _ := childOf(f.Value, key)
		items[i] = Field{Path: f.Path + "." + key, Value: value, Present: true, pattern: f.pattern + ".*", stars: append(f.stars[:len(f.stars):len(f.stars)], key), scope: f.scope, typ: typ, run: f.run}
	}

	return items
}

// Other returns another field of the struct whose Rules method checks this
// field, such as the one a rule compares with. A * in path stands for the
// same item as in this field's path, so from items.2.price, items.*.cost
// is items.2.cost. A rule of an OrderItem's own Rules method names its
// fields, so from items.2.price, cost is items.2.cost.
func (f Field) Other(path string) Field {
	stars := f.stars[min(strings.Count(f.scope, "*"), len(f.stars)):]
	segments := strings.Split(path, ".")
	for i, segment := range segments {
		if segment == "*" && len(stars) > 0 {
			segments[i], stars = stars[0], stars[1:]
		}
	}
	concrete := join(f.base(), strings.Join(segments, "."))

	other := Field{Path: concrete, pattern: join(f.scope, path), stars: f.stars, scope: f.scope, run: f.run}
	if f.run != nil {
		other.Value, other.Present = lookup(f.run.data, concrete)
		place, _ := walk(f.run.root, concrete)
		other.typ = place.typ
	}

	return other
}

// Input returns the whole input, with uploads at their paths, for a rule
// that reads a field outside the struct that holds this one, such as a
// top-level currency from inside an OrderItem's rules.
func (f Field) Input() map[string]any {
	if f.run == nil {
		return nil
	}

	return f.run.data
}

// Name returns the field's path from the struct whose Rules method checks
// it, as [Field.Other] names fields: quantity for an OrderItem's rule at
// items.2.quantity, and items.2.quantity for a rule that the form's own
// Rules method gives items.*.quantity.
func (f Field) Name() string {
	if f.scope == "" {
		return f.Path
	}

	return strings.TrimPrefix(f.Path, f.base()+".")
}

// base returns the path of the struct whose Rules method checks the field,
// such as items.2 for an OrderItem's rule at items.2.quantity, or "" for
// the form's own rules.
func (f Field) base() string {
	if f.scope == "" {
		return ""
	}

	return strings.Join(strings.Split(f.Path, ".")[:strings.Count(f.scope, ".")+1], ".")
}

// Repeated reports whether another field that the same rule key names holds
// the same value, such as another items.*.sku for items.2.sku. A key of a
// nested struct's Rules method names the fields of the same struct, so a
// track's artists.* compares only with that track's artists. Text and
// numbers compare by how they read, so "1" and 1 repeat each other, and
// lists and objects compare in full.
func (f Field) Repeated() bool {
	if f.run == nil {
		return false
	}

	pattern := f.pattern
	if f.scope != "" {
		pattern = f.base() + strings.TrimPrefix(f.pattern, f.scope)
	}
	counts, ok := f.run.counts[pattern]
	if !ok {
		counts = map[string]int{}
		for _, found := range expand(f.run.data, pattern) {
			counts[sameness(found.value)]++
		}
		f.run.counts[pattern] = counts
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

// Label returns the field's name as messages show it: its label from
// [Labels], or else its path in lowercase words, so lastName reads "last
// name".
func (f Field) Label() string {
	var labels Labels
	if f.run != nil {
		labels = f.run.labels
	}

	return labels.of(f.Path)
}

// Fail returns a [Failure] with a message, for a rule of your own. The
// message may use :attribute for the field's label.
func (f Field) Fail(message string) error {
	return &Failure{Message: message}
}
