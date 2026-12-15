package webtest

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.laravel.com/internal/dot"
	"go.laravel.com/internal/scalar"
)

// AssertJSON fails the test unless the response body is JSON containing want
// (any value that encodes to JSON, such as a struct or map), and returns res
// for chaining. Objects may include additional keys not listed in want, and
// arrays may include additional trailing items:
//
//	client.GetJSON("/api/users").AssertJSON(map[string]any{
//		"data": []any{map[string]any{"name": "Taylor"}, map[string]any{"name": "Abigail"}},
//	})
//
// Key order and number formatting are ignored. For strict equality with no
// extra keys or items, use [Response.AssertExactJSON].
func (res *Response) AssertJSON(want any) *Response {
	res.t.Helper()

	return res.assertJSON(want, contains)
}

// AssertExactJSON fails the test unless the response body is JSON equal to
// want with no extra keys or array items and with arrays in the same order,
// and returns res for chaining. Key order and number formatting are ignored.
func (res *Response) AssertExactJSON(want any) *Response {
	res.t.Helper()

	return res.assertJSON(want, exact)
}

// AssertSimilarJSON fails the test unless the response body is JSON equal to
// want, like [Response.AssertExactJSON], except array element order is
// ignored, and returns res for chaining.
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
	expected := normalize(res.t, want, exactIntegers)
	if m == similar {
		got, expected = sorted(got), sorted(expected)
	}
	if diff := difference(got, expected, "", m); diff != "" {
		res.fail("want the JSON body to %s %s, but %s", m, encode(expected), diff)
	}

	return res
}

// AssertJSONPath fails the test unless the JSON value at dot path (such as
// "data.0.name") equals want after normalizing want through JSON encoding, and
// returns res for chaining.
func (res *Response) AssertJSONPath(path string, want any) *Response {
	res.t.Helper()

	got, ok := res.jsonAt(path)
	if !ok {
		return res
	}
	expected := normalize(res.t, want, exactIntegers)
	if diff := difference(got, expected, path, exact); diff != "" {
		res.fail("want %s to be %s, but %s", subject(path), encode(expected), diff)
	}

	return res
}

// AssertJSONPathWhere fails the test unless the JSON value at dot path decodes
// into type T and satisfies check, and returns res for chaining:
//
//	res.AssertJSONPathWhere("meta.total", func(total int) bool { return total > 10 })
func (res *Response) AssertJSONPathWhere[T any](path string, check func(T) bool) *Response {
	res.t.Helper()

	got, ok := res.jsonAt(path)
	if !ok {
		return res
	}
	if problem := passes(got, check); problem != "" {
		res.fail("%s %s", subject(path), problem)
	}

	return res
}

// AssertJSONMissingPath fails the test if the JSON body has a value at dot
// path (a JSON null counts as present), and returns res for chaining.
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

// AssertJSONCount fails the test unless the JSON array or object at dot path
// has exactly n items, and returns res for chaining. Pass "" to count the root
// value itself:
//
//	client.GetJSON("/api/users").AssertJSONCount("data", 3)
func (res *Response) AssertJSONCount(path string, n int) *Response {
	res.t.Helper()

	got, ok := res.jsonAt(path)
	if !ok {
		return res
	}
	switch items, countable := keys(got); {
	case !countable:
		res.fail("%s is %s, not a list or object of %d items", subject(path), encode(got), n)
	case len(items) != n:
		res.fail("%s has %d items, want %d", subject(path), len(items), n)
	}

	return res
}

// AssertJSONFragment fails the test unless fragment appears anywhere within
// the JSON body (matched by containment, as in [Response.AssertJSON]), and
// returns res for chaining:
//
//	res.AssertJSONFragment(map[string]any{"name": "Taylor", "role": "admin"})
func (res *Response) AssertJSONFragment(fragment any) *Response {
	res.t.Helper()

	body, ok := res.decoded()
	if !ok {
		return res
	}
	want := normalize(res.t, fragment, exactIntegers)
	if _, found := findFragment(body, want, ""); !found {
		res.fail("the JSON body doesn't contain the fragment %s", encode(want))
	}

	return res
}

// AssertJSONMissing fails the test if fragment appears anywhere within the
// JSON body (matched as in [Response.AssertJSONFragment]), and returns res for
// chaining.
func (res *Response) AssertJSONMissing(fragment any) *Response {
	res.t.Helper()

	body, ok := res.decoded()
	if !ok {
		return res
	}
	want := normalize(res.t, fragment, exactIntegers)
	if path, found := findFragment(body, want, ""); found {
		res.fail("%s contains the fragment %s, want it nowhere", subject(path), encode(want))
	}

	return res
}

// AssertJSONStructure fails the test unless the JSON body contains all keys
// described by structure regardless of their values, and returns res for
// chaining. Slices list required key names, maps associate keys with nested
// structures, and "*" applies a nested structure to every element of an array
// or object:
//
//	res.AssertJSONStructure(map[string]any{
//		"data": map[string]any{"*": []any{"id", "name", map[string]any{"team": []any{"id", "name"}}}},
//		"meta": []any{"total"},
//	})
func (res *Response) AssertJSONStructure(structure any) *Response {
	res.t.Helper()

	return res.assertStructure(structure, false)
}

// AssertExactJSONStructure fails the test unless the JSON body matches
// structure, like [Response.AssertJSONStructure], with no extra keys, and
// returns res for chaining.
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

// AssertJSONMatches inspects the JSON response body with a fluent [*JSON]
// callback and returns res for chaining:
//
//	client.GetJSON("/api/users/1").AssertJSONMatches(func(j *webtest.JSON) {
//		j.Equals("id", 1).
//			Equals("name", "Taylor").
//			Missing("password").
//			Scope("team", func(team *webtest.JSON) { team.Has("id").Etc() })
//	})
//
// The callback must check every top-level key of the body or call [JSON.Etc],
// ensuring tests catch unexpected fields such as leaked sensitive attributes.
func (res *Response) AssertJSONMatches(assert func(j *JSON)) *Response {
	res.t.Helper()

	if body, ok := res.decoded(); ok {
		res.matches(body, "the JSON body", assert, false, exactIntegers)
	}

	return res
}

// matches runs assert on a JSON at the root of value.
func (res *Response) matches(value any, name string, assert func(j *JSON), etc bool, numbers json.Options) {
	res.t.Helper()

	root := &JSON{res: res, value: value, name: name, seen: map[string]bool{}, etc: etc, numbers: numbers}
	assert(root)
	root.checkSeen()
}

// jsonAt returns the value at a dot path in the JSON body, and fails the
// test when there's none.
func (res *Response) jsonAt(path string) (any, bool) {
	res.t.Helper()

	body, ok := res.decoded()
	if !ok {
		return nil, false
	}
	got, found := at(body, path)
	if !found {
		res.fail("the JSON body has nothing at %q", path)
	}

	return got, found
}

func (res *Response) decoded() (any, bool) {
	res.t.Helper()

	var body any
	if err := json.Unmarshal([]byte(res.Body), &body, exactIntegers); err != nil {
		res.fail("body isn't JSON: %v", err)
		return nil, false
	}

	return body, true
}

var exactIntegers = integerDecoding(true)

// integerDecoding keeps large integers as decimal digits so IDs one apart
// don't round to the same float64. Inertia only wraps integer literals,
// while JSON assertions also match equivalent forms such as 1e18.
func integerDecoding(includeDecimals bool) json.Options {
	return json.WithUnmarshalers(json.UnmarshalFromFunc(func(dec *jsontext.Decoder, value *any) error {
		if dec.PeekKind() != '0' {
			return errors.ErrUnsupported
		}
		tok, err := dec.ReadToken()
		if err != nil {
			return err
		}
		raw := tok.String()
		if unsafeInteger(raw) {
			*value = bigInt(raw)
			return nil
		}

		n, err := tok.Float()
		if err != nil {
			return err
		}
		*value = n
		if includeDecimals && math.Abs(n) >= 1<<53 {
			if exact, ok := scalar.ParseRat(raw); ok && exact.IsInt() {
				*value = bigInt(exact.Num().String())
			}
		}
		return nil
	}))
}

// normalize turns a value into what decoding its JSON gives, so a struct
// compares equal to the body it encodes to.
func normalize(t testing.TB, value any, opts ...json.Options) any {
	t.Helper()

	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("webtest: the expected value doesn't encode to JSON: %v", err)
	}
	var normalized any
	if err := json.Unmarshal(encoded, &normalized, opts...); err != nil {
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
