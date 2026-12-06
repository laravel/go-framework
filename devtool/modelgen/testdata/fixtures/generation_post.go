package example

import "time"

//laravel:model
type Post struct {
	ID          int64
	Title       string `db:"post_title"`
	PublishedAt *time.Time
	Hidden      string `db:"-"`
	User        *User  `model:"belongs_to"`
}

type User struct{ ID int64 }
