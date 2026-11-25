package model

import (
	"context"
	"fmt"
	"iter"

	"go.laravel.com/db"
)

// RightJoin adds a right join, as [db.Query.RightJoin] does.
func (b *Builder[T]) RightJoin(table, first, operator, second string) *Builder[T] {
	return b.with(b.query.RightJoin(table, b.schema.column(first), operator, b.schema.column(second)))
}

// CrossJoin adds a cross join with table.
func (b *Builder[T]) CrossJoin(table string) *Builder[T] {
	return b.with(b.query.CrossJoin(table))
}

// JoinOn adds an inner join whose conditions on builds, as
// [db.Query.JoinOn] does. Its columns aren't checked.
func (b *Builder[T]) JoinOn(table string, on func(q *db.Query) *db.Query) *Builder[T] {
	return b.with(b.query.JoinOn(table, on))
}

// LeftJoinOn adds a left join whose conditions on builds.
func (b *Builder[T]) LeftJoinOn(table string, on func(q *db.Query) *db.Query) *Builder[T] {
	return b.with(b.query.LeftJoinOn(table, on))
}

// RightJoinOn adds a right join whose conditions on builds.
func (b *Builder[T]) RightJoinOn(table string, on func(q *db.Query) *db.Query) *Builder[T] {
	return b.with(b.query.RightJoinOn(table, on))
}

// WhereExists keeps the models for which sub finds a row, as
// [db.Query.WhereExists] does.
func (b *Builder[T]) WhereExists(sub *db.Query) *Builder[T] {
	return b.with(b.query.WhereExists(sub))
}

// WhereNotExists keeps the models for which sub finds no row.
func (b *Builder[T]) WhereNotExists(sub *db.Query) *Builder[T] {
	return b.with(b.query.WhereNotExists(sub))
}

// WhereSub compares the value sub selects with value, as
// [db.Query.WhereSub] does.
func (b *Builder[T]) WhereSub(sub *db.Query, operator string, value any) *Builder[T] {
	return b.with(b.query.WhereSub(sub, operator, value))
}

// WherePast keeps the models whose column is before now, on the clock of
// the application that runs the query.
func (b *Builder[T]) WherePast(column string) *Builder[T] {
	return b.with(b.query.WherePast(b.schema.column(column)))
}

// WhereFuture keeps the models whose column is after now.
func (b *Builder[T]) WhereFuture(column string) *Builder[T] {
	return b.with(b.query.WhereFuture(b.schema.column(column)))
}

// WhereNowOrPast keeps the models whose column is now or earlier.
func (b *Builder[T]) WhereNowOrPast(column string) *Builder[T] {
	return b.with(b.query.WhereNowOrPast(b.schema.column(column)))
}

// WhereNowOrFuture keeps the models whose column is now or later.
func (b *Builder[T]) WhereNowOrFuture(column string) *Builder[T] {
	return b.with(b.query.WhereNowOrFuture(b.schema.column(column)))
}

// WhereToday keeps the models whose column's date is today, in UTC.
func (b *Builder[T]) WhereToday(column string) *Builder[T] {
	return b.with(b.query.WhereToday(b.schema.column(column)))
}

// WhereBeforeToday keeps the models whose column's date is before today.
func (b *Builder[T]) WhereBeforeToday(column string) *Builder[T] {
	return b.with(b.query.WhereBeforeToday(b.schema.column(column)))
}

// WhereAfterToday keeps the models whose column's date is after today.
func (b *Builder[T]) WhereAfterToday(column string) *Builder[T] {
	return b.with(b.query.WhereAfterToday(b.schema.column(column)))
}

// WhereTodayOrBefore keeps the models whose column's date is today or
// earlier.
func (b *Builder[T]) WhereTodayOrBefore(column string) *Builder[T] {
	return b.with(b.query.WhereTodayOrBefore(b.schema.column(column)))
}

// WhereTodayOrAfter keeps the models whose column's date is today or later.
func (b *Builder[T]) WhereTodayOrAfter(column string) *Builder[T] {
	return b.with(b.query.WhereTodayOrAfter(b.schema.column(column)))
}

// WhereJSONContainsKey keeps the models whose JSON column has the path,
// such as "options->language".
func (b *Builder[T]) WhereJSONContainsKey(column string) *Builder[T] {
	return b.with(b.query.WhereJSONContainsKey(b.schema.column(column)))
}

// WhereJSONDoesntContainKey keeps the models whose JSON column lacks the
// path.
func (b *Builder[T]) WhereJSONDoesntContainKey(column string) *Builder[T] {
	return b.with(b.query.WhereJSONDoesntContainKey(b.schema.column(column)))
}

// WhereDistinctFrom keeps the models whose column differs from value,
// counting NULL as a value, as [db.Query.WhereDistinctFrom] does.
func (b *Builder[T]) WhereDistinctFrom(column string, value any) *Builder[T] {
	return b.with(b.query.WhereDistinctFrom(b.schema.column(column), value))
}

// WhereNotDistinctFrom keeps the models whose column equals value,
// counting NULL as a value.
func (b *Builder[T]) WhereNotDistinctFrom(column string, value any) *Builder[T] {
	return b.with(b.query.WhereNotDistinctFrom(b.schema.column(column), value))
}

// WhereLike keeps the models whose column matches the like pattern, as
// [db.Query.WhereLike] does.
func (b *Builder[T]) WhereLike(column, pattern string, caseSensitive bool) *Builder[T] {
	return b.with(b.query.WhereLike(b.schema.column(column), pattern, caseSensitive))
}

// WhereNotLike keeps the models whose column doesn't match the pattern.
func (b *Builder[T]) WhereNotLike(column, pattern string, caseSensitive bool) *Builder[T] {
	return b.with(b.query.WhereNotLike(b.schema.column(column), pattern, caseSensitive))
}

// Having adds a condition on the groups, as [db.Query.Having] does.
func (b *Builder[T]) Having(column, operator string, value any) *Builder[T] {
	return b.with(b.query.Having(column, operator, value))
}

// OrHaving adds a condition on the groups, joined with or.
func (b *Builder[T]) OrHaving(column, operator string, value any) *Builder[T] {
	return b.with(b.query.OrHaving(column, operator, value))
}

// InOrderOf sorts the models by the column in the order of values, with
// the models whose value isn't listed last.
func (b *Builder[T]) InOrderOf(column string, values ...any) *Builder[T] {
	return b.with(b.query.InOrderOf(b.orderColumn(column), values...))
}

// InRandomOrder sorts the models in random order.
func (b *Builder[T]) InRandomOrder() *Builder[T] {
	return b.with(b.query.InRandomOrder())
}

// OrderByDirection sorts the models by the column in a direction from
// [db.ParseDirection].
func (b *Builder[T]) OrderByDirection(column string, direction db.Direction) *Builder[T] {
	return b.with(b.query.OrderByDirection(b.orderColumn(column), direction))
}

// Reorder removes the query's ordering, so later orders start a new one.
func (b *Builder[T]) Reorder() *Builder[T] {
	return b.with(b.query.Reorder())
}

// ForPage reads the models of one page, counting pages from 1.
func (b *Builder[T]) ForPage(page, perPage int) *Builder[T] {
	return b.with(b.query.ForPage(page, perPage))
}

// ChunkByIDDesc reads the models in pages of size, ordered by ID from
// highest to lowest, as ChunkByID does.
func (b *Builder[T]) ChunkByIDDesc(ctx context.Context, size int) iter.Seq2[[]T, error] {
	ctx = b.context(ctx)

	return b.loaded(ctx, b.query.ChunkByIDDescFunc(ctx, size, b.schema.key.Column, b.get))
}

// LazyByIDDesc reads the models a page at a time, as ChunkByIDDesc does,
// and yields them one at a time.
func (b *Builder[T]) LazyByIDDesc(ctx context.Context, size int) iter.Seq2[T, error] {
	return oneByOne(b.ChunkByIDDesc(ctx, size))
}

// Cursor runs one query and yields its models one at a time as the
// database returns them, without loading relationships. It fails for a
// model that reads join-row columns; use LazyByID for those.
func (b *Builder[T]) Cursor(ctx context.Context) iter.Seq2[T, error] {
	if b.schema.join != nil {
		return func(yield func(T, error) bool) {
			var zero T
			yield(zero, fmt.Errorf("model: Cursor can't read the join-row columns of %T; use LazyByID", zero))
		}
	}

	return b.query.Cursor[T](b.context(ctx))
}
