package validation

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
)

// Sometimes wraps a field that a request may omit entirely, such as a JSON
// PATCH payload sending only changed fields. Present reports whether the
// request included the field (even as null), and Value holds the decoded value:
//
//	type EditProfile struct {
//		Name validation.Sometimes[string]  `json:"name"`
//		Bio  validation.Sometimes[*string] `json:"bio"`
//	}
//
// Request binding and validation populate Sometimes automatically. When the
// request omits the field, validation skips every rule on the field (including
// required rules) as well as any rules on nested fields inside it.
//
// Sometimes marshals as its Value. Tagging the field with omitzero omits it
// from JSON output whenever Present is false.
type Sometimes[T any] struct {
	Value   T
	Present bool
}

// Get returns the decoded value and whether the request included the field.
func (s Sometimes[T]) Get() (T, bool) {
	return s.Value, s.Present
}

// OptionalValue returns s.Value and whether the request included the field.
// Database and model writes read this method to unwrap present values and skip
// omitted fields when a Sometimes value is passed in db.Values.
func (s Sometimes[T]) OptionalValue() (any, bool) {
	return s.Value, s.Present
}

// IsZero reports whether the request omitted the field.
func (s Sometimes[T]) IsZero() bool {
	return !s.Present
}

// MarshalJSONTo encodes s.Value as JSON.
func (s Sometimes[T]) MarshalJSONTo(enc *jsontext.Encoder) error {
	return json.MarshalEncode(enc, s.Value)
}

// UnmarshalJSONFrom decodes a JSON value into s.Value and sets s.Present to
// true.
func (s *Sometimes[T]) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	s.Present = true

	return json.UnmarshalDecode(dec, &s.Value)
}
