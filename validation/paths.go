package validation

import (
	"cmp"
	"encoding/json/jsontext"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/internal/dot"
)

// A part is one segment of a field's place among the struct's fields: a
// field's index, a list item's index, or a map key.
type part struct {
	number int
	text   string
	isText bool
}

// A place is where a path leads in a type.
type place struct {
	// typ is the type at the end, nil when it's unknown, as below an
	// interface.
	typ reflect.Type
	// key holds the place of each segment among the struct's fields.
	key []part
	// stars are the segments that stand for an item of a list or map, as a
	// * would in a rule's key.
	stars []string
	// sometimes holds the number of segments that lead to each [Sometimes]
	// on the way, so a field inside one that the input leaves out is
	// skipped.
	sometimes []int
}

// walk follows a dot-separated rule pattern through a type, and reports whether
// the type has the path at all. A * segment stands for any index or key. A path
// the type doesn't have leads to a nil type.
func walk(t reflect.Type, path string) (place, bool) {
	return walkSegments(t, strings.Split(path, "."))
}

// walkSegments follows exact path segments through a type, so a map key
// containing dots stays a single segment.
func walkSegments(t reflect.Type, segments []string) (place, bool) {
	var p place
	depth := 0
	for _, segment := range segments {
		if t == nil {
			p.key = append(p.key, part{text: segment, isText: true})
			continue
		}
		t = unwrap(t)
		depth++

		switch t.Kind() {
		case reflect.Struct:
			field, ok := fieldNamed(t, segment)
			if !ok {
				return p, false
			}
			for _, index := range field.Index {
				p.key = append(p.key, part{number: index})
			}
			t = field.Type
			if dot.Sometimes(t) {
				p.sometimes = append(p.sometimes, depth)
			}
		case reflect.Slice, reflect.Array:
			index, err := strconv.Atoi(segment)
			if segment != "*" && (err != nil || index < 0) {
				return p, false
			}
			p.key = append(p.key, part{number: index})
			p.stars = append(p.stars, segment)
			t = t.Elem()
		case reflect.Map:
			if t.Key().Kind() != reflect.String {
				return p, false
			}
			p.key = append(p.key, part{text: segment, isText: true})
			p.stars = append(p.stars, segment)
			t = t.Elem()
		case reflect.Interface:
			p.key = append(p.key, part{text: segment, isText: true})
			t = nil
		default:
			return p, false
		}
	}
	if t != nil {
		t = unwrap(t)
	}
	p.typ = t

	return p, true
}

// unwrap returns the type that input fills in t: what a pointer points to,
// and a [Sometimes]'s value.
func unwrap(t reflect.Type) reflect.Type {
	for {
		switch {
		case t.Kind() == reflect.Pointer:
			t = t.Elem()
		case dot.Sometimes(t):
			t = t.Field(0).Type
		default:
			return t
		}
	}
}

// fieldNamed finds the struct field that input names, as Bind matches it.
// The field's Index leads to it from t.
func fieldNamed(t reflect.Type, name string) (reflect.StructField, bool) {
	for i := range t.NumField() {
		field := t.Field(i)
		tag, ok := dot.Name(field)
		switch {
		case !ok:
		case tag == "":
			embedded := field.Type
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if inner, ok := fieldNamed(embedded, name); ok {
				inner.Index = append([]int{i}, inner.Index...)
				return inner, true
			}
		case tag == name:
			field.Index = []int{i}
			return field, true
		}
	}

	return reflect.StructField{}, false
}

func compareKeys(a, b []part) int {
	for i := range min(len(a), len(b)) {
		x, y := a[i], b[i]
		switch {
		case x.isText != y.isText:
			if x.isText {
				return 1
			}
			return -1
		case x.isText:
			if c := strings.Compare(x.text, y.text); c != 0 {
				return c
			}
		default:
			if c := cmp.Compare(x.number, y.number); c != 0 {
				return c
			}
		}
	}

	return cmp.Compare(len(a), len(b))
}

// A match is a field that a pattern names in the input.
type match struct {
	segments []string
	path     string
	pointer  jsontext.Pointer
	value    any
	present  bool
	// stars are the segments the pattern's wildcards stood for.
	stars []string
}

// expand returns the fields that pattern names in data. A * stands for each
// item of a list or map, so items.*.sku names items.0.sku, items.1.sku, and
// so on, and nothing when there are no items.
func expand(data map[string]any, pattern string) []match {
	return expandFrom(data, pattern)
}

func expandFrom(root any, pattern string) []match {
	segments := strings.Split(pattern, ".")

	var found []match
	var visit func(node any, present bool, depth int, path, stars []string)
	visit = func(node any, present bool, depth int, path, stars []string) {
		if depth == len(segments) {
			found = append(found, match{
				segments: path,
				path:     strings.Join(path, "."),
				pointer:  pointerOf(path),
				value:    node,
				present:  present,
				stars:    stars,
			})
			return
		}

		segment := segments[depth]
		if segment != "*" {
			child, ok := childOf(node, segment)
			visit(child, present && ok, depth+1, append(path[:len(path):len(path)], segment), stars)
			return
		}
		for _, key := range keysOf(node) {
			child, _ := childOf(node, key)
			visit(child, true, depth+1, append(path[:len(path):len(path)], key), append(stars[:len(stars):len(stars)], key))
		}
	}
	visit(root, true, 0, nil, nil)

	return found
}

// lookupSegments returns the value at segments in data and whether it's there.
func lookupSegments(data any, segments []string) (any, bool) {
	node := data
	for _, segment := range segments {
		child, ok := childOf(node, segment)
		if !ok {
			return nil, false
		}
		node = child
	}

	return node, true
}

func pointerOf(segments []string) jsontext.Pointer {
	var ptr jsontext.Pointer
	for _, segment := range segments {
		ptr = ptr.AppendToken(segment)
	}

	return ptr
}

func segmentsOf(ptr jsontext.Pointer) []string {
	return slices.Collect(ptr.Tokens())
}

func childOf(node any, key string) (any, bool) {
	switch node := node.(type) {
	case map[string]any:
		child, ok := node[key]
		return child, ok
	case []any:
		index, err := strconv.Atoi(key)
		if err != nil || index < 0 || index >= len(node) {
			return nil, false
		}
		return node[index], true
	}

	return nil, false
}

// keysOf returns the keys of a list or map, numbers in numeric order first.
func keysOf(node any) []string {
	switch node := node.(type) {
	case map[string]any:
		return slices.SortedFunc(maps.Keys(node), func(a, b string) int {
			x, xErr := strconv.Atoi(a)
			y, yErr := strconv.Atoi(b)
			if xErr == nil && yErr == nil {
				return cmp.Compare(x, y)
			}
			if (xErr == nil) != (yErr == nil) {
				if xErr == nil {
					return -1
				}
				return 1
			}
			return strings.Compare(a, b)
		})
	case []any:
		keys := make([]string, len(node))
		for i := range node {
			keys[i] = strconv.Itoa(i)
		}
		return keys
	}

	return nil
}

func join(prefix, name string) string {
	if prefix == "" || name == "" {
		return prefix + name
	}

	return prefix + "." + name
}

// matchesSegments reports whether exact path segments fit a dot-separated
// pattern whose * segments match any one segment.
func matchesSegments(pattern string, segments []string) bool {
	patterns := strings.Split(pattern, ".")

	return slices.EqualFunc(patterns, segments, func(want, got string) bool { return want == "*" || want == got })
}
