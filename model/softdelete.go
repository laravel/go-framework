package model

import (
	"context"
	"fmt"
	"reflect"
	"time"

	"go.laravel.com/db"
)

// trashed is which rows of a soft-deleting model a query reads.
type trashed uint8

const (
	// withoutTrashed reads the rows that aren't trashed, as every query of
	// a soft-deleting model does unless it asks for trashed rows.
	withoutTrashed trashed = iota
	withTrashed
	onlyTrashed
)

// Restored is the event dispatched after [Restore] brings back a trashed
// model. Model holds the restored record.
type Restored[T any] struct {
	Model T
}

// ForceDeleted is the event dispatched after [ForceDelete] removes a model's
// row for good, following the [Deleted] event that every delete dispatches.
// Listen for it to tell a row that's gone from one that [Delete] trashed.
// Model holds the deleted record.
type ForceDeleted[T any] struct {
	Model T
}

// WithTrashed returns a copy of the builder that reads trashed models along
// with the rest. A model whose DeletedAt field is a *time.Time soft deletes,
// and its queries leave out the rows that [Delete] trashed unless they ask
// for them:
//
//	posts, err := model.Query[Post]().WithTrashed().Get(ctx)
//
// WithTrashed panics if T doesn't soft delete.
func (b *Builder[T]) WithTrashed() *Builder[T] {
	b.schema.softDeletes("WithTrashed")
	c := *b
	c.trashed = withTrashed

	return &c
}

// OnlyTrashed returns a copy of the builder that reads only trashed models:
//
//	trashed, err := model.Query[Post]().OnlyTrashed().Latest("deleted_at").Get(ctx)
//
// OnlyTrashed panics if T doesn't soft delete.
func (b *Builder[T]) OnlyTrashed() *Builder[T] {
	b.schema.softDeletes("OnlyTrashed")
	c := *b
	c.trashed = onlyTrashed

	return &c
}

// ForceDelete removes every matching row from the database, trashed or not,
// without loading models, running hooks, or dispatching events, and returns
// the number of deleted rows. After [Builder.OnlyTrashed], it removes only
// trashed rows, such as the ones trashed more than a month ago:
//
//	model.Query[Post]().OnlyTrashed().WhereLt("deleted_at", monthAgo).ForceDelete(ctx)
//
// For a model that doesn't soft delete, ForceDelete is [Builder.Delete].
func (b *Builder[T]) ForceDelete(ctx context.Context) (int64, error) {
	return b.including().final().Delete(b.context(ctx))
}

// Restore brings back every matching trashed row directly in the database
// without loading models, running hooks, or dispatching events, and returns
// the number of restored rows. Like [Builder.Update], it sets updated_at when
// T has an UpdatedAt field:
//
//	model.Query[Post]().Where("user_id", "=", user.ID).Restore(ctx)
//
// Restore panics if T doesn't soft delete.
func (b *Builder[T]) Restore(ctx context.Context) (int64, error) {
	s := b.schema.softDeletes("Restore")
	ctx = b.context(ctx)

	return s.keep(b.query, onlyTrashed).Update(ctx, s.touched(ctx, db.Values{s.deletedAt.Column: nil}))
}

// including returns the builder reading trashed rows too, unless it reads
// only trashed rows.
func (b *Builder[T]) including() *Builder[T] {
	if b.trashed != withoutTrashed {
		return b
	}
	c := *b
	c.trashed = withTrashed

	return &c
}

// final returns the builder's query, keeping the rows of a soft-deleting
// model that it reads.
func (b *Builder[T]) final() *db.Query {
	return b.schema.keep(b.query, b.trashed)
}

// ForceDelete removes m's row from the database, even when T soft deletes. If
// the row no longer exists, ForceDelete returns [*db.NotFoundError]. It runs a
// [ForceDeletingHook] and then, like [Delete], a [DeletingHook], all in a
// transaction with the delete. It then dispatches a [Deleted] event followed
// by a [ForceDeleted] event.
func ForceDelete[T any](ctx context.Context, m *T) error {
	return remove(ctx, m, "ForceDelete", true)
}

// Restore brings back m's trashed row, setting its deleted_at to NULL, and
// then dispatches a [Restored] event. It sets updated_at too when T has an
// UpdatedAt field. If *T implements [RestoringHook], Restoring runs first,
// inside a transaction with the restore. If m's row isn't trashed, Restore
// does nothing, and if the row no longer exists, Restore returns
// [*db.NotFoundError]:
//
//	post, err := model.Query[Post]().WithTrashed().FromRoute(r, "post")
//	if err != nil {
//		return web.Fail(err)
//	}
//	if err := model.Restore(r, &post); err != nil {
//		return web.Fail(err)
//	}
//
// Restore panics if T doesn't soft delete.
func Restore[T any](ctx context.Context, m *T) error {
	s := writeSchema[T]("Restore").softDeletes("Restore")
	write := func(ctx context.Context) error {
		v := reflect.ValueOf(m).Elem()
		key := s.keyOf(v)
		at := stampTime(ctx)
		values := db.Values{s.deletedAt.Column: nil}
		if s.updatedAt != nil {
			values[s.updatedAt.Column] = at
		}

		restored, err := db.Table(s.table).Where(s.key.Column, "=", key).WhereNotNull(s.deletedAt.Column).Update(ctx, values)
		if err != nil {
			return err
		}
		if restored == 0 {
			exists, err := db.Table(s.table).Where(s.key.Column, "=", key).Exists(ctx)
			if err == nil && !exists {
				err = &db.NotFoundError{Table: s.table}
			}
			return err
		}
		s.deletedAt.Value(v).SetZero()
		stamp(v, s.updatedAt, at, false)

		return dispatcher(ctx).Dispatch(ctx, Restored[T]{Model: *m})
	}

	hook, ok := any(m).(RestoringHook)
	if !ok {
		return write(ctx)
	}

	return db.Transaction(ctx, func(ctx context.Context) error {
		if err := hook.Restoring(ctx); err != nil {
			return err
		}

		return write(ctx)
	})
}

// Trashed reports whether m was soft deleted: whether its DeletedAt field
// is set, as [Delete] sets it. It reads only m, not its row, so call
// [Fresh] first to see a delete made elsewhere:
//
//	if model.Trashed(&post) {
//		return web.Abort(http.StatusNotFound)
//	}
//
// Trashed panics if T doesn't soft delete.
func Trashed[T any](m *T) bool {
	s := schemaOf[T]().softDeletes("Trashed")

	return !s.deletedAt.Value(reflect.ValueOf(m).Elem()).IsNil()
}

// softDeletes returns s, and panics when its model doesn't soft delete,
// since operation then has no trashed rows to read or restore.
func (s *schema) softDeletes(operation string) *schema {
	if s.deletedAt == nil {
		panic(fmt.Sprintf("model: %s reads or restores trashed rows, but %s doesn't soft delete: give it a DeletedAt *time.Time field for its deleted_at column", operation, s.name))
	}

	return s
}

// keep returns q, a query of s's rows, with the rows that which reads. A
// model that doesn't soft delete keeps every row. The condition joins q's
// with AND, around any OR among them.
func (s *schema) keep(q *db.Query, which trashed) *db.Query {
	if s.deletedAt == nil || which == withTrashed {
		return q
	}
	column := s.table + "." + s.deletedAt.Column

	return q.Scope(func(q *db.Query) *db.Query {
		if which == onlyTrashed {
			return q.WhereNotNull(column)
		}

		return q.WhereNull(column)
	})
}

// trashing returns the values that trash a row at at: its deleted_at, and
// its updated_at when the model has one.
func (s *schema) trashing(at time.Time) db.Values {
	values := db.Values{s.deletedAt.Column: at}
	if s.updatedAt != nil {
		values[s.updatedAt.Column] = at
	}

	return values
}
