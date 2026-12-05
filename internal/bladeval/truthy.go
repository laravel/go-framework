package bladeval

import "reflect"

// IsNil reports whether value is nil, or a nil pointer, map, slice, func,
// channel, or interface.
func IsNil(value any) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface, reflect.Func, reflect.Chan:
		return v.IsNil()
	}

	return false
}

// Truthy reports whether a condition holds for value: nil, false, zero
// numbers, "", and empty lists, maps, slots, and attributes don't.
func Truthy(value any) bool {
	if IsNil(value) {
		return false
	}
	switch v := value.(type) {
	case bool:
		return v
	case *Array:
		return v.Len() > 0
	case interface{ IsEmpty() bool }:
		return !v.IsEmpty()
	}
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int() != 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return rv.Uint() != 0
	case reflect.Float32, reflect.Float64:
		return rv.Float() != 0
	case reflect.String:
		return rv.String() != ""
	case reflect.Slice, reflect.Map, reflect.Array:
		return rv.Len() > 0
	case reflect.Struct:
		return !rv.IsZero()
	}

	return true
}
