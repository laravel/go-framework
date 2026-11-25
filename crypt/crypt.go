// Package crypt encrypts and decrypts values with the application's keys.
//
// [EncryptString] and [DecryptString] use the keys of the application that
// ctx carries, from the request in a handler, or the ctx of a job,
// listener, or command:
//
//	payload, err := crypt.EncryptString(r, token)
//	token, err := crypt.DecryptString(ctx, payload)
//
// An [Encrypter] encrypts with AES, either in CBC mode with an HMAC-SHA256 MAC
// or in GCM mode, into a base64-encoded JSON payload. Decrypting tries the
// current key, then each previous key, so an application can rotate its key
// without losing data. [New] makes one with keys of your own:
//
//	encrypter, err := crypt.New(key, crypt.AES256CBC)
//	payload, err := encrypter.EncryptString("secret")
//	secret, err := encrypter.DecryptString(payload)
//
// A model field of type [Encrypted] stores its column encrypted.
package crypt

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"go.laravel.com/internal/scope"
)

// A Cipher is the algorithm an [Encrypter] uses. The zero value is [AES256CBC].
type Cipher int

const (
	AES256CBC Cipher = iota // AES-256 in CBC mode, with an HMAC-SHA256 MAC
	AES128CBC               // AES-128 in CBC mode, with an HMAC-SHA256 MAC
	AES256GCM               // AES-256 in GCM mode
	AES128GCM               // AES-128 in GCM mode
)

var cipherNames = map[Cipher]string{
	AES256CBC: "aes-256-cbc",
	AES128CBC: "aes-128-cbc",
	AES256GCM: "aes-256-gcm",
	AES128GCM: "aes-128-gcm",
}

// ParseCipher returns the cipher with the given name, such as "aes-256-gcm",
// ignoring case.
func ParseCipher(name string) (Cipher, error) {
	for c, n := range cipherNames {
		if strings.EqualFold(n, name) {
			return c, nil
		}
	}

	return 0, fmt.Errorf("crypt: the cipher %q isn't supported; supported ciphers are aes-128-cbc, aes-256-cbc, aes-128-gcm, and aes-256-gcm", name)
}

// String returns the cipher's name in upper case, such as "AES-256-CBC".
func (c Cipher) String() string {
	return strings.ToUpper(cipherNames[c])
}

// KeySize returns the cipher's key size in bytes.
func (c Cipher) KeySize() int {
	if c == AES128CBC || c == AES128GCM {
		return 16
	}

	return 32
}

// UnmarshalText parses a cipher name, as [ParseCipher] does.
func (c *Cipher) UnmarshalText(text []byte) error {
	parsed, err := ParseCipher(string(text))
	if err != nil {
		return err
	}
	*c = parsed

	return nil
}

func (c Cipher) aead() bool {
	return c == AES256GCM || c == AES128GCM
}

func (c Cipher) ivSize() int {
	if c.aead() {
		return 12
	}

	return aes.BlockSize
}

const gcmTagSize = 16

// Errors that decrypting returns. Match them with [errors.Is].
var (
	// ErrInvalidPayload means the payload isn't an encrypted payload.
	ErrInvalidPayload = errors.New("crypt: the payload is invalid")
	// ErrInvalidMAC means a CBC payload's MAC matches no key, so the payload
	// was changed or encrypted with another key.
	ErrInvalidMAC = errors.New("crypt: the MAC is invalid")
	// ErrDecrypt means the ciphertext didn't decrypt. A GCM payload that was
	// changed or encrypted with another key fails this way.
	ErrDecrypt = errors.New("crypt: could not decrypt the data")
	// ErrMissingKey means the application has no APP_KEY.
	ErrMissingKey = errors.New("crypt: no application encryption key has been specified; run `go run . key:generate` to create one")
)

// An Encrypter encrypts values with its current key, and decrypts them with
// the current key or a previous one. It is safe for concurrent use.
type Encrypter struct {
	keys   [][]byte // the current key, then the previous keys
	cipher Cipher
}

// New returns an encrypter for key and any previous keys. A key is either the
// raw key bytes or "base64:" followed by the encoded key, the form
// [GenerateKey] returns and APP_KEY holds.
func New(key string, cipher Cipher, previous ...string) (*Encrypter, error) {
	if key == "" {
		return nil, ErrMissingKey
	}

	current, err := parseKey(key, cipher)
	if err != nil {
		return nil, err
	}

	keys := [][]byte{current}
	for i, p := range previous {
		k, err := parseKey(p, cipher)
		if err != nil {
			return nil, fmt.Errorf("crypt: key %d of APP_PREVIOUS_KEYS isn't a valid %s key; list previous keys as they were set in APP_KEY, with their base64: prefix", i+1, cipher)
		}
		keys = append(keys, k)
	}

	return &Encrypter{keys: keys, cipher: cipher}, nil
}

func parseKey(key string, cipher Cipher) ([]byte, error) {
	raw := []byte(key)
	if encoded, ok := strings.CutPrefix(key, "base64:"); ok {
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, errors.New("crypt: the application encryption key isn't valid base64")
		}
		raw = decoded
	}

	if len(raw) != cipher.KeySize() {
		return nil, fmt.Errorf("crypt: the application encryption key is %d bytes, but %s needs %d; run `go run . key:generate --force` to replace it", len(raw), cipher, cipher.KeySize())
	}

	return raw, nil
}

// GenerateKey returns a new random key for the cipher, as "base64:..." for
// APP_KEY.
func GenerateKey(cipher Cipher) string {
	key := make([]byte, cipher.KeySize())
	rand.Read(key)

	return "base64:" + base64.StdEncoding.EncodeToString(key)
}

// Cipher returns the encrypter's cipher.
func (e *Encrypter) Cipher() Cipher {
	return e.cipher
}

// Keys returns the encrypter's keys: the current key, which encrypts, then
// the previous keys, which still decrypt.
func (e *Encrypter) Keys() [][]byte {
	return e.keys
}

// EncryptString encrypts a string.
func (e *Encrypter) EncryptString(value string) (string, error) {
	return e.encrypt([]byte(value))
}

// DecryptString decrypts a payload from [Encrypter.EncryptString], trying the
// current key, then each previous key. The error is [ErrInvalidPayload],
// [ErrInvalidMAC], or [ErrDecrypt].
func (e *Encrypter) DecryptString(payload string) (string, error) {
	plaintext, _, err := e.decrypt(payload)

	return string(plaintext), err
}

// Encrypt encrypts any value, as JSON. Use [Encrypter.EncryptString] for a
// string without JSON encoding.
func (e *Encrypter) Encrypt(value any) (string, error) {
	plaintext, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("crypt: couldn't serialize the data for encryption: %w", err)
	}

	return e.encrypt(plaintext)
}

// Decrypt decrypts a payload from [Encrypter.Encrypt] into the value dst
// points to.
func (e *Encrypter) Decrypt(payload string, dst any) error {
	plaintext, _, err := e.decrypt(payload)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(plaintext, dst); err != nil {
		return ErrDecrypt
	}

	return nil
}

// EncryptString encrypts a string with the keys of the application that ctx
// carries, as [Encrypter.EncryptString] does. It fails with
// [ErrMissingKey] when the application has no APP_KEY, and panics when ctx
// doesn't carry the application.
func EncryptString(ctx context.Context, value string) (string, error) {
	e, err := encrypter(ctx, "crypt.EncryptString")
	if err != nil {
		return "", err
	}

	return e.EncryptString(value)
}

// DecryptString decrypts a payload from [EncryptString] with the keys of the
// application that ctx carries, as [Encrypter.DecryptString] does.
func DecryptString(ctx context.Context, payload string) (string, error) {
	e, err := encrypter(ctx, "crypt.DecryptString")
	if err != nil {
		return "", err
	}

	return e.DecryptString(payload)
}

// Encrypt encrypts any value, as JSON, with the keys of the application that
// ctx carries, as [Encrypter.Encrypt] does.
func Encrypt(ctx context.Context, value any) (string, error) {
	e, err := encrypter(ctx, "crypt.Encrypt")
	if err != nil {
		return "", err
	}

	return e.Encrypt(value)
}

// Decrypt decrypts a payload from [Encrypt] into the value dst points to,
// with the keys of the application that ctx carries, as [Encrypter.Decrypt]
// does.
func Decrypt(ctx context.Context, payload string, dst any) error {
	e, err := encrypter(ctx, "crypt.Decrypt")
	if err != nil {
		return err
	}

	return e.Decrypt(payload, dst)
}

// From returns the encrypter of the application that ctx carries. It fails
// with [ErrMissingKey] when the application has no APP_KEY, and panics when
// ctx doesn't carry the application.
func From(ctx context.Context) (*Encrypter, error) {
	return encrypter(ctx, "crypt.From")
}

// encrypter returns the encrypter of the application that ctx carries.
// function names the exported function that needed it, for the panic.
func encrypter(ctx context.Context, function string) (*Encrypter, error) {
	return scope.Get[interface{ Encrypter() (*Encrypter, error) }](ctx, function).Encrypter()
}

// payload is the wire format shared with Laravel's other implementations, so
// the field order and the empty mac and tag strings must stay as they are.
type payload struct {
	IV    string `json:"iv"`
	Value string `json:"value"`
	MAC   string `json:"mac"`
	Tag   string `json:"tag"`
}

func (e *Encrypter) encrypt(plaintext []byte) (string, error) {
	iv := make([]byte, e.cipher.ivSize())
	rand.Read(iv)

	block, err := aes.NewCipher(e.keys[0])
	if err != nil {
		return "", err
	}

	var p payload
	p.IV = base64.StdEncoding.EncodeToString(iv)

	if e.cipher.aead() {
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			return "", err
		}
		sealed := gcm.Seal(nil, iv, plaintext, nil)
		tagAt := len(sealed) - gcmTagSize
		p.Value = base64.StdEncoding.EncodeToString(sealed[:tagAt])
		p.Tag = base64.StdEncoding.EncodeToString(sealed[tagAt:])
	} else {
		padded := pad(plaintext)
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(padded, padded)
		p.Value = base64.StdEncoding.EncodeToString(padded)
		p.MAC = hex.EncodeToString(mac(e.keys[0], p.IV, p.Value))
	}

	encoded, err := json.Marshal(p)
	if err != nil {
		return "", err
	}

	return base64.StdEncoding.EncodeToString(encoded), nil
}

// decrypt returns the plaintext, and whether a previous key decrypted it.
func (e *Encrypter) decrypt(encoded string) ([]byte, bool, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, false, ErrInvalidPayload
	}

	var p payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, false, ErrInvalidPayload
	}

	iv, errIV := base64.StdEncoding.DecodeString(p.IV)
	ciphertext, errValue := base64.StdEncoding.DecodeString(p.Value)
	tag, errTag := base64.StdEncoding.DecodeString(p.Tag)
	if errIV != nil || errValue != nil || errTag != nil || len(iv) != e.cipher.ivSize() {
		return nil, false, ErrInvalidPayload
	}

	if e.cipher.aead() {
		return e.decryptGCM(iv, ciphertext, tag)
	}

	return e.decryptCBC(p, iv, ciphertext, tag)
}

func (e *Encrypter) decryptCBC(p payload, iv, ciphertext, tag []byte) ([]byte, bool, error) {
	if len(tag) != 0 {
		return nil, false, ErrDecrypt
	}

	want, err := hex.DecodeString(p.MAC)
	if err != nil {
		return nil, false, ErrInvalidMAC
	}

	for i, key := range e.keys {
		if !hmac.Equal(mac(key, p.IV, p.Value), want) {
			continue
		}
		if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
			return nil, false, ErrDecrypt
		}

		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, false, ErrDecrypt
		}
		plaintext := make([]byte, len(ciphertext))
		cipher.NewCBCDecrypter(block, iv).CryptBlocks(plaintext, ciphertext)
		plaintext, err = unpad(plaintext)

		return plaintext, i > 0, err
	}

	return nil, false, ErrInvalidMAC
}

func (e *Encrypter) decryptGCM(iv, ciphertext, tag []byte) ([]byte, bool, error) {
	if len(tag) != gcmTagSize {
		return nil, false, ErrDecrypt
	}

	sealed := append(bytes.Clone(ciphertext), tag...)
	for i, key := range e.keys {
		block, err := aes.NewCipher(key)
		if err != nil {
			continue
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			continue
		}
		if plaintext, err := gcm.Open(nil, iv, sealed, nil); err == nil {
			return plaintext, i > 0, nil
		}
	}

	return nil, false, ErrDecrypt
}

// mac returns the MAC of a CBC payload's base64 IV and ciphertext.
func mac(key []byte, iv, value string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(iv))
	h.Write([]byte(value))

	return h.Sum(nil)
}

func pad(plaintext []byte) []byte {
	n := aes.BlockSize - len(plaintext)%aes.BlockSize
	padded := make([]byte, len(plaintext)+n)
	copy(padded, plaintext)
	for i := len(plaintext); i < len(padded); i++ {
		padded[i] = byte(n)
	}

	return padded
}

func unpad(plaintext []byte) ([]byte, error) {
	n := int(plaintext[len(plaintext)-1])
	if n == 0 || n > aes.BlockSize || n > len(plaintext) {
		return nil, ErrDecrypt
	}
	for _, b := range plaintext[len(plaintext)-n:] {
		if int(b) != n {
			return nil, ErrDecrypt
		}
	}

	return plaintext[:len(plaintext)-n], nil
}
