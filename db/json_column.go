package db

import (
	"database/sql/driver"
	"encoding/json/v2"
	"fmt"
	"reflect"
)

// JSON wraps a Go value stored in a JSON database column, such as a slice,
// map, or settings struct, exposing the value in V like [database/sql.Null]:
//
//	type Ticket struct {
//		ID       int64                    `json:"id"`
//		Steps    db.JSON[[]string]        `json:"steps"`
//		Settings *db.JSON[TicketSettings] `json:"settings"`
//	}
//
//	ticket := models.Ticket{Steps: db.NewJSON(steps)}
//	first := ticket.Steps.V[0]
//
// Queries marshal V with encoding/json/v2 when binding and unmarshal column
// values back into V when scanning. Use a pointer (*db.JSON[T]) for nullable
// columns so nil maps to SQL NULL. JSON also implements JSON marshaling and
// unmarshaling transparently as V, so serialized models emit `"steps": [...]`
// directly.
type JSON[T any] struct {
	// V is the underlying Go value stored as JSON.
	V T
}

// NewJSON wraps v in a [JSON] column value with T inferred from v.
func NewJSON[T any](v T) JSON[T] {
	return JSON[T]{V: v}
}

// jsonDocument is a [JSON] of any type, or a pointer to one.
type jsonDocument interface {
	jsonDocument()
}

func (j JSON[T]) jsonDocument() {}

// Value encodes V as a JSON string for database drivers.
func (j JSON[T]) Value() (driver.Value, error) {
	data, err := json.Marshal(j.V)
	if err != nil {
		return nil, fmt.Errorf("db: the %s doesn't encode as JSON: %w", reflect.TypeFor[T](), err)
	}

	return string(data), nil
}

// Scan decodes a string or byte slice JSON column into V. It returns an error
// if src is NULL (use *db.JSON[T] for nullable columns) or contains invalid
// JSON for T.
func (j *JSON[T]) Scan(src any) error {
	var data []byte
	switch src := src.(type) {
	case string:
		data = []byte(src)
	case []byte:
		data = src
	case nil:
		return fmt.Errorf("db: the column is NULL, which a db.JSON[%s] can't hold: declare the field as a *db.JSON", reflect.TypeFor[T]())
	default:
		return fmt.Errorf("db: a JSON column holds text, but this one holds a %T", src)
	}

	var value T
	if err := json.Unmarshal(data, &value); err != nil {
		return fmt.Errorf("db: the column isn't the JSON of a %s: %w", reflect.TypeFor[T](), err)
	}
	j.V = value

	return nil
}

// MarshalJSON encodes V directly as JSON.
func (j JSON[T]) MarshalJSON() ([]byte, error) {
	return json.Marshal(j.V, json.Deterministic(true))
}

// UnmarshalJSON decodes data directly into V.
func (j *JSON[T]) UnmarshalJSON(data []byte) error {
	return json.Unmarshal(data, &j.V)
}
