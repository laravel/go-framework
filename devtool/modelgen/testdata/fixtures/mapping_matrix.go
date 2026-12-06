package example

type parityMatrixDeep struct {
	Deep int64 `db:"depth"`
}

type parityMatrixFirst struct {
	parityMatrixDeep
	First int64 `db:"equal"`
}

type ParityMatrixSecond struct {
	Second string `db:"equal"`
	Near   string `db:"depth"`
}

type parityMatrixInner struct {
	Amount int64 `db:"value"`
}

type parityMatrixOuter struct {
	Inner parityMatrixInner `db:"part,embed"`
}

type ParityNested struct{ Value int64 }
type ParityPointer = *ParityNested

//laravel:model
type parityMatrixModel struct {
	parityMatrixFirst
	*ParityMatrixSecond
	Nested  parityMatrixOuter `db:"total,embed"`
	Pointer *int64
	Alias   ParityPointer `db:"alias"`
	hidden  string
	Ignored string             `db:"-"`
	Related *parityMatrixInner `model:"belongs_to"`
}
