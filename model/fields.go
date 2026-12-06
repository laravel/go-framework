package model

import (
	"slices"
	"time"
)

// Predicate is a condition for a model query. Construct predicates with fields.
type Predicate[M any] struct {
	apply func(*Builder[M]) *Builder[M]
}

// Field identifies a column and the type of values compared with it.
type Field[M, V any] struct {
	name string
}

// NewField constructs a field for a model column. Query methods still validate
// the column against the model's runtime schema.
func NewField[M, V any](name string) Field[M, V] {
	return Field[M, V]{name: name}
}

func (f Field[M, V]) column() string { return f.name }

// Eq adds an equality condition (column = value), as in [Builder.WhereEq].
func (f Field[M, V]) Eq(value V) Predicate[M] {
	return Predicate[M]{func(b *Builder[M]) *Builder[M] { return b.WhereEq(f.name, value) }}
}

// Ne adds an inequality condition (column != value), as in [Builder.WhereNe].
func (f Field[M, V]) Ne(value V) Predicate[M] {
	return Predicate[M]{func(b *Builder[M]) *Builder[M] { return b.WhereNe(f.name, value) }}
}

// In adds an IN condition (column in values). It copies values so a later
// change to the caller's slice does not change this predicate.
func (f Field[M, V]) In(values ...V) Predicate[M] {
	values = slices.Clone(values)
	return Predicate[M]{func(b *Builder[M]) *Builder[M] { return b.WhereIn(f.name, values) }}
}

// NotIn adds a NOT IN condition (column not in values). It copies values so a
// later change to the caller's slice does not change this predicate.
func (f Field[M, V]) NotIn(values ...V) Predicate[M] {
	values = slices.Clone(values)
	return Predicate[M]{func(b *Builder[M]) *Builder[M] { return b.WhereNotIn(f.name, values) }}
}

// Number is a numeric type supported by NumericField.
type Number interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~uintptr |
		~float32 | ~float64
}

// NumericField supports numeric comparisons.
type NumericField[M any, V Number] struct{ Field[M, V] }

// NewNumericField constructs a numeric field.
func NewNumericField[M any, V Number](name string) NumericField[M, V] {
	return NumericField[M, V]{NewField[M, V](name)}
}

// Gt matches values greater than value.
func (f NumericField[M, V]) Gt(value V) Predicate[M] {
	return Predicate[M]{func(b *Builder[M]) *Builder[M] { return b.WhereGt(f.name, value) }}
}

// Ge matches values greater than or equal to value.
func (f NumericField[M, V]) Ge(value V) Predicate[M] {
	return Predicate[M]{func(b *Builder[M]) *Builder[M] { return b.WhereGe(f.name, value) }}
}

// Lt matches values less than value.
func (f NumericField[M, V]) Lt(value V) Predicate[M] {
	return Predicate[M]{func(b *Builder[M]) *Builder[M] { return b.WhereLt(f.name, value) }}
}

// Le matches values less than or equal to value.
func (f NumericField[M, V]) Le(value V) Predicate[M] {
	return Predicate[M]{func(b *Builder[M]) *Builder[M] { return b.WhereLe(f.name, value) }}
}

// Between matches the inclusive range.
func (f NumericField[M, V]) Between(low, high V) Predicate[M] {
	return Predicate[M]{func(b *Builder[M]) *Builder[M] { return b.WhereBetween(f.name, low, high) }}
}

// StringField supports SQL LIKE comparisons.
type StringField[M any, V ~string] struct{ Field[M, V] }

// NewStringField constructs a string field.
func NewStringField[M any, V ~string](name string) StringField[M, V] {
	return StringField[M, V]{NewField[M, V](name)}
}

// Like matches a SQL LIKE pattern using the requested case sensitivity.
func (f StringField[M, V]) Like(pattern string, caseSensitive bool) Predicate[M] {
	return Predicate[M]{func(b *Builder[M]) *Builder[M] { return b.WhereLike(f.name, pattern, caseSensitive) }}
}

// NotLike excludes a SQL LIKE pattern using the requested case sensitivity.
func (f StringField[M, V]) NotLike(pattern string, caseSensitive bool) Predicate[M] {
	return Predicate[M]{func(b *Builder[M]) *Builder[M] { return b.WhereNotLike(f.name, pattern, caseSensitive) }}
}

// BooleanField supports boolean comparisons.
type BooleanField[M any, V ~bool] struct{ Field[M, V] }

// NewBooleanField constructs a boolean field.
func NewBooleanField[M any, V ~bool](name string) BooleanField[M, V] {
	return BooleanField[M, V]{NewField[M, V](name)}
}

// IsTrue matches true values.
func (f BooleanField[M, V]) IsTrue() Predicate[M] {
	return f.Eq(V(true))
}

// IsFalse matches false values.
func (f BooleanField[M, V]) IsFalse() Predicate[M] {
	return f.Eq(V(false))
}

// NullableField supports NULL tests and comparisons with non-NULL values.
type NullableField[M, V any] struct{ Field[M, V] }

// NewNullableField constructs a nullable field.
func NewNullableField[M, V any](name string) NullableField[M, V] {
	return NullableField[M, V]{NewField[M, V](name)}
}

// IsNull matches NULL values.
func (f NullableField[M, V]) IsNull() Predicate[M] {
	return Predicate[M]{func(b *Builder[M]) *Builder[M] { return b.WhereNull(f.name) }}
}

// IsNotNull matches non-NULL values.
func (f NullableField[M, V]) IsNotNull() Predicate[M] {
	return Predicate[M]{func(b *Builder[M]) *Builder[M] { return b.WhereNotNull(f.name) }}
}

// DateTimeField supports time comparisons.
type DateTimeField[M any] struct{ Field[M, time.Time] }

// NewDateTimeField constructs a time field.
func NewDateTimeField[M any](name string) DateTimeField[M] {
	return DateTimeField[M]{NewField[M, time.Time](name)}
}

// Before matches times before value.
func (f DateTimeField[M]) Before(value time.Time) Predicate[M] {
	return Predicate[M]{func(b *Builder[M]) *Builder[M] { return b.WhereLt(f.name, value) }}
}

// After matches times after value.
func (f DateTimeField[M]) After(value time.Time) Predicate[M] {
	return Predicate[M]{func(b *Builder[M]) *Builder[M] { return b.WhereGt(f.name, value) }}
}

// Between matches the inclusive time range.
func (f DateTimeField[M]) Between(low, high time.Time) Predicate[M] {
	return Predicate[M]{func(b *Builder[M]) *Builder[M] { return b.WhereBetween(f.name, low, high) }}
}

// OrderField is a field belonging to the model being ordered.
type OrderField[M any] interface {
	column() string
	modelOwner(M)
}

func (Field[M, V]) modelOwner(M) {}

// WhereExpr joins predicates with AND and returns a new builder, as in [Builder.Where].
func (b *Builder[M]) WhereExpr(predicates ...Predicate[M]) *Builder[M] {
	for _, predicate := range predicates {
		if predicate.apply == nil {
			panic("model: a zero Predicate has no condition: construct it with a field method, such as Eq")
		}
		b = predicate.apply(b)
	}

	return b
}

// OrderByField sorts by a field in ascending order.
func (b *Builder[M]) OrderByField(field OrderField[M]) *Builder[M] {
	return b.OrderBy(field.column())
}

// OrderByDescField sorts by a field in descending order.
func (b *Builder[M]) OrderByDescField(field OrderField[M]) *Builder[M] {
	return b.OrderByDesc(field.column())
}

// LatestBy sorts by a field in descending order.
func (b *Builder[M]) LatestBy(field OrderField[M]) *Builder[M] {
	return b.OrderByDescField(field)
}

// OldestBy sorts by a field in ascending order.
func (b *Builder[M]) OldestBy(field OrderField[M]) *Builder[M] {
	return b.OrderByField(field)
}
