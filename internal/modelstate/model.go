// Package modelstate shares a model's instance data with the database scanner
// and the response encoders without importing the model package.
package modelstate

import (
	"context"
	"database/sql"
	"reflect"
	"slices"
	"weak"
)

// OnRollback runs restore if the transaction or savepoint that ctx is in ends
// without committing. It needs a ctx that db.InTransaction reports true for.
// Package db sets it.
var OnRollback func(ctx context.Context, restore func())

// Model records which relationships Laravel loaded, which connection returned
// the row, and the column values read from the database. Embed it as a value in
// a model struct.
type Model struct {
	pool     weak.Pointer[sql.DB] `json:"-"`
	loaded   *relation            `json:"-"`
	original *Original            `json:"-"`
}

// The list is immutable so loading another relationship on a copy of a
// model leaves the original's loaded relationships alone.
type relation struct {
	name string
	next *relation
}

// RelationLoaded reports whether Laravel loaded the named relationship on
// this model, even if no record matched. Use the same name as in With:
//
//	if post.RelationLoaded("user") && post.User == nil {
//		// The post has no author.
//	}
//
// Assigning a field directly or loading an aggregate doesn't mark the
// relationship as loaded.
func (m Model) RelationLoaded(name string) bool {
	for r := m.loaded; r != nil; r = r.next {
		if r.name == name {
			return true
		}
	}

	return false
}

// Index returns the path to an embedded Model, or nil for a plain struct.
func Index(t reflect.Type) []int {
	if f, ok := t.FieldByName("Model"); ok && f.Anonymous && f.Type == reflect.TypeFor[Model]() {
		return f.Index
	}

	return nil
}

// A relationship may live on the outer record or on an embedded model,
// but never on an unrelated embedded struct.
func modelField(f reflect.StructField, index []int) bool {
	parent := f.Index[:len(f.Index)-1]
	return f.IsExported() && f.Tag.Get("model") != "" && len(parent) < len(index) && slices.Equal(parent, index[:len(parent)])
}

// ReadFrom records the writer pool shared by replicas and transactions,
// without keeping the database alive for the lifetime of the model.
func ReadFrom(m *Model, pool *sql.DB) {
	m.pool = weak.Make(pool)
}

// unshare copies any embedded pointer struct along index so updating the model
// state or embedded fields on a value copy never mutates the original copy.
func unshare(v reflect.Value, index []int) reflect.Value {
	for i, x := range index {
		if i > 0 && v.Kind() == reflect.Pointer {
			copied := reflect.New(v.Type().Elem())
			if !v.IsNil() {
				copied.Elem().Set(v.Elem())
			}
			v.Set(copied)
			v = copied.Elem()
		}
		v = v.Field(x)
	}

	return v
}

// ScanInto discards relationships, aggregates, and recorded originals when a
// caller reuses a destination for another row. Reading back a create or update
// on the same model preserves its associations and merges the newly scanned
// columns into its recorded originals.
func ScanInto(v reflect.Value, index []int, pool *sql.DB, scannedID bool, scan func() error, record func(m *Model, merge, replaced bool)) error {
	if _, err := v.FieldByIndexErr(index); err != nil {
		if err := scan(); err != nil {
			return err
		}
		if state, err := v.FieldByIndexErr(index); err == nil {
			m := state.Addr().Interface().(*Model)
			ReadFrom(m, pool)
			record(m, false, false)
		}

		return nil
	}

	state := unshare(v, index)
	m := state.Addr().Interface().(*Model)
	key, hasKey := v.Type().FieldByName("ID")
	persisted := m.pool != (weak.Pointer[sql.DB]{})
	var prevPool weak.Pointer[sql.DB]
	var before any
	trackRow := false
	if !state.IsZero() && hasKey {
		if id, idErr := v.FieldByIndexErr(key.Index); idErr == nil && (persisted || !id.IsZero()) {
			trackRow = true
			prevPool, before = m.pool, id.Interface()
		}
	}

	// A scan can replace the ID before a later column fails to decode.
	err := scan()

	if !trackRow {
		if err == nil {
			ReadFrom(m, pool)
			record(m, false, false)
		}

		return err
	}

	newPool := weak.Make(pool)
	id, idErr := v.FieldByIndexErr(key.Index)
	sameRow := scannedID && idErr == nil && (!persisted || prevPool == newPool) && reflect.DeepEqual(before, id.Interface())
	if !sameRow {
		Clear(m)
		m.original = nil
		for _, f := range reflect.VisibleFields(v.Type()) {
			if modelField(f, index) {
				v.FieldByIndex(f.Index).SetZero()
			}
		}
	}
	if err == nil {
		ReadFrom(m, pool)
		record(m, sameRow, !sameRow)
	}

	return err
}

// SameConnection reports whether both records came from the same pool.
func SameConnection(a, b *Model) bool {
	return a.pool == b.pool
}

// Mark records a successful relationship load or association.
func Mark(m *Model, name string) {
	if !m.RelationLoaded(name) {
		m.loaded = &relation{name, m.loaded}
	}
}

// Clear removes the loaded relationships while preserving the connection and
// recorded originals.
func Clear(m *Model) {
	m.loaded = nil
}

// OriginalOf returns the recorded original column values of m, or nil if none
// have been recorded.
func OriginalOf(m *Model) *Original {
	return m.original
}

// SetOriginal replaces the recorded original column values of m.
func SetOriginal(m *Model, orig *Original) {
	m.original = orig
}
