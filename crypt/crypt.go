// Package crypt encrypts and decrypts values using AES with the application's
// keys.
//
// [EncryptString] and [DecryptString] use the keys configured on the
// application in ctx, passing the request in a handler or the context of a job,
// listener, or command:
//
//	payload, err := crypt.EncryptString(r, token)
//	if err != nil {
//		return web.Fail(err)
//	}
//
//	token, err := crypt.DecryptString(r, payload)
//
// [Encrypter] encrypts values into base64-encoded JSON payloads using AES-CBC
// with an HMAC-SHA256 MAC or AES-GCM. Decryption tries the current key first
// and then each previous key, so you can rotate APP_KEY without invalidating
// existing ciphertexts. Call [New] to build an [Encrypter] with your own keys:
//
//	encrypter, err := crypt.New(key, crypt.AES256CBC)
//	if err != nil {
//		return err
//	}
//
//	payload := encrypter.EncryptString("secret")
//	secret, err := encrypter.DecryptString(payload)
//
// To encrypt database columns automatically on read and write, use the
// [Encrypted] generic field type on your models.
package crypt

import (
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

// Cipher identifies the AES encryption algorithm used by an [Encrypter]. The
// zero value is [AES256CBC].
type Cipher int

const (
	// AES256CBC selects AES-256 in CBC mode authenticated with HMAC-SHA256.
	AES256CBC Cipher = iota
	// AES128CBC selects AES-128 in CBC mode authenticated with HMAC-SHA256.
	AES128CBC
	// AES256GCM selects AES-256 in GCM authenticated encryption mode.
	AES256GCM
	// AES128GCM selects AES-128 in GCM authenticated encryption mode.
	AES128GCM
)

var cipherNames = map[Cipher]string{
	AES256CBC: "aes-256-cbc",
	AES128CBC: "aes-128-cbc",
	AES256GCM: "aes-256-gcm",
	AES128GCM: "aes-128-gcm",
}

// ParseCipher parses a cipher name such as "aes-256-gcm", ignoring case. It
// returns an error if name is not a supported cipher.
func ParseCipher(name string) (Cipher, error) {
	for c, n := range cipherNames {
		if strings.EqualFold(n, name) {
			return c, nil
		}
	}

	return 0, fmt.Errorf("crypt: the cipher %q isn't supported; supported ciphers are aes-128-cbc, aes-256-cbc, aes-128-gcm, and aes-256-gcm", name)
}

// String returns the cipher's uppercase name, such as "AES-256-CBC".
func (c Cipher) String() string {
	return strings.ToUpper(cipherNames[c])
}

// KeySize returns the required key length in bytes for c (16 for AES-128, 32
// for AES-256).
func (c Cipher) KeySize() int {
	if c == AES128CBC || c == AES128GCM {
		return 16
	}

	return 32
}

// UnmarshalText parses text as a cipher name using [ParseCipher] and stores the
// result in c.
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

// Sentinel errors returned by encryption and decryption operations. Match them
// with [errors.Is].
var (
	// ErrInvalidPayload is returned when a payload is not valid base64-encoded
	// encrypted JSON or has an IV of the wrong length.
	ErrInvalidPayload = errors.New("crypt: the payload is invalid")
	// ErrInvalidMAC is returned when a CBC payload's HMAC does not match any
	// configured key, indicating tampering or a wrong key.
	ErrInvalidMAC = errors.New("crypt: the MAC is invalid")
	// ErrDecrypt is returned when ciphertext decryption, padding verification,
	// GCM tag authentication, or JSON decoding fails.
	ErrDecrypt = errors.New("crypt: could not decrypt the data")
	// ErrMissingKey is returned when no application encryption key (APP_KEY) is
	// configured.
	ErrMissingKey = errors.New("crypt: no application encryption key has been specified; run `go run . key:generate` to create one")
)

// Encrypter encrypts values with its current key and decrypts payloads using
// the current key or any configured previous key. It is safe for concurrent
// use.
type Encrypter struct {
	keys   [][]byte // the current key, then the previous keys
	cipher Cipher
	// blocks are the AES ciphers of keys, which are safe for concurrent
	// use, so each key's schedule is expanded once.
	blocks []cipher.Block
}

// New returns an [Encrypter] configured with cipher, current key, and optional
// previous keys for decrypting rotated payloads. Each key may be raw bytes or a
// "base64:"-prefixed string as returned by [GenerateKey] and stored in APP_KEY.
// New returns [ErrMissingKey] if key is empty, or an error if any key is not
// valid base64 or does not match [Cipher.KeySize].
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

	return &Encrypter{keys: keys, cipher: cipher, blocks: newBlocks(keys)}, nil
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

// GenerateKey generates a random key sized for cipher and returns it in the
// "base64:..." format expected by APP_KEY.
func GenerateKey(cipher Cipher) string {
	key := make([]byte, cipher.KeySize())
	rand.Read(key)

	return "base64:" + base64.StdEncoding.EncodeToString(key)
}

// Cipher returns the [Cipher] configured on e.
func (e *Encrypter) Cipher() Cipher {
	return e.cipher
}

// Keys returns the raw encryption keys held by e. The first element is the
// current key used for encryption, followed by any previous keys accepted
// during decryption.
func (e *Encrypter) Keys() [][]byte {
	return e.keys
}

// EncryptString encrypts value with the current key and returns the
// base64-encoded payload.
func (e *Encrypter) EncryptString(value string) string {
	return e.encrypt([]byte(value))
}

// DecryptString decrypts a payload produced by [Encrypter.EncryptString],
// trying the current key first and then each previous key. It returns
// [ErrInvalidPayload], [ErrInvalidMAC], or [ErrDecrypt] if decryption fails.
func (e *Encrypter) DecryptString(payload string) (string, error) {
	plaintext, _, err := e.decrypt(payload)

	return string(plaintext), err
}

// Encrypt encodes value as JSON and encrypts it with the current key. Use
// [Encrypter.EncryptString] when encrypting a plain string without JSON
// encoding.
func (e *Encrypter) Encrypt(value any) (string, error) {
	plaintext, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("crypt: couldn't serialize the data for encryption: %w", err)
	}

	return e.encrypt(plaintext), nil
}

// Decrypt decrypts a payload produced by [Encrypter.Encrypt] and decodes its
// JSON as T:
//
//	token, err := encrypter.Decrypt[OAuthToken](payload)
//
// It returns [ErrInvalidPayload], [ErrInvalidMAC], or [ErrDecrypt] if
// decryption or JSON decoding fails.
func (e *Encrypter) Decrypt[T any](payload string) (T, error) {
	var value T
	plaintext, _, err := e.decrypt(payload)
	if err != nil {
		return value, err
	}
	if err := json.Unmarshal(plaintext, &value); err != nil {
		return value, ErrDecrypt
	}

	return value, nil
}

// EncryptString encrypts value using the keys of the application in ctx, as
// [Encrypter.EncryptString] does. It returns [ErrMissingKey] if the application
// has no APP_KEY, and panics if ctx does not carry an application scope.
func EncryptString(ctx context.Context, value string) (string, error) {
	e, err := encrypter(ctx, "crypt.EncryptString")
	if err != nil {
		return "", err
	}

	return e.EncryptString(value), nil
}

// DecryptString decrypts a payload produced by [EncryptString] using the keys
// of the application in ctx, as [Encrypter.DecryptString] does. It returns
// [ErrMissingKey] if the application has no APP_KEY, or [ErrInvalidPayload],
// [ErrInvalidMAC], or [ErrDecrypt] if decryption fails. It panics if ctx does
// not carry an application scope.
func DecryptString(ctx context.Context, payload string) (string, error) {
	e, err := encrypter(ctx, "crypt.DecryptString")
	if err != nil {
		return "", err
	}

	return e.DecryptString(payload)
}

// Encrypt encodes value as JSON and encrypts it using the keys of the
// application in ctx, as [Encrypter.Encrypt] does. It returns [ErrMissingKey]
// if the application has no APP_KEY, and panics if ctx does not carry an
// application scope.
func Encrypt(ctx context.Context, value any) (string, error) {
	e, err := encrypter(ctx, "crypt.Encrypt")
	if err != nil {
		return "", err
	}

	return e.Encrypt(value)
}

// Decrypt decrypts a payload produced by [Encrypt] and decodes its JSON as T
// using the keys of the application in ctx:
//
//	token, err := crypt.Decrypt[OAuthToken](r, payload)
//
// It returns [ErrMissingKey] if the application has no APP_KEY, or
// [ErrInvalidPayload], [ErrInvalidMAC], or [ErrDecrypt] if decryption or JSON
// decoding fails. It panics if ctx does not carry an application scope.
func Decrypt[T any](ctx context.Context, payload string) (T, error) {
	var zero T
	e, err := encrypter(ctx, "crypt.Decrypt")
	if err != nil {
		return zero, err
	}

	return e.Decrypt[T](payload)
}

// From returns the [Encrypter] configured for the application in ctx. It
// returns [ErrMissingKey] if the application has no APP_KEY, and panics if ctx
// does not carry an application scope.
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

func (e *Encrypter) encrypt(plaintext []byte) string {
	iv := make([]byte, e.cipher.ivSize())
	rand.Read(iv)

	p := payload{IV: base64.StdEncoding.EncodeToString(iv)}
	if e.cipher.aead() {
		sealed := newGCM(e.blocks[0]).Seal(nil, iv, plaintext, nil)
		tagAt := len(sealed) - gcmTagSize
		p.Value = base64.StdEncoding.EncodeToString(sealed[:tagAt])
		p.Tag = base64.StdEncoding.EncodeToString(sealed[tagAt:])
	} else {
		padded := pad(plaintext)
		cipher.NewCBCEncrypter(e.blocks[0], iv).CryptBlocks(padded, padded)
		p.Value = base64.StdEncoding.EncodeToString(padded)
		p.MAC = hex.EncodeToString(mac(e.keys[0], p.IV, p.Value))
	}

	encoded, _ := json.Marshal(p)

	return base64.StdEncoding.EncodeToString(encoded)
}

// newBlocks returns the AES cipher of each key, which parseKey checked is an
// AES key size, so creating them can't fail.
func newBlocks(keys [][]byte) []cipher.Block {
	blocks := make([]cipher.Block, len(keys))
	for i, key := range keys {
		blocks[i], _ = aes.NewCipher(key)
	}

	return blocks
}

func newGCM(block cipher.Block) cipher.AEAD {
	gcm, _ := cipher.NewGCM(block)

	return gcm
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

		plaintext := make([]byte, len(ciphertext))
		cipher.NewCBCDecrypter(e.blocks[i], iv).CryptBlocks(plaintext, ciphertext)
		plaintext, err := unpad(plaintext)

		return plaintext, i > 0, err
	}

	return nil, false, ErrInvalidMAC
}

func (e *Encrypter) decryptGCM(iv, ciphertext, tag []byte) ([]byte, bool, error) {
	if len(tag) != gcmTagSize {
		return nil, false, ErrDecrypt
	}

	sealed := append(ciphertext, tag...)
	for i, block := range e.blocks {
		if plaintext, err := newGCM(block).Open(nil, iv, sealed, nil); err == nil {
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
