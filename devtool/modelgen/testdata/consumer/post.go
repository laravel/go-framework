package consumer

import "time"

//go:generate go run go.laravel.com/devtool/modelgen

type Details struct {
	Score int64 `db:"points"`
}

//laravel:model
type Post struct {
	ID          int64
	Title       string `db:"post_title"`
	Active      bool
	PublishedAt *time.Time
	Details     Details `db:"stats,embed"`
}
