package runtime

import "time"

type Metrics struct {
	Score int64 `db:"points"`
}

//laravel:model
type Post struct {
	ID          int64
	Title       string `db:"post_title"`
	Active      bool
	CreatedAt   time.Time
	PublishedAt *time.Time
	Metrics     Metrics `db:"stats,embed"`
}
