package example

import "example.test/embedded"

//laravel:model
type Post struct {
	embedded.Base
	embedded.WithNested
	embedded.Generic[int64]
	Price  embedded.Money `db:",embed"`
	Rating embedded.Score
}
