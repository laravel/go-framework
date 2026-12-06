package genericargs

import (
	"time"

	"example.test/embedded"
)

type Score int64

const localArrayLength = 2

//laravel:model
type Post struct {
	ID int64
	embedded.GenericAlias[Score]
	embedded.Payload[[]time.Time]
	embedded.More[embedded.Score]
	embedded.Array[[localArrayLength + embedded.ArrayLength + len("x")]byte]
	embedded.GenericPrivate[Score]
	embedded.NestedPrivate
	embedded.NamedPrivate
	embedded.Structure[struct {
		Label    string
		When     time.Time
		Count    Score
		private  bool
		Run      func(Score) time.Time
		Incoming chan<- Score
		Handler  interface {
			Handle(Score) time.Time
			private()
		}
		Nested struct {
			hidden int
			Stamp  time.Time
		} `json:"nested"`
	}]
	CreatedAt *time.Time
	Count     embedded.GenericCountAlias[string]
	Private   embedded.GenericPrivate[[]time.Time] `db:",embed"`
}
