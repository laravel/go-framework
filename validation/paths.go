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
	for _, field := range dot.Fields(t) {
		if field.Name == name {
			return field.StructField, true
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
	base        []string
	segments    []string
	path        string
	pointer     jsontext.Pointer
	value       any
	present     bool
	fromDefault bool
	// stars are the segments the pattern's wildcards stood for.
	stars []string
}

// expandScoped returns the fields matched by walking base (exact keys when
// bound is true, "*" wildcards when bound is false) followed by dot-separated
// pattern segments (where "*" is always a wildcard). When rootType names a
// fixed-size array along a wildcard step and node is a list or index map with
// fewer items than the array's length, all N array slots are expanded so rules
// also check unsubmitted slots. When a wildcard container is absent from root
// and defaults holds elements at that path, those default elements are expanded
// with fromDefault set so non-implicit rules evaluate against them without
// triggering implicit presence rules on omitted containers.
func expandScoped(root, defaults any, rootType reflect.Type, base []string, bound bool, pattern string) []match {
	var patSegs []string
	if pattern != "" {
		patSegs = strings.Split(pattern, ".")
	}
	baseLen := len(base)
	totalLen := baseLen + len(patSegs)

	var found []match
	var visit func(node, defNode any, curType reflect.Type, present, fromDefault bool, depth int, concreteBase, path, stars []string)
	visit = func(node, defNode any, curType reflect.Type, present, fromDefault bool, depth int, concreteBase, path, stars []string) {
		if depth == baseLen {
			concreteBase = path
		}
		if depth == totalLen {
			found = append(found, match{
				base:        concreteBase,
				segments:    path,
				path:        strings.Join(path, "."),
				pointer:     pointerOf(path),
				value:       node,
				present:     present,
				fromDefault: fromDefault,
				stars:       stars,
			})
			return
		}

		rawType := curType
		if curType != nil {
			curType = unwrap(curType)
		}

		var segment string
		wildcard := false
		if depth < baseLen {
			segment = base[depth]
			wildcard = !bound && segment == "*"
		} else {
			segment = patSegs[depth-baseLen]
			wildcard = segment == "*"
		}

		if !wildcard {
			child, ok := childOf(node, segment)
			defChild, _ := childOf(defNode, segment)
			visit(child, defChild, childTypeOf(curType, segment), present && ok, fromDefault, depth+1, concreteBase, append(path[:len(path):len(path)], segment), stars)
			return
		}

		nextType := elemTypeOf(curType)
		keys := keysOf(node)
		if curType != nil && curType.Kind() == reflect.Array && len(keys) < curType.Len() && allIndexKeys(keys) {
			if isListNode(node) || (node == nil && expandAbsentArray(rawType, present)) {
				keys = arrayKeys(keys, curType.Len())
			}
		}
		if len(keys) == 0 && node == nil && defNode != nil {
			if defKeys := keysOf(defNode); len(defKeys) > 0 {
				for _, key := range defKeys {
					defChild, _ := childOf(defNode, key)
					visit(nil, defChild, nextType, false, true, depth+1, concreteBase, append(path[:len(path):len(path)], key), append(stars[:len(stars):len(stars)], key))
				}
				return
			}
		}
		for _, key := range keys {
			child, ok := childOf(node, key)
			defChild, _ := childOf(defNode, key)
			visit(child, defChild, nextType, present && ok, fromDefault, depth+1, concreteBase, append(path[:len(path):len(path)], key), append(stars[:len(stars):len(stars)], key))
		}
	}
	visit(root, defaults, rootType, true, false, 0, nil, nil, nil)

	return found
}

// expandAbsentArray reports whether a fixed-size array field whose input is
// omitted or null still instantiates its N slots (value arrays and present
// Sometimes value arrays do; pointer arrays and absent Sometimes arrays do
// not).
func expandAbsentArray(rawType reflect.Type, present bool) bool {
	if rawType == nil {
		return false
	}
	if dot.Sometimes(rawType) {
		if !present {
			return false
		}
		rawType = rawType.Field(0).Type
	}

	return rawType.Kind() == reflect.Array
}

func childTypeOf(t reflect.Type, segment string) reflect.Type {
	if t == nil {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		if field, ok := fieldNamed(t, segment); ok {
			return field.Type
		}
	case reflect.Slice, reflect.Array:
		return t.Elem()
	case reflect.Map:
		if t.Key().Kind() == reflect.String {
			return t.Elem()
		}
	}

	return nil
}

func elemTypeOf(t reflect.Type) reflect.Type {
	if t == nil {
		return nil
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		return t.Elem()
	case reflect.Map:
		if t.Key().Kind() == reflect.String {
			return t.Elem()
		}
	}

	return nil
}

func isListNode(node any) bool {
	switch node.(type) {
	case []any, map[string]any:
		return true
	}

	return false
}

func allIndexKeys(keys []string) bool {
	for _, key := range keys {
		index, err := strconv.Atoi(key)
		if err != nil || index < 0 || strconv.Itoa(index) != key {
			return false
		}
	}

	return true
}

// arrayKeys returns all length slot keys for a fixed-size array: submitted keys
// first in order, followed by unused non-negative integer keys for unsubmitted
// slots.
func arrayKeys(submitted []string, length int) []string {
	if len(submitted) >= length {
		return submitted
	}
	keys := make([]string, length)
	used := make(map[string]bool, length)
	for i, k := range submitted {
		keys[i] = k
		used[k] = true
	}
	nextUnused := 0
	for i := len(submitted); i < length; i++ {
		key := strconv.Itoa(i)
		if used[key] {
			for used[strconv.Itoa(nextUnused)] {
				nextUnused++
			}
			key = strconv.Itoa(nextUnused)
			nextUnused++
		}
		used[key] = true
		keys[i] = key
	}

	return keys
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
