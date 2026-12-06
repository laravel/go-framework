package generic

type parityGeneric[A, B any] struct {
	Value  A
	Other  *B
	Check  func(A) bool
	Stream chan B
}

//laravel:model
type Post struct {
	ID int64
	parityGeneric[int64, string]
	Total parityGeneric[int64, string] `db:",embed"`
}
