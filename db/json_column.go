package db

import (
	"bytes"
	"database/sql/driver"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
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
// JSON for T. An empty JSON array scans into a map or struct, at any depth,
// as an empty one, since PHP's json_encode writes an empty associative array
// as [].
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
		value = *new(T)
		if json.Unmarshal(data, &value, emptyPHPArrays) != nil {
			return fmt.Errorf("db: the column isn't the JSON of a %s: %w", reflect.TypeFor[T](), err)
		}
	}
	j.V = value

	return nil
}

// emptyPHPArrays decodes an empty JSON array into a map or struct as an empty
// one, since PHP's json_encode writes an empty associative array as []. Types
// that decode themselves, such as a nested JSON, are left to their methods.
var emptyPHPArrays = json.WithUnmarshalers(json.UnmarshalFromFunc(func(dec *jsontext.Decoder, v any) error {
	switch v.(type) {
	case json.Unmarshaler, json.UnmarshalerFrom:
		return errors.ErrUnsupported
	}

	target := reflect.ValueOf(v).Elem()
	if dec.PeekKind() != '[' || (target.Kind() != reflect.Map && target.Kind() != reflect.Struct) {
		return errors.ErrUnsupported
	}

	raw, err := dec.ReadValue()
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(raw[1:len(raw)-1])) != 0 {
		return json.Unmarshal(raw, v)
	}
	if target.Kind() == reflect.Map {
		target.Set(reflect.MakeMap(target.Type()))
	} else {
		target.SetZero()
	}

	return nil
}))

// MarshalJSON encodes V directly as JSON.
func (j JSON[T]) MarshalJSON() ([]byte, error) {
	return json.Marshal(j.V)
}

// UnmarshalJSON decodes data directly into V.
func (j *JSON[T]) UnmarshalJSON(data []byte) error {
	return json.Unmarshal(data, &j.V)
}
