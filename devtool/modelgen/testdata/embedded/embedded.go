package embedded

import "time"

type Score int64

const ArrayLength = 4

type PrivateInterface interface {
	private()
}

type WithPrivateInterface struct {
	Value PrivateInterface
}

type WithAnonymousInterface struct {
	Value         interface{ private() }
	Data          struct{ private int }
	Count         privateCount
	Label         privateLabel
	Ready         privateReady
	Optional      *privateCount
	NamedOptional privatePointer
}

type privateCount int64
type privateLabel string
type privateReady bool
type privatePointer *privateCount

type WithPointerEmbedding struct {
	*WithAnonymousInterface
}

type Base struct {
	ID      int64
	Score   Score
	AddedAt time.Time
	hidden  string
}

type Money struct {
	Amount   Score
	Currency string `db:"currency_code"`
}

type WithNested struct {
	Metadata struct {
		Label string
		Score Score
	}
}

type Generic[T any] struct {
	Value  T
	Check  func(T) bool
	Stream chan T
}

type GenericAlias[T any] = Generic[T]

type GenericPrivate[T any] struct {
	Secret interface{ private(T) }
}

type hiddenPrivate struct {
	NestedSecret interface{ private() }
}

type NestedPrivate struct {
	hiddenPrivate
	Other string `db:"-"`
}

type shadowedPrivate struct {
	Value interface{ private() }
}

type Shadowed struct {
	shadowedPrivate
	Extra string
}

func (Shadowed) Value() int { return 0 }

type hiddenDetails struct {
	SecretNamed interface{ private() }
}

type NamedPrivate struct {
	Details hiddenDetails `db:",embed"`
}

type Payload[T any] struct {
	Items T
}

type More[T any] struct {
	Extra T
}

type Array[T any] struct {
	Bytes T
}

type Structure[T any] struct {
	Details T
}

type GenericCount[T any] int64
type GenericCountAlias[T any] = GenericCount[T]
