// Package session keeps data for one visitor across requests.
//
// The StartSession middleware loads a [Session] before the handler runs and
// saves it afterward. A handler reads it from the request:
//
//	r.Session().Put("locale", "fr")
//	locale, _ := r.Session().Value[string]("locale")
//
// Session data is kept as JSON, so a value read back has its JSON type: a
// number is a float64 and a struct is a map. [Value] converts it back to the
// type you ask for.
package session

import (
	"cmp"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"sync"

	"go.laravel.com/internal/dot"
	"go.laravel.com/validation"
)

const (
	idLength    = 40
	oldInputKey = "_old_input"
	errorsKey   = "errors"
	alphabet    = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
)

// lenient replaces text that isn't UTF-8, which any client can send, rather
// than failing to encode it.
var lenient = jsontext.AllowInvalidUTF8(true)

// A Session is one visitor's data. Keys are dot paths, so "cart.items" reads
// the items key of the cart map. A Session is safe for concurrent use.
type Session struct {
	mu        sync.Mutex
	id        string
	destroyed []string
	payload   payload
	// othersOf is the user whose other sessions this request ends, or "".
	othersOf string
}

// UserIDKey is the key of the logged-in user's ID, which package auth keeps
// as text. [DatabaseStore] records it in the user_id column.
const UserIDKey = "_auth.web.id"

// payload is what a store keeps for a session: everything but its ID.
type payload struct {
	Token string         `json:"token"`
	Data  map[string]any `json:"data"`
	// FlashNew are the keys of Data that the next request still reads, and
	// FlashOld are the keys this request removes when it ends.
	FlashNew    []string `json:"flash_new"`
	FlashOld    []string `json:"flash_old"`
	PreviousURL string   `json:"previous_url"`
}

// New returns the session with the given ID and the payload that
// [Session.Encode] returned for it. An ID that [NewID] couldn't have made is
// replaced, so a visitor can't choose their own. A payload that doesn't
// decode, such as nil, starts the session empty.
func New(id string, encoded []byte) *Session {
	if !ValidID(id) {
		id = NewID()
	}

	s := &Session{id: id}
	if json.Unmarshal(encoded, &s.payload) != nil {
		s.payload = payload{}
	}
	if s.payload.Data == nil {
		s.payload.Data = map[string]any{}
	}
	if s.payload.Token == "" {
		s.payload.Token = random(idLength)
	}

	return s
}

// Encode returns the session's payload for its store. It holds everything
// but the session's ID.
func (s *Session) Encode() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()

	// The data holds only JSON values, so encoding it can't fail.
	encoded, _ := json.Marshal(s.payload, lenient)

	return encoded
}

// NewID returns a random session ID.
func NewID() string {
	return random(idLength)
}

// ValidID reports whether id has the form of a session ID.
func ValidID(id string) bool {
	if len(id) != idLength {
		return false
	}
	for _, c := range []byte(id) {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9') {
			return false
		}
	}

	return true
}

func random(length int) string {
	text := make([]byte, 0, length)
	buffer := make([]byte, length)
	for len(text) < length {
		rand.Read(buffer)
		for _, b := range buffer {
			// Bytes at or above 248 would favor the start of the alphabet.
			if b < 248 && len(text) < length {
				text = append(text, alphabet[int(b)%len(alphabet)])
			}
		}
	}

	return string(text)
}

// ID returns the session's ID.
func (s *Session) ID() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.id
}

// Get returns a copy of the value at key, or nil when there is none.
func (s *Session) Get(key string) any {
	s.mu.Lock()
	defer s.mu.Unlock()

	value, _ := dot.Get(s.payload.Data, key)

	return jsonCopy(value)
}

// Value returns the session's value at key as a T. It reports false when the
// key is missing or its value isn't a T.
func (s *Session) Value[T any](key string) (T, bool) {
	var zero T

	value := s.Get(key)
	if value == nil {
		return zero, false
	}
	if typed, ok := value.(T); ok {
		return typed, true
	}

	// The session holds JSON types, so decode the value into T.
	encoded, err := json.Marshal(value)
	if err != nil {
		return zero, false
	}
	var typed T
	if err := json.Unmarshal(encoded, &typed); err != nil {
		return zero, false
	}

	return typed, true
}

// Has reports whether key holds a value other than nil.
func (s *Session) Has(key string) bool {
	return s.Get(key) != nil
}

// Exists reports whether key is present, even when its value is nil.
func (s *Session) Exists(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, ok := dot.Get(s.payload.Data, key)

	return ok
}

// Put stores a copy of value at key. It panics when JSON can't encode the
// value, such as a channel or a function.
func (s *Session) Put(key string, value any) {
	value = jsonCopy(value)

	s.mu.Lock()
	defer s.mu.Unlock()

	dot.Set(s.payload.Data, key, value)
}

// jsonCopy returns value as a later request reads it back, and shares
// nothing with the caller, so changing either leaves the other alone.
func jsonCopy(value any) any {
	encoded, err := json.Marshal(value, lenient)
	if err != nil {
		panic(fmt.Sprintf("session: a %T can't be stored: %v", value, err))
	}

	var decoded any
	json.Unmarshal(encoded, &decoded)

	return decoded
}

// Pull returns the value at key and removes it.
func (s *Session) Pull(key string) any {
	s.mu.Lock()
	defer s.mu.Unlock()

	value, _ := dot.Get(s.payload.Data, key)
	dot.Forget(s.payload.Data, key)

	return value
}

// Forget removes the given keys.
func (s *Session) Forget(keys ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, key := range keys {
		dot.Forget(s.payload.Data, key)
	}
}

// Flush removes everything from the session except its CSRF token, so the
// visitor's open forms still submit.
func (s *Session) Flush() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.payload = payload{Token: s.payload.Token, Data: map[string]any{}}
}

// All returns a copy of the session's data.
func (s *Session) All() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()

	return dot.Clone(s.payload.Data)
}

// Flash stores value at key for the next request only.
func (s *Session) Flash(key string, value any) {
	value = jsonCopy(value)

	s.mu.Lock()
	defer s.mu.Unlock()

	dot.Set(s.payload.Data, key, value)
	s.payload.FlashNew = appendUnique(s.payload.FlashNew, key)
	s.payload.FlashOld = without(s.payload.FlashOld, key)
}

// Now stores value at key for the current request only.
func (s *Session) Now(key string, value any) {
	value = jsonCopy(value)

	s.mu.Lock()
	defer s.mu.Unlock()

	dot.Set(s.payload.Data, key, value)
	s.payload.FlashOld = appendUnique(s.payload.FlashOld, key)
}

// Reflash keeps all flash data for one more request.
func (s *Session) Reflash() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.payload.FlashNew = appendUnique(s.payload.FlashNew, s.payload.FlashOld...)
	s.payload.FlashOld = nil
}

// Keep keeps the given flash keys for one more request.
func (s *Session) Keep(keys ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.payload.FlashNew = appendUnique(s.payload.FlashNew, keys...)
	s.payload.FlashOld = without(s.payload.FlashOld, keys...)
}

// AgeFlash removes the flash data the previous request left and marks this
// request's flash data as the next to go. StartSession calls it before it
// saves the session.
func (s *Session) AgeFlash() {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, key := range s.payload.FlashOld {
		dot.Forget(s.payload.Data, key)
	}
	s.payload.FlashOld, s.payload.FlashNew = s.payload.FlashNew, nil
}

// passwordFields are left out of old input, so a password is never written
// to the session's store or sent back in a form.
var passwordFields = []string{"password", "password_confirmation", "current_password", "_form"}

// FlashInput flashes input, so the next request can show a form with what
// the visitor typed. Password fields are left out.
func (s *Session) FlashInput(input map[string]any) {
	kept := make(map[string]any, len(input))
	for key, value := range input {
		if !slices.Contains(passwordFields, key) {
			kept[key] = value
		}
	}

	s.Flash(oldInputKey, kept)
}

// OldInput returns the value at key in the input the previous request
// flashed, and whether the input had the key. A field the visitor left
// empty is present, with a nil value.
func (s *Session) OldInput(key string) (any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	value, ok := dot.Get(s.payload.Data, oldInputKey+"."+key)

	return jsonCopy(value), ok
}

// DefaultBag is the error bag of a form that doesn't name one.
const DefaultBag = "default"

// FlashErrors flashes a form's errors, so the next request can show them in
// the order the form declares its fields. The bag names the form on a page
// with several, and "" is [DefaultBag]. Other bags flashed by the same
// request are kept.
func (s *Session) FlashErrors(bag string, fields validation.Errors) {
	bags := s.ErrorBags()
	bags[cmp.Or(bag, DefaultBag)] = fields

	// Each bag is stored as a list, since the session keeps objects as maps,
	// which would lose the order of the fields.
	stored := make(map[string][]validation.FieldError, len(bags))
	for name, fields := range bags {
		stored[name] = fields
	}
	s.Flash(errorsKey, stored)
}

// Errors returns the errors the previous request flashed for a bag. The bag
// "" is [DefaultBag].
func (s *Session) Errors(bag string) validation.Errors {
	return s.ErrorBags()[cmp.Or(bag, DefaultBag)]
}

// ErrorBags returns every bag of flashed errors, by name.
func (s *Session) ErrorBags() map[string]validation.Errors {
	stored, _ := s.Value[map[string][]validation.FieldError](errorsKey)
	bags := make(map[string]validation.Errors, len(stored))
	for name, fields := range stored {
		bags[name] = fields
	}

	return bags
}

// Token returns the session's CSRF token.
func (s *Session) Token() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.payload.Token
}

// RegenerateToken replaces the session's CSRF token.
func (s *Session) RegenerateToken() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.payload.Token = random(idLength)
}

// Regenerate gives the session a new ID and CSRF token, and keeps its data.
// Call it when a visitor signs in, so an ID an attacker planted stops
// working.
func (s *Session) Regenerate() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.payload.Token = random(idLength)
	s.destroyed = append(s.destroyed, s.id)
	s.id = NewID()
}

// Invalidate removes the session's data and gives it a new ID and CSRF
// token, as when a visitor signs out.
func (s *Session) Invalidate() {
	s.Flush()
	s.Regenerate()
}

// Destroyed returns the IDs this session had before [Session.Regenerate] or
// [Session.Invalidate] replaced them. StartSession removes them from the
// store.
func (s *Session) Destroyed() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.destroyed)
}

// DestroyOtherSessions asks the store to end every other session of the
// user whose ID is userID when this request saves the session, as when the
// user changes their password. Only a store that is a [UserSessions] can
// find a user's sessions.
func (s *Session) DestroyOtherSessions(userID string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.othersOf = userID
}

// OthersDestroyed returns the user ID that [Session.DestroyOtherSessions]
// was given, or "". StartSession reads it.
func (s *Session) OthersDestroyed() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.othersOf
}

// PreviousURL returns the URL of the last page the visitor loaded, or "".
func (s *Session) PreviousURL() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.payload.PreviousURL
}

// SetPreviousURL records the URL of the page the visitor loaded.
func (s *Session) SetPreviousURL(url string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.payload.PreviousURL = url
}

func appendUnique(keys []string, more ...string) []string {
	for _, key := range more {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}

	return keys
}

func without(keys []string, remove ...string) []string {
	return slices.DeleteFunc(keys, func(key string) bool {
		return slices.Contains(remove, key)
	})
}
