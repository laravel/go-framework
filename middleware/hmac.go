package middleware

import (
	"bytes"
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/web"
)

const (
	defaultSignatureHeader    = "X-Signature-256"
	defaultTimestampTolerance = 5 * time.Minute
)

// SignatureEncoding selects how an incoming HMAC digest is encoded.
type SignatureEncoding uint8

const (
	// HexSignature decodes lowercase or uppercase hexadecimal digests.
	HexSignature SignatureEncoding = iota
	// Base64Signature decodes standard base64 digests.
	Base64Signature
)

// VerifyHMAC verifies incoming webhook requests using HMAC-SHA256 and
// restores r.Body so downstream handlers can still read or validate the raw
// request payload.
type VerifyHMAC struct {
	// Secret is the shared signing secret. Use Secrets when rotating keys.
	Secret string
	// Secrets lists valid signing secrets checked in addition to Secret.
	Secrets []string
	// SecretsFunc dynamically resolves signing secrets for r, such as from
	// application services or a tenant record.
	SecretsFunc func(r *web.Request) ([]string, error)
	// Header names the request header carrying the signature digest. Defaults
	// to "X-Signature-256".
	Header string
	// Prefix is stripped from the signature header before decoding, such as
	// "sha256=" for GitHub or "v0=" for Slack.
	Prefix string
	// Encoding sets how the digest is decoded. Defaults to HexSignature.
	Encoding SignatureEncoding
	// TimestampHeader names an optional header carrying the request timestamp
	// for replay protection (Unix seconds or RFC3339).
	TimestampHeader string
	// Tolerance sets the allowed clock skew when validating timestamps.
	// Defaults to 5 minutes when TimestampHeader is set or Extract returns a
	// timestamp.
	Tolerance time.Duration
	// Message builds the signed payload bytes from r and the raw request body.
	// When nil, the raw body bytes are signed directly.
	Message func(r *web.Request, body []byte) ([]byte, error)
	// Extract parses signature candidate(s) and an optional timestamp from r
	// when a provider packs them into a single header (such as Stripe).
	Extract func(r *web.Request) (signatures []string, timestamp time.Time, err error)
}

// Handle validates the HMAC-SHA256 signature and optional timestamp before
// forwarding r to next.
func (m VerifyHMAC) Handle(r *web.Request, next web.Next) *web.Response {
	if m.Tolerance < 0 {
		return web.Fail(errors.New("middleware: VerifyHMAC tolerance cannot be negative"))
	}

	secrets, err := m.signingSecrets(r)
	if err != nil {
		return web.Fail(err)
	}
	if len(secrets) == 0 {
		return web.Fail(errors.New("middleware: VerifyHMAC requires a signing secret"))
	}

	candidates, ts, err := m.extract(r)
	if err != nil {
		return web.Fail(err)
	}
	if !ts.IsZero() {
		tolerance := cmp.Or(m.Tolerance, defaultTimestampTolerance)
		now := date.Now(r)
		if now.Sub(ts) > tolerance || ts.Sub(now) > tolerance {
			return web.Fail(&web.Error{Status: http.StatusForbidden, Message: "Invalid signature."})
		}
	}

	digests, ok := m.decodeAll(candidates)
	if !ok {
		return web.Fail(&web.Error{Status: http.StatusForbidden, Message: "Invalid signature."})
	}

	raw, err := readAndRestoreBody(r)
	if err != nil {
		return web.Fail(err)
	}

	payload := raw
	if m.Message != nil {
		payload, err = m.Message(r, raw)
		if err != nil {
			return web.Fail(err)
		}
	}

	if !matchesAny(secrets, digests, payload) {
		return web.Fail(&web.Error{Status: http.StatusForbidden, Message: "Invalid signature."})
	}

	return next(r)
}

func (m VerifyHMAC) signingSecrets(r *web.Request) ([]string, error) {
	secrets := make([]string, 0, 1+len(m.Secrets))
	if m.Secret != "" {
		secrets = append(secrets, m.Secret)
	}
	for _, s := range m.Secrets {
		if s != "" {
			secrets = append(secrets, s)
		}
	}
	if m.SecretsFunc != nil {
		dynamic, err := m.SecretsFunc(r)
		if err != nil {
			return nil, err
		}
		for _, s := range dynamic {
			if s != "" {
				secrets = append(secrets, s)
			}
		}
	}

	return secrets, nil
}

func (m VerifyHMAC) extract(r *web.Request) ([]string, time.Time, error) {
	if m.Extract != nil {
		sigs, ts, err := m.Extract(r)
		if err != nil {
			return nil, time.Time{}, err
		}
		if len(sigs) == 0 {
			return nil, time.Time{}, &web.Error{Status: http.StatusForbidden, Message: "Invalid signature."}
		}
		if m.Tolerance > 0 && ts.IsZero() {
			return nil, time.Time{}, &web.Error{Status: http.StatusForbidden, Message: "Invalid signature."}
		}

		return sigs, ts, nil
	}

	sig := strings.TrimSpace(r.Header.Get(cmp.Or(m.Header, defaultSignatureHeader)))
	if sig == "" {
		return nil, time.Time{}, &web.Error{Status: http.StatusForbidden, Message: "Invalid signature."}
	}

	var ts time.Time
	if m.TimestampHeader != "" {
		rawTS := strings.TrimSpace(r.Header.Get(m.TimestampHeader))
		parsed, ok := parseTimestamp(rawTS)
		if !ok {
			return nil, time.Time{}, &web.Error{Status: http.StatusForbidden, Message: "Invalid signature."}
		}
		ts = parsed
	}

	return []string{sig}, ts, nil
}

func (m VerifyHMAC) decodeAll(candidates []string) ([][]byte, bool) {
	digests := make([][]byte, 0, len(candidates))
	for _, candidate := range candidates {
		value := strings.TrimSpace(candidate)
		if m.Prefix != "" {
			var ok bool
			value, ok = strings.CutPrefix(value, m.Prefix)
			if !ok {
				continue
			}
		}

		var decoded []byte
		var err error
		switch m.Encoding {
		case Base64Signature:
			decoded, err = base64.StdEncoding.DecodeString(value)
		default:
			decoded, err = hex.DecodeString(value)
		}
		if err != nil || len(decoded) != sha256.Size {
			continue
		}
		digests = append(digests, decoded)
	}

	return digests, len(digests) > 0
}

func parseTimestamp(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, false
	}
	if sec, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return time.Unix(sec, 0).UTC(), true
	}
	if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return ts.UTC(), true
	}

	return time.Time{}, false
}

func readAndRestoreBody(r *web.Request) ([]byte, error) {
	if r.Body == nil || r.Body == http.NoBody {
		return nil, nil
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))

	return raw, nil
}

func matchesAny(secrets []string, digests [][]byte, payload []byte) bool {
	matched := false
	for _, secret := range secrets {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(payload)
		expected := mac.Sum(nil)

		for _, sent := range digests {
			if hmac.Equal(sent, expected) {
				matched = true
			}
		}
	}

	return matched
}
