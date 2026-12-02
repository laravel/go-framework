package webtest

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// JSON provides fluent assertions over a decoded JSON value passed to
// [Response.AssertJSONMatches] or [Response.AssertInertiaMatches]. Every
// assertion reports failures on the test and returns j for chaining:
//
//	client.GetJSON("/api/users").AssertJSONMatches(func(j *webtest.JSON) {
//		j.Count("data", 2).
//			First("data", func(user *webtest.JSON) { user.Equals("name", "Taylor").Missing("password").Etc() }).
//			Each("data", func(user *webtest.JSON) { user.Where("id", func(id int) bool { return id > 0 }).Etc() }).
//			Scope("meta", func(meta *webtest.JSON) { meta.Equals("total", 2) })
//	})
//
// Paths use dot notation such as "data.0.name", with array indexes starting at
// 0. Inside [JSON.Scope], [JSON.First], and [JSON.Each], paths are relative to
// the scoped value, and "" refers to that value itself.
//
// Each callback must inspect every key of its object or list, or call
// [JSON.Etc] to allow unchecked keys. Any assertion marks the top-level key
// of its path as checked.
type JSON struct {
	res *Response
	// value is the whole JSON, and name says what it is in a failure.
	value any
	name  string
	// path is where the value this JSON checks sits in the whole JSON.
	path string
	// seen are the keys of the value that assertions have checked.
	seen            map[string]bool
	etc             bool
	preserveBigInts bool
}

// Has fails the test unless path exists (including when its value is null),
// and returns j for chaining.
func (j *JSON) Has(path string) *JSON {
	j.res.t.Helper()

	j.expect(path)

	return j
}

// HasAny fails the test unless at least one of paths exists, and returns j for
// chaining.
func (j *JSON) HasAny(paths ...string) *JSON {
	j.res.t.Helper()

	found := false
	for _, path := range paths {
		if _, ok := j.get(path); ok {
			found = true
		}
	}
	if !found {
		full := make([]string, len(paths))
		for i, path := range paths {
			full[i] = join(j.path, path)
		}
		j.res.fail("want %s to have one of %q", j.name, full)
	}

	return j
}

// Missing fails the test if path exists (a JSON null counts as present), and
// returns j for chaining.
func (j *JSON) Missing(path string) *JSON {
	j.res.t.Helper()

	if got, found := j.get(path); found {
		j.res.fail("want %s to have nothing, but it's %s", j.where(path), encode(got))
	}

	return j
}

// Equals fails the test unless the value at path equals want after normalizing
// want through JSON encoding, and returns j for chaining. Object key order is
// ignored, while array element order must match.
func (j *JSON) Equals(path string, want any) *JSON {
	j.res.t.Helper()

	got, ok := j.expect(path)
	if !ok {
		return j
	}
	if path == "" {
		j.etc = true
	}
	expected := normalizeFor(j.res.t, want, j.preserveBigInts)
	if diff := difference(got, expected, join(j.path, path), exact); diff != "" {
		j.res.fail("want %s to be %s, but %s", j.where(path), encode(expected), diff)
	}

	return j
}

// Where fails the test unless the value at path decodes into type T and
// satisfies check, and returns j for chaining. Return true from check to
// assert only the value's type:
//
//	j.Where("age", func(age int) bool { return age >= 18 })
//	j.Where("nickname", func(*string) bool { return true })
func (j *JSON) Where[T any](path string, check func(T) bool) *JSON {
	j.res.t.Helper()

	got, ok := j.expect(path)
	if !ok {
		return j
	}
	if path == "" {
		j.etc = true
	}
	if problem := passes(got, check); problem != "" {
		j.res.fail("%s %s", j.where(path), problem)
	}

	return j
}

// Contains fails the test unless the array or object at path contains an
// element or value equal to item (normalized through JSON encoding), and
// returns j for chaining.
func (j *JSON) Contains(path string, item any) *JSON {
	j.res.t.Helper()

	got, ok := j.expect(path)
	if !ok {
		return j
	}
	want := normalizeFor(j.res.t, item, j.preserveBigInts)
	var items []any
	switch got := got.(type) {
	case []any:
		items = got
	case map[string]any:
		for _, value := range got {
			items = append(items, value)
		}
	default:
		j.res.fail("want %s to be a list or object, but it's %s", j.where(path), encode(got))
		return j
	}
	if !slices.ContainsFunc(items, func(item any) bool { return reflect.DeepEqual(item, want) }) {
		j.res.fail("want %s to contain %s", j.where(path), encode(want))
	}

	return j
}

// Count fails the test unless the array or object at path has exactly n items,
// and returns j for chaining.
func (j *JSON) Count(path string, n int) *JSON {
	j.res.t.Helper()

	return j.count(path, n, n, fmt.Sprint(n))
}

// CountBetween fails the test unless the array or object at path has between
// least and most items inclusive, and returns j for chaining.
func (j *JSON) CountBetween(path string, least, most int) *JSON {
	j.res.t.Helper()

	return j.count(path, least, most, fmt.Sprintf("%d to %d", least, most))
}

func (j *JSON) count(path string, least, most int, want string) *JSON {
	j.res.t.Helper()

	if items, ok := j.items(path); ok && (len(items) < least || len(items) > most) {
		j.res.fail("want %s to have %s items, but it has %d", j.where(path), want, len(items))
	}

	return j
}

// Scope runs assert against the array or object at path with relative paths,
// and returns j for chaining. The callback must check every key of the scoped
// value or call [JSON.Etc].
func (j *JSON) Scope(path string, assert func(j *JSON)) *JSON {
	j.res.t.Helper()

	if _, ok := j.items(path); ok {
		if path == "" {
			j.etc = true
		}
		j.scope(join(j.path, path), assert)
	}

	return j
}

// First runs assert against the first item of the array or object at path (the
// lowest-sorting key for an object), failing if it is empty, and returns j for
// chaining. The callback must check every key of that item or call [JSON.Etc].
func (j *JSON) First(path string, assert func(j *JSON)) *JSON {
	j.res.t.Helper()

	items, ok := j.items(path)
	switch {
	case !ok:
	case len(items) == 0:
		j.res.fail("want %s to have an item, but it's empty", j.where(path))
	default:
		if path == "" {
			j.seen[items[0]] = true
		}
		j.scope(join(join(j.path, path), items[0]), assert)
	}

	return j
}

// Each runs assert against every item of the array or object at path, failing
// if it is empty, and returns j for chaining. The callback must check every
// key of each item or call [JSON.Etc].
func (j *JSON) Each(path string, assert func(j *JSON)) *JSON {
	j.res.t.Helper()

	items, ok := j.items(path)
	if ok && len(items) == 0 {
		j.res.fail("want %s to have an item, but it's empty", j.where(path))
	}
	for _, item := range items {
		if path == "" {
			j.seen[item] = true
		}
		j.scope(join(join(j.path, path), item), assert)
	}

	return j
}

// Etc permits unchecked keys on the current JSON value and returns j for
// chaining.
func (j *JSON) Etc() *JSON {
	j.etc = true

	return j
}

func (j *JSON) scope(path string, assert func(j *JSON)) {
	j.res.t.Helper()

	scoped := &JSON{res: j.res, value: j.value, name: j.name, path: path, seen: map[string]bool{}, preserveBigInts: j.preserveBigInts}
	assert(scoped)
	scoped.checkSeen()
}

// checkSeen fails when an assertion didn't check a key of the value, unless
// Etc allowed it.
func (j *JSON) checkSeen() {
	j.res.t.Helper()

	if j.etc {
		return
	}
	value, _ := at(j.value, j.path)
	all, _ := keys(value)
	var unchecked []string
	for _, key := range all {
		if !j.seen[key] {
			unchecked = append(unchecked, join(j.path, key))
		}
	}
	if len(unchecked) > 0 {
		j.res.fail("%s has keys that no assertion checks: %q. Check them, or call Etc() to allow them", j.where(""), unchecked)
	}
}

// get returns the value at the path, and marks the key it starts with as
// checked.
func (j *JSON) get(path string) (any, bool) {
	if key, _, _ := strings.Cut(path, "."); key != "" {
		j.seen[key] = true
	}

	return at(j.value, join(j.path, path))
}

func (j *JSON) expect(path string) (any, bool) {
	j.res.t.Helper()

	got, found := j.get(path)
	if !found {
		j.res.fail("want %s to have a value, but it has nothing there", j.where(path))
	}

	return got, found
}

// items returns the keys of the list or object at the path.
func (j *JSON) items(path string) ([]string, bool) {
	j.res.t.Helper()

	got, found := j.expect(path)
	if !found {
		return nil, false
	}
	items, ok := keys(got)
	if !ok {
		j.res.fail("want %s to be a list or object, but it's %s", j.where(path), encode(got))
	}

	return items, ok
}

// where names the value at the path for a failure message.
func (j *JSON) where(path string) string {
	if full := join(j.path, path); full != "" {
		return fmt.Sprintf("%q in %s", full, j.name)
	}

	return j.name
}
