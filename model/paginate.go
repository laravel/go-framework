package model

import (
	"context"

	"go.laravel.com/db"
	"go.laravel.com/pagination"
)

// Paginate returns the page of models that page asks for, and counts every
// match, so the paginator links to every page, as [db.Query.Paginate]
// does:
//
//	posts, err := model.Query[Post]().Latest("id").Paginate(r, r.Page(15))
func (b *Builder[T]) Paginate(ctx context.Context, page pagination.Page) (*pagination.Paginator[T], error) {
	return b.query.PaginateFunc(b.context(ctx), page, b.page)
}

// SimplePaginate returns the page of models that page asks for, and reads
// one model more to learn whether another page follows, instead of
// counting every match, as [db.Query.SimplePaginate] does.
func (b *Builder[T]) SimplePaginate(ctx context.Context, page pagination.Page) (*pagination.SimplePaginator[T], error) {
	return b.query.SimplePaginateFunc(b.context(ctx), page, b.page)
}

// CursorPaginate returns the page of models after page.Cursor, or before
// it, as [db.Query.CursorPaginate] does. A query without an order pages by
// ID:
//
//	posts, err := model.Query[Post]().Latest("created_at").Latest("id").CursorPaginate(r, r.Page(15))
func (b *Builder[T]) CursorPaginate(ctx context.Context, page pagination.Page) (*pagination.CursorPaginator[T], error) {
	return b.query.CursorPaginateFunc(b.context(ctx), page, b.page)
}

// page reads a page's models as Get reads any query's models.
func (b *Builder[T]) page(ctx context.Context, q *db.Query) ([]T, error) {
	return b.with(q).Get(ctx)
}
