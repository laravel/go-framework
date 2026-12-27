package model

import (
	"reflect"
	"time"

	"go.laravel.com/db"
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

	return reflect.DeepEqual(a, b)
}
