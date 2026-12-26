package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"go.laravel.com/crypt"
	"go.laravel.com/internal/encrypted"
	"go.laravel.com/internal/hooks"
	"go.laravel.com/internal/scope"
)

const (
	totpPeriod          = 30
	recoveryCodeCount   = 8
	recoveryCodeHalfLen = 5
	recoveryAlphabet    = "abcdefghijkmnpqrstuvwxyz23456789"
	qrMinSize           = 192
)

var base32NoPadding = base32.StdEncoding.WithPadding(base32.NoPadding)

type codeKind uint8

const (
	codeAuthenticator codeKind = iota + 1
	codeRecovery
)

// TwoFactorCredentials holds a user's authenticator secret, last accepted time
// step, and unused recovery codes. Store it in a nullable
// [*crypt.Encrypted] column tagged json:"-":
//
//	TwoFactor *crypt.Encrypted[auth.TwoFactorCredentials] `json:"-"`
//
// TwoFactorCredentials refuses to marshal to JSON and redacts its secret and
// recovery codes when formatted or logged.
type TwoFactorCredentials struct {
	secret        twoFactorSecret
	lastStep      *int64
	recoveryCodes []string
	enabledAt     time.Time

	// payload is the raw ciphertext scanned from the database, used for
	// compare-and-swap updates in ModelUsers.UpdateTwoFactor.
	payload string
}

type storedTwoFactorCredentials struct {
	Secret        []byte    `json:"secret"`
	LastStep      *int64    `json:"last_step,omitempty"`
	RecoveryCodes []string  `json:"recovery_codes"`
	EnabledAt     time.Time `json:"enabled_at"`
}

type pendingTwoFactorSetup struct {
	Account string `json:"account"`
	Secret  []byte `json:"secret"`
}

func init() {
	encrypted.Register(
		func(c TwoFactorCredentials) ([]byte, error) {
			codes := c.recoveryCodes
			if codes == nil {
				codes = []string{}
			}
			return json.Marshal(storedTwoFactorCredentials{
				Secret:        c.secret[:],
				LastStep:      c.lastStep,
				RecoveryCodes: codes,
				EnabledAt:     c.enabledAt,
			})
		},
		func(plaintext []byte, payload string, dst *TwoFactorCredentials) error {
			var raw storedTwoFactorCredentials
			if err := json.Unmarshal(plaintext, &raw); err != nil {
				return err
			}
			if len(raw.Secret) != len(dst.secret) {
				return errors.New("auth: invalid two-factor secret length")
			}
			var secret twoFactorSecret
			copy(secret[:], raw.Secret)
			codes := raw.RecoveryCodes
			if codes == nil {
				codes = []string{}
			}
			*dst = TwoFactorCredentials{
				secret:        secret,
				lastStep:      raw.LastStep,
				recoveryCodes: codes,
				enabledAt:     raw.EnabledAt,
				payload:       payload,
			}

			return nil
		},
	)

	hooks.PendingTwoFactorCode = func(ctx context.Context, payload string) (string, error) {
		encrypter, err := crypt.From(ctx)
		if err != nil {
			return "", err
		}
		setup, err := decryptSetup(encrypter, payload)
		if err != nil {
			return "", err
		}

		return setup.secret.codeAt(scope.Now(ctx)), nil
	}
}

// GenerateTwoFactorCredentials creates confirmed two-factor credentials for
// tests, using ctx's application clock for [TwoFactorCredentials.EnabledAt].
// For real users, start setup with [EnableTwoFactor].
func GenerateTwoFactorCredentials(ctx context.Context) (TwoFactorCredentials, error) {
	secret, err := generateSecret()
	if err != nil {
		return TwoFactorCredentials{}, err
	}

	return newTwoFactorCredentials(ctx, secret, nil)
}

func newTwoFactorCredentials(ctx context.Context, secret twoFactorSecret, lastStep *int64) (TwoFactorCredentials, error) {
	codes, err := generateRecoveryCodes()
	if err != nil {
		return TwoFactorCredentials{}, err
	}

	return TwoFactorCredentials{
		secret:        secret,
		lastStep:      lastStep,
		recoveryCodes: codes,
		enabledAt:     scope.Now(ctx).UTC(),
	}, nil
}

// RecoveryCodes returns the unused recovery codes. An empty slice (never nil)
// means the user has spent all of their recovery codes.
func (c TwoFactorCredentials) RecoveryCodes() []string {
	if len(c.recoveryCodes) == 0 {
		return []string{}
	}

	return slices.Clone(c.recoveryCodes)
}

// EnabledAt returns when the user confirmed two-factor setup.
func (c TwoFactorCredentials) EnabledAt() time.Time {
	return c.enabledAt
}

// CurrentCode returns the six-digit code an authenticator app displays at
// ctx's application time, for use in tests.
func (c TwoFactorCredentials) CurrentCode(ctx context.Context) string {
	return c.secret.codeAt(scope.Now(ctx))
}

// MarshalJSON always returns an error so two-factor secrets and recovery codes
// cannot leak into JSON responses by accident.
func (TwoFactorCredentials) MarshalJSON() ([]byte, error) {
	return nil, errors.New(`auth: TwoFactorCredentials doesn't encode as JSON, so secrets stay on the server; tag the field json:"-"`)
}

// Format redacts the secret and recovery codes for every [fmt] verb.
func (c TwoFactorCredentials) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "TwoFactorCredentials{enabled_at: %s, ...}", c.enabledAt.Format(time.RFC3339))
}

// String redacts the secret and recovery codes.
func (c TwoFactorCredentials) String() string {
	return fmt.Sprintf("TwoFactorCredentials{enabled_at: %s, ...}", c.enabledAt.Format(time.RFC3339))
}

// GoString redacts the secret and recovery codes.
func (c TwoFactorCredentials) GoString() string {
	return c.String()
}

// LogValue redacts the secret and recovery codes for [log/slog].
func (c TwoFactorCredentials) LogValue() slog.Value {
	return slog.GroupValue(slog.Time("enabled_at", c.enabledAt))
}

func (c *TwoFactorCredentials) identity() []byte {
	return c.secret[:]
}

func (c TwoFactorCredentials) clone() TwoFactorCredentials {
	copied := c
	if c.lastStep != nil {
		step := *c.lastStep
		copied.lastStep = &step
	}
	copied.recoveryCodes = slices.Clone(c.recoveryCodes)

	return copied
}

func (c *TwoFactorCredentials) equal(other *TwoFactorCredentials) bool {
	if c == nil || other == nil {
		return c == other
	}
	sameStep := (c.lastStep == nil && other.lastStep == nil) ||
		(c.lastStep != nil && other.lastStep != nil && *c.lastStep == *other.lastStep)

	return c.secret == other.secret &&
		sameStep &&
		slices.Equal(c.recoveryCodes, other.recoveryCodes) &&
		c.enabledAt.Equal(other.enabledAt)
}

func (c *TwoFactorCredentials) regenerate() error {
	codes, err := generateRecoveryCodes()
	if err != nil {
		return err
	}
	c.recoveryCodes = codes

	return nil
}

func (c *TwoFactorCredentials) consume(ctx context.Context, given string) (codeKind, bool) {
	if matched, ok := c.secret.matches(ctx, given); ok {
		if c.lastStep != nil && matched <= *c.lastStep {
			return 0, false
		}
		c.lastStep = &matched

		return codeAuthenticator, true
	}

	if len(given) != recoveryCodeHalfLen*2+1 {
		return 0, false
	}
	lower := strings.ToLower(given)
	found := -1
	for i, candidate := range c.recoveryCodes {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(lower)) == 1 && found == -1 {
			found = i
		}
	}
	if found == -1 {
		return 0, false
	}
	c.recoveryCodes = slices.Delete(c.recoveryCodes, found, found+1)

	return codeRecovery, true
}

// TwoFactorSetup holds the setup key and QR code for a pending authenticator
// that the user has not confirmed yet.
type TwoFactorSetup struct {
	secret  string
	account string
	issuer  string
}

// Secret returns the Base32 key for users who cannot scan the QR code.
func (s TwoFactorSetup) Secret() string {
	return s.secret
}

// OTPAuthURL returns the otpauth URI encoded in the setup QR code.
func (s TwoFactorSetup) OTPAuthURL() string {
	issuer := percentEncodeComponent(s.issuer)
	account := percentEncodeComponent(s.account)

	return fmt.Sprintf("otpauth://totp/%s:%s?secret=%s&issuer=%s", issuer, account, s.secret, issuer)
}

// QRCodeSVG renders the setup QR code as an SVG with a minimum size of 192x192.
func (s TwoFactorSetup) QRCodeSVG() (string, error) {
	qr, err := qrcode.New(s.OTPAuthURL(), qrcode.Medium)
	if err != nil {
		return "", fmt.Errorf("auth: couldn't generate two-factor QR code: %w", err)
	}

	bitmap := qr.Bitmap()
	size := len(bitmap)
	dim := max(qrMinSize, size*4)

	var b strings.Builder
	b.Grow(size * size * 4)
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d" shape-rendering="crispEdges"><rect width="100%%" height="100%%" fill="#ffffff"/><path fill="#000000" d="`, size, size, dim, dim)
	for y, row := range bitmap {
		for x := 0; x < len(row); {
			if !row[x] {
				x++
				continue
			}
			run := 1
			for x+run < len(row) && row[x+run] {
				run++
			}
			b.WriteByte('M')
			b.WriteString(strconv.Itoa(x))
			b.WriteByte(' ')
			b.WriteString(strconv.Itoa(y))
			b.WriteByte('h')
			b.WriteString(strconv.Itoa(run))
			b.WriteString("v1h-")
			b.WriteString(strconv.Itoa(run))
			b.WriteByte('z')
			x += run
		}
	}
	b.WriteString(`"/></svg>`)

	return b.String(), nil
}

// Format redacts the setup secret for every [fmt] verb.
func (TwoFactorSetup) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, "TwoFactorSetup([redacted])")
}

// String redacts the setup secret.
func (TwoFactorSetup) String() string {
	return "TwoFactorSetup([redacted])"
}

// GoString redacts the setup secret.
func (TwoFactorSetup) GoString() string {
	return "TwoFactorSetup([redacted])"
}

// LogValue redacts the setup secret for [log/slog].
func (TwoFactorSetup) LogValue() slog.Value {
	return slog.StringValue("TwoFactorSetup([redacted])")
}

type twoFactorSecret [20]byte

func generateSecret() (twoFactorSecret, error) {
	var s twoFactorSecret
	if _, err := rand.Read(s[:]); err != nil {
		return twoFactorSecret{}, fmt.Errorf("auth: couldn't generate two-factor secret: %w", err)
	}

	return s, nil
}

func (s twoFactorSecret) setupKey() string {
	return base32NoPadding.EncodeToString(s[:])
}

func (s twoFactorSecret) codeAt(t time.Time) string {
	return totpCode(s, totpStep(t))
}

func (s twoFactorSecret) matches(ctx context.Context, given string) (int64, bool) {
	if len(given) != 6 {
		return 0, false
	}
	now := totpStep(scope.Now(ctx))
	var matched int64
	var found bool
	for step := now - 1; step <= now+1; step++ {
		if subtle.ConstantTimeCompare([]byte(totpCode(s, step)), []byte(given)) == 1 {
			matched = step
			found = true
		}
	}

	return matched, found
}

func (s twoFactorSecret) confirm(ctx context.Context, given string) (TwoFactorCredentials, bool, error) {
	step, ok := s.matches(ctx, given)
	if !ok {
		return TwoFactorCredentials{}, false, nil
	}
	creds, err := newTwoFactorCredentials(ctx, s, &step)
	if err != nil {
		return TwoFactorCredentials{}, false, err
	}

	return creds, true, nil
}

func totpStep(t time.Time) int64 {
	sec := t.Unix()
	step := sec / totpPeriod
	if sec < 0 && sec%totpPeriod != 0 {
		step--
	}

	return step
}

func totpCode(secret twoFactorSecret, step int64) string {
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(step))

	mac := hmac.New(sha1.New, secret[:])
	mac.Write(counter[:])
	sum := mac.Sum(nil)

	// RFC 4226 dynamic truncation takes 31 bits starting at the offset in the
	// last nibble.
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff

	return fmt.Sprintf("%06d", value%1_000_000)
}

func generateRecoveryCodes() ([]string, error) {
	codes := make([]string, recoveryCodeCount)
	var raw [recoveryCodeHalfLen * 2]byte
	var buf [recoveryCodeHalfLen*2 + 1]byte
	for i := range codes {
		if _, err := rand.Read(raw[:]); err != nil {
			return nil, fmt.Errorf("auth: couldn't generate recovery codes: %w", err)
		}
		for j := range recoveryCodeHalfLen {
			buf[j] = recoveryAlphabet[raw[j]&31]
			buf[recoveryCodeHalfLen+1+j] = recoveryAlphabet[raw[recoveryCodeHalfLen+j]&31]
		}
		buf[recoveryCodeHalfLen] = '-'
		codes[i] = string(buf[:])
	}

	return codes, nil
}

type decryptedSetup struct {
	account string
	secret  twoFactorSecret
}

func encryptSetup(encrypter *crypt.Encrypter, account string, secret twoFactorSecret) (string, error) {
	return encrypter.Encrypt(pendingTwoFactorSetup{
		Account: account,
		Secret:  secret[:],
	})
}

func decryptSetup(encrypter *crypt.Encrypter, payload string) (decryptedSetup, error) {
	raw, err := encrypter.Decrypt[pendingTwoFactorSetup](payload)
	if err != nil {
		return decryptedSetup{}, err
	}
	if len(raw.Secret) != len(twoFactorSecret{}) {
		return decryptedSetup{}, errors.New("auth: invalid pending two-factor setup")
	}
	var secret twoFactorSecret
	copy(secret[:], raw.Secret)

	return decryptedSetup{account: raw.Account, secret: secret}, nil
}

// percentEncodeComponent percent-encodes every byte except RFC 3986 unreserved
// characters (A-Z, a-z, 0-9, '-', '_', '.', '~') so spaces encode as %20.
func percentEncodeComponent(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := range len(s) {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&0x0f])
	}

	return b.String()
}
