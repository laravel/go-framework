package crypt

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"reflect"

	"go.laravel.com/internal/encrypted"
)

// Encrypted wraps a model field whose database column is stored encrypted with
// the application's key, such as a third-party API token. An Encrypted[string]
// stores encrypted text, while Encrypted with any other type (such as a slice,
// map, or struct) stores encrypted JSON. Store the column as text, and declare
// the field as a pointer when the column is nullable so that nil maps to NULL:
//
//	type User struct {
//		ID               int64                     `json:"id"`
//		GitHubToken      *crypt.Encrypted[string]  `json:"-" db:"github_token"`
//		EmergencyNumbers crypt.Encrypted[[]string] `json:"-"`
//	}
//
// The db package encrypts Encrypted values when binding query parameters and
// decrypts columns when scanning into them, using the connection's [Encrypter].
// Model writes also accept the plain value directly, such as
// db.Values{"github_token": token}.
//
// Decryption tries the current key first and then each previous key.
// [Encrypted.UsesPreviousKey] reports whether a previous key was used. Every
// write encrypts with the current key.
//
// Encrypted refuses to marshal to JSON and formats as Encrypted([redacted]) so
// secrets cannot leak into responses or logs by accident. Tag Encrypted fields
// with json:"-".
type Encrypted[T any] struct {
	// Value holds the decrypted plain value.
	Value T

	previousKey bool
}

// NewEncrypted wraps v in an [Encrypted] column value with T inferred from v.
func NewEncrypted[T any](v T) Encrypted[T] {
	return Encrypted[T]{Value: v}
}

// Encrypt encrypts [Encrypted.Value] with encrypter's current key and returns
// the ciphertext string stored in the database column.
func (e Encrypted[T]) Encrypt(encrypter *Encrypter) (string, error) {
	if codec, ok := encrypted.Lookup(reflect.TypeFor[T]()); ok {
		plaintext, err := codec.Marshal(e.Value)
		if err != nil {
			return "", fmt.Errorf("crypt: couldn't serialize the data for encryption: %w", err)
		}

		return encrypter.encrypt(plaintext), nil
	}
	if value := reflect.ValueOf(&e.Value).Elem(); value.Kind() == reflect.String {
		return encrypter.EncryptString(value.String()), nil
	}

	return encrypter.Encrypt(e.Value)
}

// Decrypt decrypts payload using encrypter and stores the result in
// [Encrypted.Value]. It returns [ErrInvalidPayload], [ErrInvalidMAC], or
// [ErrDecrypt] if decryption fails, or an error if a non-string value cannot be
// decoded from JSON into T.
func (e *Encrypted[T]) Decrypt(encrypter *Encrypter, payload string) error {
	plaintext, previousKey, err := encrypter.decrypt(payload)
	if err != nil {
		return err
	}

	var value T
	if codec, ok := encrypted.Lookup(reflect.TypeFor[T]()); ok {
		if err := codec.Unmarshal(plaintext, payload, &value); err != nil {
			return fmt.Errorf("crypt: the value decrypted, but it isn't the JSON of a %s: %w", reflect.TypeFor[T](), err)
		}
	} else if target := reflect.ValueOf(&value).Elem(); target.Kind() == reflect.String {
		target.SetString(string(plaintext))
	} else if err := json.Unmarshal(plaintext, &value); err != nil {
		return fmt.Errorf("crypt: the value decrypted, but it isn't the JSON of a %s: %w", reflect.TypeFor[T](), err)
	}
	e.Value, e.previousKey = value, previousKey

	return nil
}

// UsesPreviousKey reports whether [Encrypted.Decrypt] decrypted the value with
// a key from APP_PREVIOUS_KEYS instead of the current key. Saving the value
// again re-encrypts it with the current key.
func (e Encrypted[T]) UsesPreviousKey() bool {
	return e.previousKey
}

// MarshalJSON always returns an error so that a model whose Encrypted field
// lacks a json:"-" tag fails to encode instead of exposing the secret.
func (Encrypted[T]) MarshalJSON() ([]byte, error) {
	return nil, errors.New(`crypt: an Encrypted value doesn't encode as JSON, so that it stays on the server; tag the field json:"-"`)
}

// Format writes Encrypted([redacted]) for every [fmt] verb so the secret stays
// out of logs.
func (Encrypted[T]) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, "Encrypted([redacted])")
}
