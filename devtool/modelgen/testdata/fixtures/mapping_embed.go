package example

type parityBase struct {
	ID      int64
	Title   string
	Ignored string `db:"-"`
}

type parityMoney struct {
	Amount   int64
	Currency string `db:"code"`
}

//laravel:model
type parityModel struct {
	parityBase
	Title    string      `db:"title"`
	Total    parityMoney `db:"price,embed"`
	Relation *parityBase `model:"belongs_to"`
}
