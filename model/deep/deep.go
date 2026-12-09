// Package deep defines relationships through any number of others, as
// staudenmeir/eloquent-has-many-deep does for Laravel for PHP:
//
//	var CountryPosts = deep.Many(
//		func(c *Country) *[]Post { return &c.Posts },
//		CountryUsers.Then(UserPosts),
//	)
//
// Each hop is an ordinary relationship, so the compiler checks that each
// one starts at the model the one before it holds.
package deep

import (
	"go.laravel.com/db"
	"go.laravel.com/model"
)

// Many returns the relationship that field selects, which holds the models
// that path reaches. Tag the field model:"custom".
func Many[T, R any](field func(m *T) *[]R, path model.Path[T, R]) model.Rel[T, R] {
	return model.CustomMany(field, relationship{hops: path.Hops()})
}

// One is Many for a field that holds one model, such as a country's
// newest post.
func One[T, R any](field func(m *T) **R, path model.Path[T, R]) model.Rel[T, R] {
	return model.CustomOne(field, relationship{hops: path.Hops()})
}

type relationship struct {
	hops []model.Hop
}

// Query starts at the last hop's rows and joins each earlier hop's related
// table, so the first hop's remote column can be selected.
func (r relationship) Query() *db.Query {
	q := r.hops[len(r.hops)-1].Query()
	for i := len(r.hops) - 1; i > 0; i-- {
		local, remote := r.hops[i].Keys()
		table, _ := r.hops[i].Tables()
		q = q.Join(table, table+"."+local, "=", remote)
	}

	return q
}

// Keys pairs the parent's column with the first hop's remote column, which
// Query joins.
func (r relationship) Keys() (local, remote string) {
	return r.hops[0].Keys()
}
