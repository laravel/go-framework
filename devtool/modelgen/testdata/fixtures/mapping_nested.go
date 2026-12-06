package example

type ParityNested struct{ Value int64 }

type ParityEmbedded struct {
	ParityNested
	Value string
	Other bool
}

//laravel:model
type parityNestedModel struct {
	*ParityEmbedded
	Details ParityEmbedded `db:",embed"`
}
