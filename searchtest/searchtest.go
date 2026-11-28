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
// regard to case, and applying the search's filters and orders. It ranks
// semantic and hybrid searches by the cosine similarity of the documents'
// embeddings.
package searchtest

import (
	"cmp"
	"context"
	"encoding"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/internal/fake"
	"go.laravel.com/internal/hooks"
	"go.laravel.com/model"
	"go.laravel.com/search"
)

// Fake is a search engine that keeps each index's documents in memory.
// Assertions report failures on the test of the client passed to [New]. Fake
// is safe for concurrent use.
type Fake struct {
	t testing.TB

	mu      sync.Mutex
	indexes map[reflect.Type]map[string]map[string]any
	fields  map[reflect.Type]*search.Index
}

// New installs a [Fake] in place of the search engine of the application that
// client tests, and returns it. Once it's installed, model writes sync the
// fake's index, and searches ask it. New fails the test if a search fake is
// already installed, and panics if client.Context does not carry a test
// client.
func New(client interface{ Context() context.Context }) *Fake {
	f := &Fake{indexes: map[reflect.Type]map[string]map[string]any{}, fields: map[reflect.Type]*search.Index{}}
	ctx := client.Context()
	t := fake.Test(ctx, "searchtest.New")
	t.Helper()
	if !hooks.InstallSearchFake(ctx, f) {
		t.Fatalf("searchtest.New: the application under test has a search fake already, from an earlier call: keep the fake that call returned, and assert on it")
	}
	f.t = t

	return f
}

// Upsert stores documents in the index.
func (f *Fake) Upsert(_ context.Context, index *search.Index, documents []search.Document) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	held := f.index(index)
	for _, d := range documents {
		held[keyString(d.Key)] = maps.Clone(d.Values)
	}

	return nil
}

// Delete removes the documents with keys from the index.
func (f *Fake) Delete(_ context.Context, index *search.Index, keys []any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	held := f.index(index)
	for _, key := range keys {
		delete(held, keyString(key))
	}

	return nil
}

// Flush removes every document from the index.
func (f *Fake) Flush(_ context.Context, index *search.Index) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	clear(f.index(index))

	return nil
}

// SyncIndex creates the index when it's missing.
func (f *Fake) SyncIndex(_ context.Context, index *search.Index) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.index(index)

	return nil
}

// DeleteIndex removes the index called name, with its documents.
func (f *Fake) DeleteIndex(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for t, index := range f.fields {
		if index.Name == name {
			delete(f.indexes, t)
			delete(f.fields, t)
		}
	}

	return nil
}

// Search returns the keys of the documents that pass the search's filters
// and match it. A text search matches the documents whose text fields
// contain the terms as typed, ignoring case, in the search's order and then
// with the newest key first. A semantic search matches the documents whose
// embedding is at least the search's least cosine similarity to the terms'
// embedding, most similar first. A hybrid search fuses both by their
// weighted reciprocal ranks, as the database engine does.
func (f *Fake) Search(_ context.Context, index *search.Index, request search.Request) (search.Hits, error) {
	f.mu.Lock()
	var text, similar []map[string]any
	similarity := map[string]float64{}
	embedding, _ := index.Embedding()
	for _, d := range f.index(index) {
		if !passes(d, request.Filters) {
			continue
		}
		if request.Mode != search.SemanticSearch && matches(index, d, request.Terms) {
			text = append(text, d)
		}
		if vector, ok := d[embedding.Column].(db.Vector); ok && request.Mode != search.TextSearch {
			if s := cosine(vector, request.Vector); s >= request.MinSimilarity {
				similar = append(similar, d)
				similarity[keyString(d[index.Key.Column])] = s
			}
		}
	}
	f.mu.Unlock()

	orders := request.Orders
	if len(orders) == 0 {
		orders = []search.Order{{Column: index.Key.Column, Desc: true}}
	}
	slices.SortStableFunc(text, func(a, b map[string]any) int {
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
	slices.SortStableFunc(similar, func(a, b map[string]any) int {
		key := index.Key.Column
		return cmp.Or(cmp.Compare(similarity[keyString(b[key])], similarity[keyString(a[key])]), compare(b[key], a[key]))
	})
	matched := [...][]map[string]any{text, similar, nil}[request.Mode]
	if request.Mode == search.HybridSearch {
		matched = fuse(index, text, similar, request.TextWeight, request.SemanticWeight)
	}

	hits := search.Hits{Keys: []string{}, Total: len(matched), Raw: map[string]any{}}
	page := matched[min(request.Offset, len(matched)):]
	page = page[:min(request.Limit, len(page))]
	for _, d := range page {
		hits.Keys = append(hits.Keys, fmt.Sprint(d[index.Key.Column]))
	}

	return hits, nil
}

// index returns the documents of index by key. f.mu is held.
func (f *Fake) index(index *search.Index) map[string]map[string]any {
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

// keyString returns a model's key as text, as documents hold it.
func keyString(key any) string {
	if text, ok := key.(encoding.TextMarshaler); ok {
		if b, err := text.MarshalText(); err == nil {
			return string(b)
		}
	}

	return fmt.Sprint(key)
}

// matches reports whether one of the document d's text fields matches terms.
func matches(index *search.Index, d map[string]any, terms string) bool {
	terms = strings.ToLower(terms)
	for _, f := range index.Fields {
		if f.Match == search.NoMatch {
			continue
		}
		if text := strings.ToLower(fmt.Sprint(d[f.Column])); f.Match == search.Prefix && strings.HasPrefix(text, terms) || f.Match != search.Prefix && strings.Contains(text, terms) {
			return true
		}
	}

	return false
}

// cosine returns the cosine similarity of two vectors, or -1 when they differ
// in length or one has no direction.
func cosine(a, b db.Vector) float64 {
	if len(a) != len(b) {
		return -1
	}
	var dot, x, y float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		x += float64(a[i]) * float64(a[i])
		y += float64(b[i]) * float64(b[i])
	}
	if x == 0 || y == 0 {
		return -1
	}

	return dot / math.Sqrt(x*y)
}

// fuse returns the documents of the text and semantic rankings, at most 1,000
// of each, by weighted reciprocal rank fusion: the document at rank r, from
// 1, scores weight / (60 + r) in each ranking, and the highest sums come
// first, with ties newest key first.
func fuse(index *search.Index, text, semantic []map[string]any, textWeight, semanticWeight float64) []map[string]any {
	key := index.Key.Column
	scores := map[string]float64{}
	var fused []map[string]any
	for _, r := range []struct {
		ranked []map[string]any
		weight float64
	}{{text, textWeight}, {semantic, semanticWeight}} {
		for rank, d := range r.ranked[:min(len(r.ranked), 1000)] {
			k := keyString(d[key])
			if _, ok := scores[k]; !ok {
				fused = append(fused, d)
			}
			scores[k] += r.weight / float64(60+rank+1)
		}
	}
	slices.SortStableFunc(fused, func(a, b map[string]any) int {
		return cmp.Or(cmp.Compare(scores[keyString(b[key])], scores[keyString(a[key])]), compare(b[key], a[key]))
	})

	return fused[:min(len(fused), 1000)]
}

// passes reports whether the document d passes every filter.
func passes(d map[string]any, filters []search.Filter) bool {
	for _, filter := range filters {
		value := d[filter.Column]
		var keep bool
		switch filter.Op {
		case search.In, search.NotIn:
			in := slices.ContainsFunc(filter.Value.([]any), func(v any) bool { return compare(value, v) == 0 })
			keep = in == (filter.Op == search.In)
		default:
			c := compare(value, filter.Value)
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
