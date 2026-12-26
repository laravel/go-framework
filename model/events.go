package model

import (
	"bytes"
	"reflect"
	"strings"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/internal/modelstate"
)

// Created is the event dispatched after [Create], [FirstOrCreate],
// [UpdateOrCreate], or [CreateRelated] inserts a model row. Model holds the
// record as stored in the database.
type Created[T any] struct {
	Model T
}

// Updated is the event dispatched after [Update], [Save], or [UpdateOrCreate]
// modifies a model row. Model holds the updated record, and Changes lists
// every column whose value changed.
type Updated[T any] struct {
	Model   T
	Changes []Change
}

// Changed returns the [Change] for column and reports whether the update
// modified that column:
//
//	if change, ok := e.Changed("email"); ok {
//		previous := change.Old.(string)
//		// Notify the previous email address.
//	}
func (e Updated[T]) Changed(column string) (Change, bool) {
	for _, change := range e.Changes {
		if change.Column == column {
			return change, true
		}
	}

	return Change{}, false
}

// Change records a single column modification made by an update, capturing its
// value before and after the write.
type Change struct {
	// Column is the database column name that changed.
	Column string
	// Old is the field value before the update.
	Old any
	// New is the field value after the update.
	New any
}

// Deleted is the event dispatched after [Delete] removes a model row. Model
// holds the deleted record.
type Deleted[T any] struct {
	Model T
}

// dirtyValues returns the entries of values that differ from orig: a [db.Expr],
// a key of a JSON column, a column without a field (which the write's check
// rejects), a column orig didn't load, or a value orig doesn't hold. Clean
// columns whose values already match orig are returned in clean. needsStored
// reports whether the database row must be read before writing to compute
// [Updated.Changes] (for an unloaded column or one sharing unexported memory).
func (s *schema) dirtyValues(orig *modelstate.Original, values db.Values) (dirty db.Values, clean []string, needsStored bool) {
	dirty = db.Values{}
	for column, value := range values {
		if _, expr := value.(db.Expr); expr {
			dirty[column] = value
			if !orig.Loaded(jsonColumn(column)) {
				needsStored = true
			}
			continue
		}
		if _, ok := s.lookup(column); !ok {
			dirty[column] = value
			if col := jsonColumn(column); col != column && !orig.Loaded(col) {
				needsStored = true
			}
			continue
		}
		origField, loaded := orig.Column(column)
		if !loaded {
			dirty[column] = value
			needsStored = true
			continue
		}
		if !holds(origField, value) {
			dirty[column] = value
		} else if assigned, err := assignedTo(origField, value); err == nil && sharesMemory(origField, assigned) {
			dirty[column] = value
			needsStored = true
		} else {
			clean = append(clean, column)
		}
	}

	return dirty, clean, needsStored
}

// dirtyFields returns the non-key, non-created_at fields of v whose current
// value differs from orig. For a partial select, unloaded fields are skipped
// when zero (so Save doesn't clear unselected columns) and written when
// non-zero.
func (s *schema) dirtyFields(v reflect.Value, orig *modelstate.Original) (dirty db.Values, needsStored bool) {
	dirty = db.Values{}
	for _, f := range s.fields {
		if f.Column == s.key.Column || (s.createdAt != nil && f.Column == s.createdAt.Column) {
			continue
		}
		cur := f.Value(v)
		origField, loaded := orig.Column(f.Column)
		if !loaded {
			if !cur.IsZero() {
				dirty[f.Column] = cur.Interface()
				needsStored = true
			}
			continue
		}
		val := cur.Interface()
		if !holds(origField, val) {
			dirty[f.Column] = val
		} else if sharesMemory(origField, cur) {
			dirty[f.Column] = val
			needsStored = true
		}
	}

	return dirty, needsStored
}

// assignedTo returns what the field would hold once assign set it to value.
func assignedTo(field reflect.Value, value any) (reflect.Value, error) {
	assigned := reflect.New(field.Type()).Elem()

	return assigned, assign(assigned, value)
}

// holds reports whether the field already holds value, as assign would set
// it. Times compare as instants, so a time in another location is the same.
// An encrypted field that the previous key decrypted holds no value, so
// writing it again moves it to the current key.
func holds(field reflect.Value, value any) bool {
	nilPointer := field.Kind() == reflect.Pointer && field.IsNil()
	if rotated, ok := field.Interface().(interface{ UsesPreviousKey() bool }); ok && !nilPointer && rotated.UsesPreviousKey() {
		return false
	}
	if value == nil {
		switch field.Kind() {
		case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.Map:
			return field.IsNil()
		}

		return false
	}
	assigned, err := assignedTo(field, value)
	if err != nil {
		return false
	}

	return equalValues(field.Interface(), assigned.Interface())
}

func equalValues(a, b any) bool {
	if ta, ok := a.(time.Time); ok {
		tb, ok := b.(time.Time)
		return ok && ta.Equal(tb)
	}
	if ta, ok := a.(*time.Time); ok {
		tb, ok := b.(*time.Time)
		if !ok {
			return false
		}
		if ta == nil || tb == nil {
			return ta == tb
		}
		return ta.Equal(*tb)
	}

	if reflect.DeepEqual(a, b) {
		return true
	}

	return equalJSONColumn(a, b)
}

func equalJSONColumn(a, b any) bool {
	ta, tb := reflect.TypeOf(a), reflect.TypeOf(b)
	if ta == nil || ta != tb {
		return false
	}
	elem := ta
	if elem.Kind() == reflect.Pointer {
		if reflect.ValueOf(a).IsNil() || reflect.ValueOf(b).IsNil() {
			return false
		}
		elem = elem.Elem()
	}
	if elem.PkgPath() != "go.laravel.com/db" || !strings.HasPrefix(elem.Name(), "JSON[") {
		return false
	}
	ma, okA := a.(interface{ MarshalJSON() ([]byte, error) })
	mb, okB := b.(interface{ MarshalJSON() ([]byte, error) })
	if !okA || !okB {
		return false
	}
	ba, errA := ma.MarshalJSON()
	bb, errB := mb.MarshalJSON()

	return errA == nil && errB == nil && bytes.Equal(ba, bb)
}

// sharesMemory reports whether a and b, which are equal, reach the same map,
// slice, or pointer at any depth.
func sharesMemory(a, b reflect.Value) bool {
	if !a.IsValid() || !b.IsValid() {
		return false
	}
	switch a.Kind() {
	case reflect.Pointer:
		return !a.IsNil() && a.Type().Elem().Size() > 0 && (a.Pointer() == b.Pointer() || sharesMemory(a.Elem(), b.Elem()))
	case reflect.Interface:
		return !a.IsNil() && !b.IsNil() && sharesMemory(a.Elem(), b.Elem())
	case reflect.Map:
		if !a.IsNil() && a.Pointer() == b.Pointer() {
			return true
		}
		for _, key := range a.MapKeys() {
			if sharesMemory(a.MapIndex(key), b.MapIndex(key)) {
				return true
			}
		}
	case reflect.Slice:
		if a.Len() > 0 && a.Pointer() == b.Pointer() {
			return true
		}
		fallthrough
	case reflect.Array:
		for i := range a.Len() {
			if sharesMemory(a.Index(i), b.Index(i)) {
				return true
			}
		}
	case reflect.Struct:
		// Equal times and netip addresses share pointers that nothing can write through.
		if path := a.Type().PkgPath(); path == "time" || path == "unique" {
			return false
		}
		for i := range a.NumField() {
			if sharesMemory(a.Field(i), b.Field(i)) {
				return true
			}
		}
	}

	return false
}

// changes returns the columns among values whose fields differ between
// before and after, in the order of the model's fields.
func (s *schema) changes(before, after reflect.Value, values db.Values) []Change {
	written := map[string]bool{}
	for column := range values {
		written[jsonColumn(column)] = true
	}
	var changes []Change
	for _, f := range s.fields {
		if !written[f.Column] {
			continue
		}
		old, value := f.Value(before).Interface(), f.Value(after).Interface()
		if !equalValues(old, value) {
			changes = append(changes, Change{Column: f.Column, Old: old, New: value})
		}
	}

	return changes
}

// changesFromOriginal returns the columns among values whose stored values
// differ from before, in the order of the model's fields.
func (s *schema) changesFromOriginal(before *modelstate.Original, after reflect.Value, values db.Values) []Change {
	written := map[string]bool{}
	for column := range values {
		written[jsonColumn(column)] = true
	}
	var changes []Change
	for _, f := range s.fields {
		if !written[f.Column] {
			continue
		}
		origField, ok := before.Column(f.Column)
		if !ok {
			continue
		}
		old, value := origField.Interface(), f.Value(after).Interface()
		if !equalValues(old, value) {
			changes = append(changes, Change{Column: f.Column, Old: old, New: value})
		}
	}

	return changes
}
