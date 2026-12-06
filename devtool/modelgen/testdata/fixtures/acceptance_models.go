package acceptance

import "time"

type acceptanceBase struct{ ID int64 }
type acceptanceMoney struct{ Amount int64 }

//laravel:model
type Post struct {
	acceptanceBase
	Title       string `db:"post_title"`
	Votes       int64
	PublishedAt *time.Time
	CreatedAt   time.Time
	Active      bool
	Total       acceptanceMoney `db:",embed"`
	Ignored     string          `db:"-"`
	User        *User           `model:"belongs_to"`
}

//laravel:model
type User struct {
	ID    int64
	Email string
}
