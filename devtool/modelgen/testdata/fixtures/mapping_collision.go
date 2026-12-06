package example

type parityFirst struct {
	First int `db:"shared"`
}

type paritySecond struct {
	Second string `db:"shared"`
}

//laravel:model
type parityCollisionModel struct {
	parityFirst
	paritySecond
}
