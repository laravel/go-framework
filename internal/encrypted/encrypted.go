// Package encrypted lets framework types that refuse plain JSON marshaling
// (such as auth.TwoFactorCredentials) still serialize inside crypt.Encrypted
// columns and retain their stored ciphertext for compare-and-swap updates.
package encrypted

import (
	"reflect"
	"sync"
)

// Codec marshals and unmarshals a type stored in a crypt.Encrypted column.
type Codec struct {
	Marshal   func(any) ([]byte, error)
	Unmarshal func(plaintext []byte, payload string, dst any) error
}

var (
	mu     sync.RWMutex
	codecs = map[reflect.Type]Codec{}
)

// Register associates a custom encrypted codec with T. Packages call Register
// in init for types that must not encode as plain JSON outside encryption.
func Register[T any](marshal func(T) ([]byte, error), unmarshal func(plaintext []byte, payload string, dst *T) error) {
	mu.Lock()
	defer mu.Unlock()

	codecs[reflect.TypeFor[T]()] = Codec{
		Marshal: func(v any) ([]byte, error) {
			return marshal(v.(T))
		},
		Unmarshal: func(plaintext []byte, payload string, dst any) error {
			return unmarshal(plaintext, payload, dst.(*T))
		},
	}
}

// Lookup returns the registered codec for t, if any.
func Lookup(t reflect.Type) (Codec, bool) {
	mu.RLock()
	defer mu.RUnlock()

	c, ok := codecs[t]

	return c, ok
}
