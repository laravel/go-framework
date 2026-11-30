package web

import (
	"cmp"
	"encoding"
	"encoding/json/jsontext"
	"maps"
	"math"
	"math/big"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/internal/datetime"
	"go.laravel.com/internal/dot"
	"go.laravel.com/numeric"
	"go.laravel.com/validation"
)

// Bind decodes the request's body input (JSON, URL-encoded form, or multipart
// fields and uploads) into a new value of type T. Struct fields match input
// keys by their json tag:
//
//	form, err := r.Bind[NewUser]()
//	if err != nil {
//		return web.Fail(err)
//	}
//
// Bind reads only the request body; to read query string parameters, use
// [Request.Query]. Missing fields keep their zero values. A value that does
// not fit its field type returns an [*InputError], which renders a 422
// response naming the field.
func (r *Request) Bind[T any]() (T, error) {
	var dst T
	err := r.BindInto(&dst)

	return dst, err
}

// BindInto decodes the request's body input into the struct pointed to by dst.
// BindInto panics if dst is not a non-nil pointer.
func (r *Request) BindInto(dst any) error {
	return r.check(dst, false)
}

// A binder decodes input into a struct. A value it can't store fails as
// the rule its field's type stands for, such as integer for an int, so the
// form's messages apply to it.
type binder struct {
	files      map[jsontext.Pointer][]*Upload
	mixed      map[jsontext.Pointer]bool
	failed     map[jsontext.Pointer]validation.Failure
	numberText map[jsontext.Pointer]string
}

// mixedInput stands in for input at a path where uploads meet other input,
// which fails every field's type check.
type mixedInput struct{}

var (
	fileType        = reflect.TypeFor[*Upload]()
	filesType       = reflect.TypeFor[[]*Upload]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
	timeType        = reflect.TypeFor[time.Time]()
	dateType        = reflect.TypeFor[date.Date]()
	addrType        = reflect.TypeFor[netip.Addr]()
	decimalType     = reflect.TypeFor[numeric.Decimal]()
)

// textOf returns the text of a form's value or of a JSON string or number,
// which a field that decodes text, such as a numeric.Decimal, reads.
func textOf(value any) (string, bool) {
	switch value.(type) {
	case string, float64, int64:
		return (validation.Field{Value: value}).String(), true
	}

	return "", false
}

func (b *binder) fail(path jsontext.Pointer, rule string) {
	b.failed[path] = validation.Failure{Rule: rule}
}

func (b *binder) decode(target reflect.Value, value any, path jsontext.Pointer) {
	if b.mixed[path] {
		value = mixedInput{}
	}
	files := b.files[path]
	if t := target.Type(); t == fileType || t == filesType {
		b.decodeUploads(target, value, files, path)
		return
	}

	// A file where a value belongs fails the type checks below.
	if value == nil && len(files) > 0 {
		value = files[0]
	}

	if value == nil {
		if target.Kind() == reflect.Struct {
			b.decodeStruct(target, nil, path)
		}
		return
	}

	if t := target.Type(); t == timeType || t == dateType || target.CanAddr() && target.Addr().Type().Implements(textUnmarshaler) {
		b.decodeText(target, value, path)
		return
	}

	switch target.Kind() {
	case reflect.Pointer:
		target.Set(reflect.New(target.Type().Elem()))
		b.decode(target.Elem(), value, path)
	case reflect.Interface:
		switch _, mixed := value.(mixedInput); {
		case mixed:
			b.fail(path, "invalid")
		case target.NumMethod() == 0:
			target.Set(reflect.ValueOf(b.uploaded(value, path)))
		}
	case reflect.String:
		if text, ok := value.(string); ok {
			target.SetString(text)
		} else {
			b.fail(path, "string")
		}
	case reflect.Bool:
		if truth, ok := truth(value); ok {
			target.SetBool(truth)
		} else {
			b.fail(path, "boolean")
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		number, ok := b.integer(value, path)
		if ok && !target.OverflowInt(number) {
			target.SetInt(number)
		} else {
			b.fail(path, "integer")
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		number, negative, ok := b.uinteger(value, path)
		switch {
		case negative:
			b.failed[path] = validation.Failure{Rule: "min", Replace: map[string]string{"min": "0"}}
		case ok && !target.OverflowUint(number):
			target.SetUint(number)
		default:
			b.fail(path, "integer")
		}
	case reflect.Float32, reflect.Float64:
		if number, ok := (validation.Field{Value: value}).Number(); ok && !target.OverflowFloat(number) {
			target.SetFloat(number)
		} else {
			b.fail(path, "numeric")
		}
	case reflect.Struct:
		if fields, ok := value.(map[string]any); ok {
			b.decodeStruct(target, fields, path)
		} else {
			b.fail(path, "array")
		}
	case reflect.Slice:
		keys, items, ok := list(value)
		if !ok {
			b.fail(path, "list")
			return
		}
		target.Set(reflect.MakeSlice(target.Type(), len(items), len(items)))
		for i, item := range items {
			b.decodeItem(target.Index(i), item, path.AppendToken(keys[i]))
		}
	case reflect.Array:
		keys, items, ok := list(value)
		if !ok {
			b.fail(path, "list")
			return
		}
		if len(items) > target.Len() {
			b.failed[path] = validation.Failure{
				Rule:    "max",
				Replace: map[string]string{"max": strconv.Itoa(target.Len())},
			}
			return
		}
		for i, item := range items {
			b.decodeItem(target.Index(i), item, path.AppendToken(keys[i]))
		}
	case reflect.Map:
		fields, ok := value.(map[string]any)
		if !ok || target.Type().Key().Kind() != reflect.String {
			b.fail(path, "array")
			return
		}
		target.Set(reflect.MakeMapWithSize(target.Type(), len(fields)))
		for key, item := range fields {
			element := reflect.New(target.Type().Elem()).Elem()
			b.decodeItem(element, item, path.AppendToken(key))
			target.SetMapIndex(reflect.ValueOf(key).Convert(target.Type().Key()), element)
		}
	}
}

// decodeUploads decodes the uploads at path into a field for one upload or
// a list of them.
func (b *binder) decodeUploads(target reflect.Value, value any, files []*Upload, path jsontext.Pointer) {
	switch {
	case value != nil, target.Type() == fileType && len(files) > 1:
		// Validation sees several uploads as a list, so a field for one
		// would hold an upload no rule measured.
		b.fail(path, "file")
	case target.Type() == filesType:
		target.Set(reflect.ValueOf(files))
	case len(files) > 0:
		target.Set(reflect.ValueOf(files[0]))
	}
}

// decodeText decodes value into a field that reads text: a time, a date,
// or an [encoding.TextUnmarshaler].
func (b *binder) decodeText(target reflect.Value, value any, path jsontext.Pointer) {
	switch target.Type() {
	case timeType:
		if parsed, ok := datetime.Time(stringOf(value)); ok {
			target.Set(reflect.ValueOf(parsed))
		} else {
			b.fail(path, "date")
		}
		return
	case dateType:
		if parsed, ok := datetime.Date(stringOf(value)); ok {
			target.Set(reflect.ValueOf(date.Of(parsed)))
		} else {
			b.fail(path, "date")
		}
		return
	}

	text, ok := textOf(value)
	if target.Type() == decimalType {
		if _, number := value.(float64); number {
			text = cmp.Or(b.numberText[path], text)
		}
	}
	if !ok || target.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(text)) != nil {
		rule := "invalid"
		switch target.Type() {
		case addrType:
			rule = "ip"
		case decimalType:
			rule = "numeric"
		}
		b.fail(path, rule)
	}
}

func stringOf(value any) string {
	text, _ := value.(string)

	return text
}

// uploaded returns value with the uploads at and beneath path in place of
// the nulls that shaped holds their places with, as validation sees them.
func (b *binder) uploaded(value any, path jsontext.Pointer) any {
	if files := b.files[path]; len(files) == 1 {
		return files[0]
	} else if len(files) > 1 {
		list := make([]any, len(files))
		for i, file := range files {
			list[i] = file
		}
		return list
	}

	switch value := value.(type) {
	case map[string]any:
		for key, item := range value {
			value[key] = b.uploaded(item, path.AppendToken(key))
		}
	case []any:
		for i, item := range value {
			value[i] = b.uploaded(item, path.AppendToken(strconv.Itoa(i)))
		}
	}

	return value
}

// decodeItem decodes an item of a list or map, or the value of a
// [validation.Sometimes] the input sends. Rules skip a null, so one that a
// non-nilable value type (such as int64, Address, or [3]int) would hold as its
// zero value fails as required instead. Pointers, interfaces, slices, and maps
// hold null as nil.
func (b *binder) decodeItem(target reflect.Value, item any, path jsontext.Pointer) {
	if item == nil && len(b.files[path]) == 0 && holdsValue(target.Type()) {
		b.fail(path, "required")
		return
	}
	b.decode(target, item, path)
}

func holdsValue(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.Map:
		return false
	}

	return true
}

// decodeStruct decodes fields into the fields of target that input names.
// The structs it embeds by pointer are made only for input that has fields.
func (b *binder) decodeStruct(target reflect.Value, fields map[string]any, path jsontext.Pointer) {
	for _, named := range dot.Fields(target.Type()) {
		field, ok := fieldAt(target, named.Index, fields != nil)
		if !ok {
			continue
		}
		value, present := fields[named.Name]
		child := path.AppendToken(named.Name)
		if dot.Sometimes(field.Type()) {
			present = present || len(b.files[child]) > 0
			field.FieldByName("Present").SetBool(present)
			if present {
				b.decodeItem(field.FieldByName("Value"), value, child)
			}
			continue
		}
		b.decode(field, value, child)
	}
}

// fieldAt returns the field of target at index, making the embedded struct
// pointers on the way when allocate is true, or reporting false at a nil one.
func fieldAt(target reflect.Value, index []int, allocate bool) (reflect.Value, bool) {
	for i, at := range index {
		if i > 0 && target.Kind() == reflect.Pointer {
			if target.IsNil() {
				if !allocate {
					return reflect.Value{}, false
				}
				target.Set(reflect.New(target.Type().Elem()))
			}
			target = target.Elem()
		}
		target = target.Field(at)
	}

	return target, true
}

// shaped returns data with an entry at each step of a file's path that the
// text input leaves out, so a list, map, or struct that holds only files,
// such as photos.0.file or docs[a.b], has an item to bind each file into.
//
// It also returns the paths where uploads meet other input: text at an
// upload's path or on the way to it, as with avatar=x beside an avatar
// upload, or uploads beneath another upload, as with photos[0] beside
// photos. Validation sees the uploads there, so the input fits no field.
func shaped(data map[string]any, files map[jsontext.Pointer][]*Upload) (map[string]any, map[jsontext.Pointer]bool) {
	mixed := map[jsontext.Pointer]bool{}
	var place func(node any, at jsontext.Pointer, steps []string) any
	place = func(node any, at jsontext.Pointer, steps []string) any {
		if len(steps) == 0 {
			if node != nil {
				mixed[at] = true
			}
			return node
		}
		if len(files[at]) > 0 {
			mixed[at] = true
		}

		key, rest := steps[0], steps[1:]
		child := at.AppendToken(key)
		switch current := node.(type) {
		case nil:
			return map[string]any{key: place(nil, child, rest)}
		case map[string]any:
			current[key] = place(current[key], child, rest)
			return current
		case []any:
			if index, err := strconv.Atoi(key); err == nil && index >= 0 && index < len(current) && strconv.Itoa(index) == key {
				current[index] = place(current[index], child, rest)
				return current
			}
			fields := make(map[string]any, len(current)+1)
			for i, item := range current {
				fields[strconv.Itoa(i)] = item
			}
			fields[key] = place(nil, child, rest)
			return fields
		default:
			mixed[at] = true
			return node
		}
	}

	if len(files) > 0 {
		data = dot.Clone(data)
	}
	for _, key := range slices.Sorted(maps.Keys(files)) {
		data = place(data, "", slices.Collect(key.Tokens())).(map[string]any)
	}

	return data, mixed
}

func truth(value any) (truth, ok bool) {
	switch value := value.(type) {
	case bool:
		return value, true
	case float64:
		return value == 1, value == 0 || value == 1
	case int64:
		return value == 1, value == 0 || value == 1
	case string:
		switch strings.ToLower(value) {
		case "1", "true", "on", "yes":
			return true, true
		case "0", "false", "off", "no", "":
			return false, true
		}
	}

	return false, false
}

func (b *binder) integer(value any, path jsontext.Pointer) (int64, bool) {
	switch value := value.(type) {
	case int64:
		return value, true
	case float64:
		if text, ok := b.numberText[path]; ok {
			rat, ok := new(big.Rat).SetString(strings.TrimSpace(text))
			if !ok || !rat.IsInt() || !rat.Num().IsInt64() {
				return 0, false
			}
			return rat.Num().Int64(), true
		}
		if math.IsNaN(value) || math.IsInf(value, 0) || value != math.Trunc(value) || value < math.MinInt64 || value >= math.MaxInt64 {
			return 0, false
		}
		return int64(value), true
	case string:
		number, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		return number, err == nil
	}

	return 0, false
}

func (b *binder) uinteger(value any, path jsontext.Pointer) (val uint64, negative, ok bool) {
	switch value := value.(type) {
	case int64:
		if value < 0 {
			return 0, true, false
		}
		return uint64(value), false, true
	case float64:
		if text, hasText := b.numberText[path]; hasText {
			rat, ok := new(big.Rat).SetString(strings.TrimSpace(text))
			if !ok || !rat.IsInt() {
				return 0, false, false
			}
			if rat.Sign() < 0 {
				return 0, true, false
			}
			if !rat.Num().IsUint64() {
				return 0, false, false
			}
			return rat.Num().Uint64(), false, true
		}
		if math.IsNaN(value) || math.IsInf(value, 0) || value != math.Trunc(value) {
			return 0, false, false
		}
		if value < 0 {
			return 0, true, false
		}
		if value >= float64(uint64(1)<<63)*2 {
			return 0, false, false
		}
		return uint64(value), false, true
	case string:
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return 0, false, false
		}
		if strings.HasPrefix(trimmed, "-") {
			if n, ok := new(big.Int).SetString(trimmed, 10); ok {
				if n.Sign() == 0 {
					return 0, false, true
				}
				return 0, true, false
			}
			return 0, false, false
		}
		if strings.HasPrefix(trimmed, "+") {
			if len(trimmed) < 2 || trimmed[1] < '0' || trimmed[1] > '9' {
				return 0, false, false
			}
			trimmed = trimmed[1:]
		}
		number, err := strconv.ParseUint(trimmed, 10, 64)
		return number, false, err == nil
	}

	return 0, false, false
}

// list returns value as a list, with the key of each item in the input. A
// form sends items[0], items[1] as a map keyed by index, which is a list in
// everything but shape, and its keys name the rows the form has.
func list(value any) (keys []string, items []any, ok bool) {
	switch value := value.(type) {
	case []any:
		for i := range value {
			keys = append(keys, strconv.Itoa(i))
		}
		return keys, value, true
	case map[string]any:
		indexes := map[string]int{}
		for key := range value {
			index, err := strconv.Atoi(key)
			if err != nil || index < 0 || strconv.Itoa(index) != key {
				return nil, nil, false
			}
			keys, indexes[key] = append(keys, key), index
		}
		slices.SortFunc(keys, func(a, b string) int { return cmp.Compare(indexes[a], indexes[b]) })

		for _, key := range keys {
			items = append(items, value[key])
		}
		return keys, items, true
	}

	return nil, nil, false
}
