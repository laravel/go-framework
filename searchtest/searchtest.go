// Package searchtest replaces an application's search engine with a [Fake]
// that keeps documents in memory, so tests can check what reaches the index
// without a search service.
//
// Install a fake on a test client with [New], then write models and assert on
// the index:
//
//	func TestPublishingAPostIndexesIt(t *testing.T) {
//		client := laraveltest.New(t, bootstrap.Options(), laraveltest.RefreshDatabase)
//		index := searchtest.New(client)
//		post := client.Create(factories.Post)
//
//		client.Post(fmt.Sprintf("/posts/%d/publish", post.ID), nil).AssertRedirect("/posts")
//
//		index.AssertIndexed(post)
//	}
//
// The fake answers searches too, matching the terms in each text field without
// regard to case, and applying the search's filters and orders.
package searchtest

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.laravel.com/internal/fake"
	"go.laravel.com/internal/searchengine"
	"go.laravel.com/model"
)

// Fake is a search engine that keeps each index's documents in memory.
// Assertions report failures on the test of the client passed to [New]. Fake
// is safe for concurrent use.
type Fake struct {
	t testing.TB

	mu      sync.Mutex
	indexes map[reflect.Type]map[string]map[string]any
	fields  map[reflect.Type]*searchengine.Index
}

// New installs a [Fake] in place of the search engine of the application that
// client tests, and returns it. Once it's installed, model writes sync the
// fake's index, and searches ask it. New fails the test if a search fake is
// already installed, and panics if client.Context does not carry a test
// client.
func New(client interface{ Context() context.Context }) *Fake {
	f := &Fake{indexes: map[reflect.Type]map[string]map[string]any{}, fields: map[reflect.Type]*searchengine.Index{}}
	ctx := client.Context()
	t := fake.Test(ctx, "searchtest.New")
	t.Helper()
	if !searchengine.InstallFake(ctx, f) {
		t.Fatalf("searchtest.New: the application under test has a search fake already, from an earlier call: keep the fake that call returned, and assert on it")
	}
	f.t = t

	return f
}

// Upsert stores documents in the index.
func (f *Fake) Upsert(_ context.Context, index *searchengine.Index, documents []searchengine.Document) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	held := f.index(index)
	for _, d := range documents {
		held[keyString(d.Key)] = maps.Clone(d.Values)
	}

	return nil
}

// Delete removes the documents with keys from the index.
func (f *Fake) Delete(_ context.Context, index *searchengine.Index, keys []any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	held := f.index(index)
	for _, key := range keys {
		delete(held, keyString(key))
	}

	return nil
}

// Flush removes every document from the index.
func (f *Fake) Flush(_ context.Context, index *searchengine.Index) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	clear(f.index(index))

	return nil
}

// Search returns the keys of the documents whose text fields contain the
// terms as typed, ignoring case, that pass the search's filters, in the
// search's order and then with the newest key first.
func (f *Fake) Search(_ context.Context, index *searchengine.Index, search searchengine.Search) (searchengine.Hits, error) {
	f.mu.Lock()
	var matched []map[string]any
	for _, d := range f.index(index) {
		if matches(index, d, search) {
			matched = append(matched, d)
		}
	}
	f.mu.Unlock()

	orders := search.Orders
	if len(orders) == 0 {
		orders = []searchengine.Order{{Column: index.Key.Column, Desc: true}}
	}
	slices.SortStableFunc(matched, func(a, b map[string]any) int {
		for _, o := range orders {
			if c := compare(a[o.Column], b[o.Column]); c != 0 {
				if o.Desc {
					return -c
				}
				return c
			}
		}
		return compare(b[index.Key.Column], a[index.Key.Column])
	})

	hits := searchengine.Hits{Keys: []any{}, Total: len(matched)}
	page := matched[min(search.Offset, len(matched)):]
	if search.Limit > 0 {
		page = page[:min(search.Limit, len(page))]
	}
	for _, d := range page {
		hits.Keys = append(hits.Keys, d[index.Key.Column])
	}

	return hits, nil
}

// index returns the documents of index by key. f.mu is held.
func (f *Fake) index(index *searchengine.Index) map[string]map[string]any {
	f.fields[index.Model] = index
	held, ok := f.indexes[index.Model]
	if !ok {
		held = map[string]map[string]any{}
		f.indexes[index.Model] = held
	}

	return held
}

// Documents returns the documents in T's index, each its key and tagged
// fields under their columns, with the newest key first. Times are Unix
// seconds, as the index holds them.
func (f *Fake) Documents[T any]() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	documents := slices.Collect(maps.Values(f.indexes[reflect.TypeFor[T]()]))
	if index, ok := f.fields[reflect.TypeFor[T]()]; ok {
		slices.SortFunc(documents, func(a, b map[string]any) int {
			return compare(b[index.Key.Column], a[index.Key.Column])
		})
	}

	return documents
}

// AssertIndexed fails the test unless the index holds a document for m, a
// model or a pointer to one.
func (f *Fake) AssertIndexed(m any) {
	f.t.Helper()
	t, key := keyOf(m)
	if !f.holds(t, key) {
		f.t.Errorf("searchtest: the index of %s has no document for the key %v, but it has %s", t, key, f.keys(t))
	}
}

// AssertNotIndexed fails the test if the index holds a document for m, a model
// or a pointer to one.
func (f *Fake) AssertNotIndexed(m any) {
	f.t.Helper()
	t, key := keyOf(m)
	if f.holds(t, key) {
		f.t.Errorf("searchtest: the index of %s has a document for the key %v, but it shouldn't", t, key)
	}
}

// AssertNothingIndexed fails the test if T's index holds any document.
func (f *Fake) AssertNothingIndexed[T any]() {
	f.t.Helper()
	t := reflect.TypeFor[T]()
	f.mu.Lock()
	n := len(f.indexes[t])
	f.mu.Unlock()
	if n > 0 {
		f.t.Errorf("searchtest: the index of %s has %s, but it should have no documents", t, f.keys(t))
	}
}

func (f *Fake) holds(t reflect.Type, key any) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.indexes[t][keyString(key)]

	return ok
}

// keys describes the keys of t's index.
func (f *Fake) keys(t reflect.Type) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	keys := slices.Sorted(maps.Keys(f.indexes[t]))
	if len(keys) == 0 {
		return "no documents"
	}

	return "documents for the keys " + strings.Join(keys, ", ")
}

// keyOf returns the model type of m and its key.
func keyOf(m any) (reflect.Type, any) {
	v := reflect.ValueOf(m)
	for v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	field, err := model.KeyField(v.Type())
	if err != nil {
		panic(fmt.Sprintf("searchtest: %v", err))
	}

	return v.Type(), v.FieldByIndex(field.Index).Interface()
}

func keyString(key any) string {
	return fmt.Sprint(searchengine.Value(key))
}

// matches reports whether the document d matches the search.
func matches(index *searchengine.Index, d map[string]any, search searchengine.Search) bool {
	terms := strings.ToLower(search.Terms)
	found := false
	for _, f := range index.Fields {
		if f.Match == searchengine.NoMatch {
			continue
		}
		if text := strings.ToLower(fmt.Sprint(d[f.Column])); f.Match == searchengine.Prefix && strings.HasPrefix(text, terms) || f.Match != searchengine.Prefix && strings.Contains(text, terms) {
			found = true
			break
		}
	}
	if !found {
		return false
	}

	for _, filter := range search.Filters {
		value := d[filter.Column]
		var keep bool
		switch filter.Op {
		case searchengine.In, searchengine.NotIn:
			in := slices.ContainsFunc(searchengine.Values(filter.Value), func(v any) bool { return compare(value, v) == 0 })
			keep = in == (filter.Op == searchengine.In)
		default:
			c := compare(value, searchengine.Value(filter.Value))
			keep = [...]bool{c == 0, c != 0, c < 0, c <= 0, c > 0, c >= 0}[filter.Op]
		}
		if !keep {
			return false
		}
	}

	return true
}

// compare orders two values as an index holds them: numbers by value, then
// strings, with nil first.
func compare(a, b any) int {
	if x, ok := number(a); ok {
		if y, ok := number(b); ok {
			return cmp.Compare(x, y)
		}
	}
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return -1
	case b == nil:
		return 1
	}

	return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case int64:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float64:
		return n, true
	case bool:
		if n {
			return 1, true
		}
		return 0, true
	}

	return 0, false
}
