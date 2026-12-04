// Package maintenance reads and writes the file that puts an application
// down for maintenance, storage/framework/down, and signs the cookie that
// lets a visitor with the secret through. Both use Laravel Classic's
// formats, so either framework's down command can take the other's
// application down.
package maintenance

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// mu coordinates reads with writes and removals so concurrent updates on
// Windows do not collide on the down file with access-denied or sharing errors.
var mu sync.RWMutex

// CookieName is the name of the cookie that bypasses maintenance mode.
const CookieName = "laravel_maintenance"

// BypassLifetime is how long the bypass cookie lets its visitor through.
const BypassLifetime = 12 * time.Hour

// A Mode is what the down command was told, as the down file holds it.
type Mode struct {
	// Except are the paths that keep answering, such as webhooks/*.
	Except []string `json:"except"`
	// Redirect is the path every other request is sent to.
	Redirect string `json:"redirect,omitzero"`
	// Retry is the Retry-After header's value, in seconds.
	Retry int `json:"retry,omitzero"`
	// Refresh is the Refresh header's value, in seconds.
	Refresh int `json:"refresh,omitzero"`
	// Secret is the path that sets the bypass cookie.
	Secret string `json:"secret,omitzero"`
	// Status is the response's status. Zero means 503.
	Status int `json:"status,omitzero"`
	// Template is prerendered HTML answered in place of the error page.
	Template string `json:"template,omitzero"`
}

// Path returns the down file's path in the storage directory.
func Path(storage string) string {
	return filepath.Join(storage, "framework", "down")
}

// Read returns the mode in the down file at path, or nil when there is no
// file. A file that doesn't parse is still down, with the defaults.
func Read(path string) (*Mode, error) {
	data, err := readFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return &Mode{}, err
	}

	mode := &Mode{}
	if err := json.Unmarshal(data, mode); err != nil {
		return &Mode{}, err
	}

	return mode, nil
}

func readFile(path string) ([]byte, error) {
	var data []byte
	err := retry(func() error {
		mu.RLock()
		defer mu.RUnlock()

		var err error
		data, err = os.ReadFile(path)
		return err
	})

	return data, err
}

func writeLock(op func() error) error {
	return retry(func() error {
		mu.Lock()
		defer mu.Unlock()

		return op()
	})
}

// bypass is the bypass cookie's payload, as Laravel Classic signs it.
type bypass struct {
	ExpiresAt int64  `json:"expires_at"`
	MAC       string `json:"mac"`
}

// Write puts mode in the down file at path, creating its directory.
func Write(path string, mode Mode) error {
	if mode.Except == nil {
		mode.Except = []string{}
	}
	data, err := json.Marshal(mode)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}

	// The file appears whole, so a request never reads half of it.
	temporary := path + "." + rand.Text()
	file, err := os.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer os.Remove(temporary)
	_, err = file.Write(data)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}

	return writeLock(func() error {
		return os.Rename(temporary, path)
	})
}

// Remove deletes the down file at path.
func Remove(path string) error {
	return writeLock(func() error {
		return os.Remove(path)
	})
}

// BypassCookie returns the cookie that lets its visitor through until
// expires, signed with secret.
func BypassCookie(secret string, expires time.Time) *http.Cookie {
	payload, _ := json.Marshal(bypass{expires.Unix(), mac(secret, expires.Unix())})

	return &http.Cookie{
		Name:     CookieName,
		Value:    base64.StdEncoding.EncodeToString(payload),
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
}

// ValidBypass reports whether value is a bypass cookie signed with secret
// that hasn't expired at now.
func ValidBypass(value, secret string, now time.Time) bool {
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return false
	}
	var payload bypass
	if json.Unmarshal(decoded, &payload) != nil {
		return false
	}

	signed := hmac.Equal([]byte(mac(secret, payload.ExpiresAt)), []byte(payload.MAC))

	return signed && payload.ExpiresAt >= now.Unix()
}

func mac(secret string, expires int64) string {
	hash := hmac.New(sha256.New, []byte(secret))
	hash.Write([]byte(strconv.FormatInt(expires, 10)))

	return hex.EncodeToString(hash.Sum(nil))
}
