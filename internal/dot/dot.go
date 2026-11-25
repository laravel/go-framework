// Package dot reads and writes nested maps by dot path, such as "user.name".
package dot

import (
	"reflect"
	"strconv"
	"strings"
)

// Get returns the value at path in data, a map or a slice, and whether it
// exists. A numeric segment indexes a slice.
func Get(data any, path string) (any, bool) {
	if fields, ok := data.(map[string]any); ok {
		if value, ok := fields[path]; ok {
			return value, true
		}
	}

	current := data
	for segment := range strings.SplitSeq(path, ".") {
		switch node := current.(type) {
		case map[string]any:
			value, ok := node[segment]
			if !ok {
				return nil, false
			}
			current = value
		case []any:
			index, err := strconv.Atoi(segment)
			if err != nil || index < 0 || index >= len(node) {
				return nil, false
			}
			current = node[index]
		default:
			return nil, false
		}
	}

	return current, true
}

// Set stores value at path, creating the maps along the way. A value in the
// way that isn't a map is replaced.
func Set(data map[string]any, path string, value any) {
	segments := strings.Split(path, ".")
	for _, segment := range segments[:len(segments)-1] {
		next, ok := data[segment].(map[string]any)
		if !ok {
			next = map[string]any{}
			data[segment] = next
		}
		data = next
	}
	data[segments[len(segments)-1]] = value
}

// Forget removes the value at path.
func Forget(data map[string]any, path string) {
	if _, ok := data[path]; ok {
		delete(data, path)
		return
	}

	segments := strings.Split(path, ".")
	for _, segment := range segments[:len(segments)-1] {
		next, ok := data[segment].(map[string]any)
		if !ok {
			return
		}
		data = next
	}
	delete(data, segments[len(segments)-1])
}

// Clone copies data deeply, so a change to the copy leaves data alone.
func Clone(data map[string]any) map[string]any {
	clone := make(map[string]any, len(data))
	for key, value := range data {
		clone[key] = cloneValue(value)
	}

	return clone
}

func cloneValue(value any) any {
	switch value := value.(type) {
	case map[string]any:
		return Clone(value)
	case []any:
		clone := make([]any, len(value))
		for i, item := range value {
			clone[i] = cloneValue(item)
		}
		return clone
	default:
		return value
	}
}

// Name returns the segment that names a struct field in a path: its json
// tag, or its Go name without one, so an embedded Tags []string is "Tags".
// An embedded struct or struct pointer without a tag has the name "", since
// its fields belong to the struct around it. Name reports false for a field
// tagged "-" or one that isn't exported.
func Name(field reflect.StructField) (string, bool) {
	tag, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	if !field.IsExported() || tag == "-" {
		return "", false
	}
	if tag != "" {
		return tag, true
	}

	t := field.Type
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if field.Anonymous && t.Kind() == reflect.Struct {
		return "", true
	}

	return field.Name, true
}

// Sometimes reports whether t is a validation.Sometimes, which binds its
// input to its Value field and records in its Present field whether the
// input has the field. The validation package imports this one, so the type
// is found by its package and name.
func Sometimes(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && t.PkgPath() == "go.laravel.com/validation" && strings.HasPrefix(t.Name(), "Sometimes[")
}
