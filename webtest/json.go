package webtest

import (
	"encoding/json/v2"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.laravel.com/internal/dot"
)

// AssertJSON checks that the body is JSON that contains want, which may be
// any value that encodes to JSON, such as a struct or a map. An object may
// have keys that want doesn't mention, and a list may have more items after
// those want gives, in order:
//
//	client.GetJSON("/api/users").AssertJSON(map[string]any{
//		"data": []any{map[string]any{"name": "Taylor"}, map[string]any{"name": "Abigail"}},
//	})
//
// Key order and number formatting don't matter. [Response.AssertExactJSON]
// allows nothing more.
func (res *Response) AssertJSON(want any) *Response {
	res.t.Helper()

	return res.assertJSON(want, contains)
}

// AssertExactJSON checks that the body is JSON equal to want, with no other
// keys or items, and its lists in the same order. Key order and number
// formatting don't matter.
func (res *Response) AssertExactJSON(want any) *Response {
	res.t.Helper()

	return res.assertJSON(want, exact)
}

// AssertSimilarJSON checks that the body is JSON equal to want, as
// [Response.AssertExactJSON] does, but with lists in any order.
func (res *Response) AssertSimilarJSON(want any) *Response {
	res.t.Helper()

	return res.assertJSON(want, similar)
}

func (res *Response) assertJSON(want any, m match) *Response {
	res.t.Helper()

	got, ok := res.decoded()
	if !ok {
		return res
	}
	expected := normalize(res.t, want)
	if m == similar {
		got, expected = sorted(got), sorted(expected)
	}
	if diff := difference(got, expected, "", m); diff != "" {
		res.fail("want the JSON body to %s %s, but %s", m, encode(expected), diff)
	}

	return res
}

// AssertJSONPath checks the value at a dot path in the JSON body, such as
// data.0.name.
func (res *Response) AssertJSONPath(path string, want any) *Response {
	res.t.Helper()

	body, ok := res.decoded()
	if !ok {
		return res
	}

	got, found := at(body, path)
	if !found {
		res.fail("the JSON body has nothing at %q", path)
		return res
	}
	if diff := difference(got, normalize(res.t, want), path, exact); diff != "" {
		res.fail("want %s to be %s, but %s", subject(path), encode(normalize(res.t, want)), diff)
	}

	return res
}

// AssertJSONPathWhere checks that the value at a dot path in the JSON body
// decodes into a T that passes check:
//
//	res.AssertJSONPathWhere("meta.total", func(total int) bool { return total > 10 })
func (res *Response) AssertJSONPathWhere[T any](path string, check func(T) bool) *Response {
	res.t.Helper()

	body, ok := res.decoded()
	if !ok {
		return res
	}
	got, found := at(body, path)
	if !found {
		res.fail("the JSON body has nothing at %q", path)
		return res
	}
	if problem := passes(got, check); problem != "" {
		res.fail("%s %s", subject(path), problem)
	}

	return res
}

// AssertJSONMissingPath checks that the JSON body has nothing at a dot path.
// A null is something.
func (res *Response) AssertJSONMissingPath(path string) *Response {
	res.t.Helper()

	body, ok := res.decoded()
	if !ok {
		return res
	}
	if got, found := at(body, path); found {
		res.fail("the JSON body has %s at %q, want nothing", encode(got), path)
	}

	return res
}

// AssertJSONCount checks how many items the list or object at a dot path in
// the JSON body has. The path "" counts the body itself:
//
//	client.GetJSON("/api/users").AssertJSONCount("data", 3)
func (res *Response) AssertJSONCount(path string, n int) *Response {
	res.t.Helper()

	body, ok := res.decoded()
	if !ok {
		return res
	}
	got, found := at(body, path)
	count, countable := length(got)
	switch {
	case !found:
		res.fail("the JSON body has nothing at %q, want %d items", path, n)
	case !countable:
		res.fail("%s is %s, not a list or object of %d items", subject(path), encode(got), n)
	case count != n:
		res.fail("%s has %d items, want %d", subject(path), count, n)
	}

	return res
}

// AssertJSONFragment checks that the fragment appears somewhere in the JSON
// body: that an object or list in it contains the fragment, as
// [Response.AssertJSON] matches the body:
//
//	res.AssertJSONFragment(map[string]any{"name": "Taylor", "role": "admin"})
func (res *Response) AssertJSONFragment(fragment any) *Response {
	res.t.Helper()

	body, ok := res.decoded()
	if !ok {
		return res
	}
	want := normalize(res.t, fragment)
	if _, found := findFragment(body, want, ""); !found {
		res.fail("the JSON body doesn't contain the fragment %s", encode(want))
	}

	return res
}

// AssertJSONMissing checks that the fragment appears nowhere in the JSON
// body, as [Response.AssertJSONFragment] looks for it.
func (res *Response) AssertJSONMissing(fragment any) *Response {
	res.t.Helper()

	body, ok := res.decoded()
	if !ok {
		return res
	}
	want := normalize(res.t, fragment)
	if path, found := findFragment(body, want, ""); found {
		res.fail("%s contains the fragment %s, want it nowhere", subject(path), encode(want))
	}

	return res
}

// AssertJSONStructure checks that the JSON body has the keys a structure
// names, whatever their values. A list in the structure names keys, a map
// names keys with the structure of their values, and the key * gives the
// structure of every item of a list or object:
//
//	res.AssertJSONStructure(map[string]any{
//		"data": map[string]any{"*": []any{"id", "name", map[string]any{"team": []any{"id", "name"}}}},
//		"meta": []any{"total"},
//	})
func (res *Response) AssertJSONStructure(structure any) *Response {
	res.t.Helper()

	return res.assertStructure(structure, false)
}

// AssertExactJSONStructure checks that the JSON body has the keys a
// structure names, as [Response.AssertJSONStructure] does, and no others.
func (res *Response) AssertExactJSONStructure(structure any) *Response {
	res.t.Helper()

	return res.assertStructure(structure, true)
}

func (res *Response) assertStructure(structure any, exactly bool) *Response {
	res.t.Helper()

	body, ok := res.decoded()
	if !ok {
		return res
	}
	want := normalize(res.t, structure)
	if diff := structureDifference(res.t, body, want, "", exactly); diff != "" {
		res.fail("want the JSON body to have the structure %s, but %s", encode(want), diff)
	}

	return res
}

// AssertJSONMatches checks the JSON body with the assertions of a [JSON]:
//
//	client.GetJSON("/api/users/1").AssertJSONMatches(func(j *webtest.JSON) {
//		j.Equals("id", 1).
//			Equals("name", "Taylor").
//			Missing("password").
//			Scope("team", func(team *webtest.JSON) { team.Has("id").Etc() })
//	})
//
// The function must check every key of the body, or call [JSON.Etc] to
// allow the keys it doesn't check, so the test fails when the response
// gains a key it shouldn't have, such as a password hash.
func (res *Response) AssertJSONMatches(assert func(j *JSON)) *Response {
	res.t.Helper()

	if body, ok := res.decoded(); ok {
		res.matches(body, "the JSON body", assert, false)
	}

	return res
}

// matches runs assert on a JSON at the root of value.
func (res *Response) matches(value any, name string, assert func(j *JSON), etc bool) {
	res.t.Helper()

	root := &JSON{res: res, value: value, name: name, seen: map[string]bool{}, etc: etc}
	assert(root)
	root.checkSeen()
}

func (res *Response) decoded() (any, bool) {
	res.t.Helper()

	var body any
	if err := json.Unmarshal([]byte(res.Body), &body); err != nil {
		res.fail("body isn't JSON: %v", err)
		return nil, false
	}

	return body, true
}

// normalize turns a value into what decoding its JSON gives, so a struct
// compares equal to the body it encodes to.
func normalize(t testing.TB, value any) any {
	t.Helper()

	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("webtest: the expected value doesn't encode to JSON: %v", err)
	}

	var normalized any
	if err := json.Unmarshal(encoded, &normalized); err != nil {
		t.Fatalf("webtest: %v", err)
	}

	return normalized
}

// encode writes a decoded JSON value back as JSON, for a failure message.
func encode(value any) string {
	encoded, err := json.Marshal(value, json.Deterministic(true))
	if err != nil {
		return fmt.Sprint(value)
	}

	return string(encoded)
}

// passes decodes a JSON value into a T and runs check on it. It returns why
// the value fails, or "".
func passes[T any](value any, check func(T) bool) string {
	var decoded T
	encoded, err := json.Marshal(value)
	if err == nil {
		err = json.Unmarshal(encoded, &decoded)
	}
	if err != nil {
		return fmt.Sprintf("is %s, which doesn't decode into %s: %v", encode(value), reflect.TypeFor[T](), err)
	}
	if !check(decoded) {
		return fmt.Sprintf("is %s, which fails the check", encode(value))
	}

	return ""
}

// at returns the value at a dot path in a decoded JSON value. The path ""
// is the value itself.
func at(value any, path string) (any, bool) {
	if path == "" {
		return value, true
	}

	return dot.Get(value, path)
}

// join returns the dot path of key inside path.
func join(path, key string) string {
	switch {
	case path == "":
		return key
	case key == "":
		return path
	}

	return path + "." + key
}

// subject names the value at a dot path in a failure message.
func subject(path string) string {
	if path == "" {
		return "the JSON"
	}

	return strconv.Quote(path)
}

// keys returns the keys of a list or object: its indexes, or its keys in
// order. ok is false for any other value.
func keys(value any) (keys []string, ok bool) {
	switch value := value.(type) {
	case []any:
		for i := range value {
			keys = append(keys, strconv.Itoa(i))
		}
		return keys, true
	case map[string]any:
		return slices.Sorted(maps.Keys(value)), true
	}

	return nil, false
}

// length returns how many items a list or object has.
func length(value any) (int, bool) {
	switch value := value.(type) {
	case []any:
		return len(value), true
	case map[string]any:
		return len(value), true
	}

	return 0, false
}

// match is how a JSON value has to match the one a test expects.
type match int

const (
	// contains allows keys the expected value doesn't mention, and items
	// after those it lists.
	contains match = iota
	// exact allows nothing more.
	exact
	// similar allows nothing more either, and compares lists sorted.
	similar
)

func (m match) String() string {
	switch m {
	case exact:
		return "be exactly"
	case similar:
		return "be, with lists in any order,"
	}

	return "contain"
}

// difference describes where got first differs from want, as m matches
// them, or returns "" when they match.
func difference(got, want any, path string, m match) string {
	switch want := want.(type) {
	case map[string]any:
		object, ok := got.(map[string]any)
		if !ok {
			break
		}
		for _, key := range slices.Sorted(maps.Keys(want)) {
			value, found := object[key]
			if !found {
				return fmt.Sprintf("%q is missing", join(path, key))
			}
			if diff := difference(value, want[key], join(path, key), m); diff != "" {
				return diff
			}
		}
		if m == contains {
			return ""
		}
		for _, key := range slices.Sorted(maps.Keys(object)) {
			if _, named := want[key]; !named {
				return fmt.Sprintf("it has %q too", join(path, key))
			}
		}
		return ""
	case []any:
		items, ok := got.([]any)
		if !ok {
			break
		}
		for i, item := range want {
			if i >= len(items) {
				return fmt.Sprintf("%q is missing", join(path, strconv.Itoa(i)))
			}
			if diff := difference(items[i], item, join(path, strconv.Itoa(i)), m); diff != "" {
				return diff
			}
		}
		if m != contains && len(items) > len(want) {
			return fmt.Sprintf("%s has %d items, not %d", subject(path), len(items), len(want))
		}
		return ""
	}

	if reflect.DeepEqual(got, want) {
		return ""
	}

	return fmt.Sprintf("%s is %s", subject(path), encode(got))
}

// sorted returns a copy of a decoded JSON value with every list sorted by
// its items' JSON.
func sorted(value any) any {
	switch value := value.(type) {
	case []any:
		items := make([]any, len(value))
		for i, item := range value {
			items[i] = sorted(item)
		}
		slices.SortFunc(items, func(a, b any) int {
			return strings.Compare(encode(a), encode(b))
		})
		return items
	case map[string]any:
		object := make(map[string]any, len(value))
		for key, item := range value {
			object[key] = sorted(item)
		}
		return object
	}

	return value
}

// findFragment returns the dot path of the first value in got, from its
// root, that contains fragment, as [Response.AssertJSON] matches it.
func findFragment(got, fragment any, path string) (string, bool) {
	if difference(got, fragment, "", contains) == "" {
		return path, true
	}

	switch got := got.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(got)) {
			if found, ok := findFragment(got[key], fragment, join(path, key)); ok {
				return found, true
			}
		}
	case []any:
		for i, item := range got {
			if found, ok := findFragment(item, fragment, join(path, strconv.Itoa(i))); ok {
				return found, true
			}
		}
	}

	return "", false
}

// structureDifference describes where got first lacks a key that structure
// names, or, when exactly, has a key it doesn't name, or returns "". A list
// names keys and maps of keys, a map names keys with the structure of their
// values, nil names nothing, and the key * gives every item the structure.
func structureDifference(t testing.TB, got, structure any, path string, exactly bool) string {
	t.Helper()

	type named struct {
		key    string
		nested any
	}
	var names []named
	switch structure := structure.(type) {
	case nil:
		return ""
	case []any:
		for _, item := range structure {
			switch item := item.(type) {
			case string:
				names = append(names, named{key: item})
			case map[string]any:
				for _, key := range slices.Sorted(maps.Keys(item)) {
					names = append(names, named{key, item[key]})
				}
			default:
				t.Fatalf("webtest: a JSON structure lists keys and maps of keys, not %s", encode(item))
			}
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(structure)) {
			names = append(names, named{key, structure[key]})
		}
	default:
		t.Fatalf("webtest: a JSON structure is a list or a map of keys, not %s", encode(structure))
	}

	every := false
	for _, name := range names {
		if name.key == "*" {
			every = true
			items, ok := keys(got)
			if !ok {
				return fmt.Sprintf("%s is %s, not a list or object", subject(path), encode(got))
			}
			for _, item := range items {
				value, _ := at(got, item)
				if diff := structureDifference(t, value, name.nested, join(path, item), exactly); diff != "" {
					return diff
				}
			}
			continue
		}

		object, ok := got.(map[string]any)
		if !ok {
			return fmt.Sprintf("%s is %s, not an object with %q", subject(path), encode(got), name.key)
		}
		value, found := object[name.key]
		if !found {
			return fmt.Sprintf("%q is missing", join(path, name.key))
		}
		if diff := structureDifference(t, value, name.nested, join(path, name.key), exactly); diff != "" {
			return diff
		}
	}

	object, ok := got.(map[string]any)
	if !exactly || every || !ok {
		return ""
	}
	for _, key := range slices.Sorted(maps.Keys(object)) {
		if !slices.ContainsFunc(names, func(name named) bool { return name.key == key }) {
			return fmt.Sprintf("it has %q too", join(path, key))
		}
	}

	return ""
}
