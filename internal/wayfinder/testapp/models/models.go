// Package models holds the models the wayfinder tests bind routes to.
package models

import "database/sql"

// Post is found by its ID.
type Post struct {
	ID    int64
	Title string
	Slug  string `db:"permalink"`
}

// Team is found by its slug, as RouteKeyName says.
type Team struct {
	ID   int64
	Slug string
}

// RouteKeyName returns the column a route finds a team by.
func (Team) RouteKeyName() string { return "slug" }

// Base holds the columns models share.
type Base struct {
	ID int64
}

// Comment embeds Base, so it's found by Base's ID.
type Comment struct {
	Base
	Body string
}

// TagID is a tag's key.
type TagID int32

// Tag declares several columns in one field and has a nullable score.
type Tag struct {
	ID         TagID
	Name, Slug string
	Score      sql.NullFloat64
	Posts      []Post  `model:"hasMany"`
	Hidden     string  `db:"-"`
	Address    Address `db:",embed"`
}

// Address is embedded into the columns of the model holding it.
type Address struct {
	City string
	Zip  int
}

// RouteKeyName returns the column a route finds a tag by.
func (Tag) RouteKeyName() string { return "slug" }
