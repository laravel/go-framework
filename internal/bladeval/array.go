// Package bladeval holds the values that compiled Blade views pass between
// the view package and the Blade runtime, such as the M{} maps of views.
package bladeval

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
)

// An Array is an M{} map or list from a Blade view: keys in the order the
// view wrote them, each with its value. Positional items get integer keys.
type Array struct {
	keys   []any
	values map[any]any
}

// NewArray returns an Array of the keys and values given in pairs.
func NewArray(pairs ...any) (*Array, error) {
	if len(pairs)%2 != 0 {
		return nil, fmt.Errorf("blade: an array takes keys and values in pairs, but has %d arguments", len(pairs))
	}
	a := &Array{values: map[any]any{}}
	for i := 0; i < len(pairs); i += 2 {
		a.Set(pairs[i], pairs[i+1])
	}

	return a, nil
}

// Set sets key's value, keeping key's position when it's already there.
func (a *Array) Set(key, value any) {
	if a.values == nil {
		a.values = map[any]any{}
	}
	if _, ok := a.values[key]; !ok {
		a.keys = append(a.keys, key)
	}
	a.values[key] = value
}

// Get returns key's value, and reports whether the array has key.
func (a *Array) Get(key any) (any, bool) {
	value, ok := a.values[key]

	return value, ok
}

// Len returns the number of items.
func (a *Array) Len() int {
	return len(a.keys)
}

// Keys returns the keys in order.
func (a *Array) Keys() []any {
	return slices.Clone(a.keys)
}

// Values returns the values in order.
func (a *Array) Values() []any {
	values := make([]any, len(a.keys))
	for i, key := range a.keys {
		values[i] = a.values[key]
	}

	return values
}

// Map returns the array as a map with string keys.
func (a *Array) Map() map[string]any {
	m := make(map[string]any, len(a.keys))
	for _, key := range a.keys {
		m[KeyString(key)] = a.values[key]
	}

	return m
}

// A Pair is one key and value of a list of pairs.
type Pair struct {
	Key   any
	Value any
}

// Pairs returns the keys and values of an Array, a map (sorted by key), a
// slice (indexed), or nil (none), in order.
func Pairs(value any) ([]Pair, error) {
	switch v := value.(type) {
	case nil:
		return nil, nil
	case *Array:
		pairs := make([]Pair, len(v.keys))
		for i, key := range v.keys {
			pairs[i] = Pair{key, v.values[key]}
		}

		return pairs, nil
	case interface{ Pairs() []Pair }:
		return v.Pairs(), nil
	}

	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Map:
		keys := rv.MapKeys()
		slices.SortFunc(keys, func(a, b reflect.Value) int {
			return compareKeys(KeyString(a.Interface()), KeyString(b.Interface()))
		})
		pairs := make([]Pair, len(keys))
		for i, key := range keys {
			pairs[i] = Pair{key.Interface(), rv.MapIndex(key).Interface()}
		}

		return pairs, nil
	case reflect.Slice, reflect.Array:
		pairs := make([]Pair, rv.Len())
		for i := range rv.Len() {
			pairs[i] = Pair{i, rv.Index(i).Interface()}
		}

		return pairs, nil
	}

	return nil, fmt.Errorf("blade: expected an array, map, or list, not %T", value)
}

// KeyString returns a key as a string.
func KeyString(key any) string {
	switch k := key.(type) {
	case string:
		return k
	case int:
		return strconv.Itoa(k)
	}

	return fmt.Sprint(key)
}

// IsPositional reports whether key is an integer, as Blade gives the items
// of a list.
func IsPositional(key any) bool {
	_, ok := key.(int)

	return ok
}

func compareKeys(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}

	return 0
}

// StringMap returns the array, map, or nil as a map with string keys.
func StringMap(value any) (map[string]any, error) {
	if m, ok := value.(map[string]any); ok {
		return maps.Clone(m), nil
	}
	pairs, err := Pairs(value)
	if err != nil {
		return nil, err
	}
	m := make(map[string]any, len(pairs))
	for _, pair := range pairs {
		m[KeyString(pair.Key)] = pair.Value
	}

	return m, nil
}

// A Literal is an attribute value the view wrote as text, such as the href
// of <x-link href="/home">, which Attributes writes as it is.
type Literal string

// Unwrap returns value, or a Literal's text.
func Unwrap(value any) any {
	if literal, ok := value.(Literal); ok {
		return string(literal)
	}

	return value
}
