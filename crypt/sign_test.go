package crypt_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/crypt"
	"go.laravel.com/laraveltest"
)

// hmacHex signs message with key the way Laravel's keyed signatures do: the
// raw configured key, before any "base64:" decoding.
func hmacHex(key, message string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(message))

	return hex.EncodeToString(mac.Sum(nil))
}

func TestSignUsesTheCurrentKeyOnly(t *testing.T) {
	current := key(crypt.AES256CBC, "\x07")
	previous := key(crypt.AES256CBC, "\x08")

	e, err := crypt.New(current, crypt.AES256CBC, previous)
	if err != nil {
		t.Fatal(err)
	}

	sig := e.Sign("payload")
	if want := hmacHex(current, "payload"); sig != want {
		t.Errorf("Sign = %q, want %q", sig, want)
	}
	if sig == hmacHex(previous, "payload") {
		t.Error("Sign signed with a previous key")
	}
}

func TestVerifyAcceptsCurrentAndPreviousKeys(t *testing.T) {
	current := key(crypt.AES256CBC, "\x07")
	previous := key(crypt.AES256CBC, "\x08")

	e, err := crypt.New(current, crypt.AES256CBC, previous)
	if err != nil {
		t.Fatal(err)
	}

	for name, sig := range map[string]string{
		"current":  e.Sign("payload"),
		"previous": hmacHex(previous, "payload"),
	} {
		if !e.Verify("payload", sig) {
			t.Errorf("Verify rejected a signature from the %s key", name)
		}
	}
}

func TestVerifyRejectsInvalidSignatures(t *testing.T) {
	e, err := crypt.New(key(crypt.AES256CBC, "\x07"), crypt.AES256CBC)
	if err != nil {
		t.Fatal(err)
	}

	valid := e.Sign("payload")
	tests := []struct {
		name    string
		message string
		sig     string
	}{
		{"changed message", "other", valid},
		{"unknown key", "payload", hmacHex(key(crypt.AES256CBC, "\x09"), "payload")},
		{"malformed hex", "payload", "not hex"},
		{"empty signature", "payload", ""},
		{"truncated signature", "payload", valid[:len(valid)-2]},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if e.Verify(tt.message, tt.sig) {
				t.Errorf("Verify accepted %q for %q", tt.sig, tt.message)
			}
		})
	}
}

func TestSigningAndVerifyingThroughTheApplication(t *testing.T) {
	cfg := laraveltest.Config()
	current := cfg.App.Key
	previous := key(cfg.App.Cipher, "\x08")
	cfg.App.PreviousKeys = []string{previous}

	app := laraveltest.New(t, laravel.Options{Config: cfg})
	ctx := app.Context()

	sig, err := crypt.Sign(ctx, "payload")
	if err != nil {
		t.Fatal(err)
	}
	if want := hmacHex(current, "payload"); sig != want {
		t.Errorf("crypt.Sign = %q, want %q", sig, want)
	}

	if ok, err := crypt.Verify(ctx, "payload", sig); err != nil || !ok {
		t.Errorf("crypt.Verify with the current key = %v, %v", ok, err)
	}
	if ok, err := crypt.Verify(ctx, "payload", hmacHex(previous, "payload")); err != nil || !ok {
		t.Errorf("crypt.Verify with a previous key = %v, %v", ok, err)
	}
	if ok, err := crypt.Verify(ctx, "other", sig); err != nil || ok {
		t.Errorf("crypt.Verify of a changed message = %v, %v", ok, err)
	}
}

func TestSigningAndVerifyingWithoutAKey(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.App.Key = ""
	cfg.App.PreviousKeys = nil

	app := laraveltest.New(t, laravel.Options{Config: cfg})
	ctx := app.Context()

	if _, err := crypt.Sign(ctx, "payload"); !errors.Is(err, crypt.ErrMissingKey) {
		t.Errorf("crypt.Sign without APP_KEY: err = %v, want %v", err, crypt.ErrMissingKey)
	}
	if ok, err := crypt.Verify(ctx, "payload", "00"); !errors.Is(err, crypt.ErrMissingKey) || ok {
		t.Errorf("crypt.Verify without APP_KEY = %v, %v, want %v", ok, err, crypt.ErrMissingKey)
	}
}
