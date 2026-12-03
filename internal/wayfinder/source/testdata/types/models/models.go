// Package models holds the fixture's models.
package models

import "time"

// Status is a post's state.
type Status string

const (
	Draft     Status = "draft"
	Published Status = "published"
	//wayfinder:ignore
	Secret Status = "secret"
)

// Priority counts with iota.
type Priority int

const (
	Low Priority = iota + 1
	High
)

// Post is a blog post.
type Post struct {
	ID          int64      `json:"id"`
	Title       string     `json:"title"`
	Body        *string    `json:"body"`
	Status      Status     `json:"status"`
	PublishedAt *time.Time `json:"published_at,omitzero"`
	Password    string     `json:"-"`
	//wayfinder:ignore
	Internal   string `json:"internal"`
	Author     *User  `json:"author,omitzero" model:"belongs_to"`
	Tags       []string
	unexported string
}

// User writes posts.
//
//wayfinder:rename Author
type User struct {
	ID    int64  `json:"id"`
	Posts []Post `json:"posts,omitzero" model:"has_many"`
}

// Debug is never typed.
//
//wayfinder:ignore
type Debug struct{ Queries []string }

// CurrentUser returns the signed-in user.
func CurrentUser() *User { return nil }
