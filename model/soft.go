package model

import (
	"context"
	"fmt"
	"reflect"

	"go.laravel.com/db"
)

// trash says which soft-deleted rows a query keeps.
type trash uint8

const (
	// trashExclude drops rows whose deleted_at is set.
	trashExclude trash = iota
	// trashWith keeps every row.
	trashWith
	// trashOnly keeps rows whose deleted_at is set.
	trashOnly
)

// WithTrashed keeps soft-deleted rows in the query along with the others.
// WithTrashed panics when T has no DeletedAt *time.Time field.
func (b *Builder[T]) WithTrashed() *Builder[T] {
	b.schema.requireSoft("WithTrashed")
	c := *b
	c.trash = trashWith

	return &c
}

// OnlyTrashed keeps only soft-deleted rows.
// OnlyTrashed panics when T has no DeletedAt *time.Time field.
func (b *Builder[T]) OnlyTrashed() *Builder[T] {
	b.schema.requireSoft("OnlyTrashed")
	c := *b
	c.trash = trashOnly

	return &c
}

// keeping returns the query with the soft-delete condition for b.trash.
// A model without DeletedAt is unchanged.
func (b *Builder[T]) keeping() *db.Query {
	if b.schema.deletedAt == nil || b.trash == trashWith {
		return b.query
	}
	column := b.schema.table + "." + b.schema.deletedAt.Column
	if b.trash == trashOnly {
		return b.query.WhereNotNull(column)
	}

	return b.query.WhereNull(column)
}

// present drops q's rows whose deleted_at is set, when s is soft-deleted.
func (s *schema) present(q *db.Query) *db.Query {
	if s.deletedAt == nil {
		return q
	}

	return q.WhereNull(s.table + "." + s.deletedAt.Column)
}

func (s *schema) requireSoft(operation string) {
	if s.deletedAt == nil {
		panic(fmt.Sprintf("model: %s has no deleted_at column, so %s needs a DeletedAt *time.Time field", s.name, operation))
	}
}

// ForceDelete removes m's row permanently. A soft-deleted model stays in the
// table after [Delete]; ForceDelete removes that row. If the row is already
// gone, ForceDelete returns [*db.NotFoundError]. Deleting runs first, and
// ForceDelete then dispatches [Deleted].
func ForceDelete[T any](ctx context.Context, m *T) error {
	s := writeSchema[T]("ForceDelete")
	s.requireSoft("ForceDelete")

	return withDeleting(ctx, m, func(ctx context.Context) error {
		return s.remove(ctx, m)
	})
}

// Restore clears m's deleted_at and dispatches [Restored]. If *T implements
// [RestoringHook], Restoring runs inside the same transaction. Restore returns
// [*db.NotFoundError] when the row is missing or not deleted.
func Restore[T any](ctx context.Context, m *T) error {
	s := writeSchema[T]("Restore")
	s.requireSoft("Restore")
	v := reflect.ValueOf(m).Elem()

	restore := func(ctx context.Context) error {
		at := stampTime(ctx)
		values := db.Values{s.deletedAt.Column: nil}
		if s.updatedAt != nil {
			values[s.updatedAt.Column] = at
		}
		n, err := db.Table(s.table).Where(s.key.Column, "=", s.keyOf(v)).WhereNotNull(s.deletedAt.Column).Update(ctx, values)
		if err != nil {
			return err
		}
		if n == 0 {
			return &db.NotFoundError{Table: s.table}
		}
		s.deletedAt.Value(v).SetZero()
		stamp(v, s.updatedAt, at, false)

		return dispatcher(ctx).Dispatch(ctx, Restored[T]{Model: *m})
	}

	hook, ok := any(m).(RestoringHook)
	if !ok {
		return restore(ctx)
	}

	return db.Transaction(ctx, func(ctx context.Context) error {
		if err := hook.Restoring(ctx); err != nil {
			return err
		}

		return restore(ctx)
	})
}

// markDeleted sets m's deleted_at and updated_at, then dispatches [Deleted].
func (s *schema) markDeleted[T any](ctx context.Context, m *T) error {
	v := reflect.ValueOf(m).Elem()
	at := stampTime(ctx)
	values := db.Values{s.deletedAt.Column: at}
	if s.updatedAt != nil {
		values[s.updatedAt.Column] = at
	}
	n, err := db.Table(s.table).Where(s.key.Column, "=", s.keyOf(v)).Update(ctx, values)
	if err != nil {
		return err
	}
	if n == 0 {
		return &db.NotFoundError{Table: s.table}
	}
	stamp(v, s.deletedAt, at, false)
	stamp(v, s.updatedAt, at, false)

	return dispatcher(ctx).Dispatch(ctx, Deleted[T]{Model: *m})
}

// Delete removes every matching row. A model with DeletedAt *time.Time is
// soft-deleted: Delete sets deleted_at and updated_at instead of removing the
// row, and rows that are already deleted stay as they are. ForceDelete removes
// the matching rows. Like other query writes, Delete runs no hooks or events.
func (b *Builder[T]) Delete(ctx context.Context) (int64, error) {
	if b.schema.deletedAt == nil {
		return b.query.Delete(b.context(ctx))
	}
	at := stampTime(b.context(ctx))
	values := db.Values{b.schema.deletedAt.Column: at}
	if b.schema.updatedAt != nil {
		values[b.schema.updatedAt.Column] = at
	}

	return b.keeping().Update(b.context(ctx), values)
}

// ForceDelete removes every matching row, including one that [Delete] only
// marked. WithTrashed or OnlyTrashed choose which deleted rows match.
// ForceDelete panics when T has no DeletedAt *time.Time field.
func (b *Builder[T]) ForceDelete(ctx context.Context) (int64, error) {
	b.schema.requireSoft("ForceDelete")

	return b.keeping().Delete(b.context(ctx))
}

// Restore clears deleted_at on every matching deleted row and refreshes
// updated_at. A query that would otherwise skip deleted rows restores those
// deleted rows. Restore returns the number of rows it cleared.
func (b *Builder[T]) Restore(ctx context.Context) (int64, error) {
	b.schema.requireSoft("Restore")
	q := b
	if q.trash == trashExclude {
		q = q.OnlyTrashed()
	}
	at := stampTime(q.context(ctx))
	values := db.Values{q.schema.deletedAt.Column: nil}
	if q.schema.updatedAt != nil {
		values[q.schema.updatedAt.Column] = at
	}

	return q.keeping().Update(q.context(ctx), values)
}
