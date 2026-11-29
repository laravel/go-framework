package search_test

import (
	"cmp"
	"context"
	"encoding"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/search"
)

// memory is an engine that keeps each index's documents, so a test can
// check what syncs send to the index. Its searches find nothing.
type memory struct {
	t testing.TB

	mu      sync.Mutex
	indexes map[reflect.Type]map[string]map[string]any
	fields  map[reflect.Type]*search.Index
}

// newMemory puts a memory engine in place of the client's search engine.
func newMemory(t testing.TB, client *laraveltest.Client) *memory {
	m := &memory{t: t, indexes: map[reflect.Type]map[string]map[string]any{}, fields: map[reflect.Type]*search.Index{}}
	search.UseEngine(client.Context(), m)

	return m
}

func (m *memory) Upsert(_ context.Context, index *search.Index, documents []search.Document) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	held := m.index(index)
	for _, d := range documents {
		held[keyString(d.Key)] = maps.Clone(d.Values)
	}

	return nil
}

func (m *memory) Delete(_ context.Context, index *search.Index, keys []any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	held := m.index(index)
	for _, key := range keys {
		delete(held, keyString(key))
	}

	return nil
}

func (m *memory) Search(context.Context, *search.Index, search.Request) (search.Hits, error) {
	return search.Hits{Keys: []string{}}, nil
}

func (m *memory) Flush(_ context.Context, index *search.Index) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	clear(m.index(index))

	return true, nil
}

func (m *memory) SyncIndex(_ context.Context, index *search.Index) (search.Synced, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.index(index)

	return search.IndexUpToDate, nil
}

func (m *memory) DeleteIndex(_ context.Context, name string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for t, index := range m.fields {
		if index.Name == name {
			delete(m.indexes, t)
			delete(m.fields, t)
		}
	}

	return true, nil
}

// index returns the documents of index by key. m.mu is held.
func (m *memory) index(index *search.Index) map[string]map[string]any {
	m.fields[index.Model] = index
	held, ok := m.indexes[index.Model]
	if !ok {
		held = map[string]map[string]any{}
		m.indexes[index.Model] = held
	}

	return held
}

// Documents returns the documents in T's index, with the newest key first.
func (m *memory) Documents[T any]() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	documents := slices.Collect(maps.Values(m.indexes[reflect.TypeFor[T]()]))
	if index, ok := m.fields[reflect.TypeFor[T]()]; ok {
		slices.SortFunc(documents, func(a, b map[string]any) int {
			x, xInt := b[index.Key.Column].(int64)
			y, yInt := a[index.Key.Column].(int64)
			if xInt && yInt {
				return cmp.Compare(x, y)
			}
			return strings.Compare(fmt.Sprint(b[index.Key.Column]), fmt.Sprint(a[index.Key.Column]))
		})
	}

	return documents
}

// AssertIndexed fails the test unless the index holds a document for the
// model v.
func (m *memory) AssertIndexed(v any) {
	m.t.Helper()
	if t, key := keyOf(v); !m.holds(t, key) {
		m.t.Errorf("the index of %s has no document for the key %v", t, key)
	}
}

// AssertNotIndexed fails the test if the index holds a document for the
// model v.
func (m *memory) AssertNotIndexed(v any) {
	m.t.Helper()
	if t, key := keyOf(v); m.holds(t, key) {
		m.t.Errorf("the index of %s has a document for the key %v, but it shouldn't", t, key)
	}
}

// AssertNothingIndexed fails the test if T's index holds any document.
func (m *memory) AssertNothingIndexed[T any]() {
	m.t.Helper()
	if n := len(m.Documents[T]()); n > 0 {
		m.t.Errorf("the index of %s has %d documents, but it should have none", reflect.TypeFor[T](), n)
	}
}

func (m *memory) holds(t reflect.Type, key any) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.indexes[t][keyString(key)]

	return ok
}

// keyOf returns the model type of v and its key.
func keyOf(v any) (reflect.Type, any) {
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer {
		rv = rv.Elem()
	}
	field, err := model.KeyField(rv.Type())
	if err != nil {
		panic(err)
	}

	return rv.Type(), rv.FieldByIndex(field.Index).Interface()
}

// keyString returns a key as text, as documents hold it.
func keyString(key any) string {
	if text, ok := key.(encoding.TextMarshaler); ok {
		if b, err := text.MarshalText(); err == nil {
			return string(b)
		}
	}

	return fmt.Sprint(key)
}
