package middleware

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"go.laravel.com/cache"
	"go.laravel.com/web"
)

const (
	defaultIdempotentHeader   = "Idempotency-Key"
	defaultIdempotentPrefix   = "idempotent:"
	defaultIdempotentTTL      = 24 * time.Hour
	defaultIdempotentLockTTL  = 30 * time.Second
	defaultMaxCachedBodyBytes = 64 << 10
	maxIdempotencyKeyLength   = 512
)

// Idempotent deduplicates incoming requests by a delivery or idempotency key
// header, using an atomic cache lock to serialize concurrent deliveries and
// caching successful responses so safe retries do not repeat side effects.
type Idempotent struct {
	// Header names the request header carrying the delivery or idempotency
	// key. Defaults to "Idempotency-Key".
	Header string
	// Prefix is prepended to cache and lock keys. Defaults to "idempotent:".
	Prefix string
	// Store selects a named cache store via cache.Use(Store). When empty, the
	// application's default cache store is used.
	Store string
	// TTL sets how long completed responses are remembered. Defaults to 24h.
	TTL time.Duration
	// LockTTL sets the maximum lifetime of the in-flight execution lock.
	// Defaults to 30s.
	LockTTL time.Duration
	// LockWait sets how long concurrent requests wait for an in-flight lock.
	// When zero, concurrent requests fail immediately with 409 Conflict.
	LockWait time.Duration
	// Scope isolates keys across routes or providers (for example "github").
	// When empty, the request method and path are used.
	Scope string
	// AllowMissing passes requests through without deduplication when Header
	// is absent instead of returning 400 Bad Request.
	AllowMissing bool
	// FailOpen lets requests proceed if the cache store returns an error
	// instead of returning 503 Service Unavailable.
	FailOpen bool
	// MaxBodyBytes caps the response body bytes stored in cache (default 64
	// KiB; negative stores status only).
	MaxBodyBytes int
	// ShouldCache decides whether res marks the key as completed. When nil,
	// 2xx responses are cached and failures remain retryable.
	ShouldCache func(res *web.Response) bool
}

type cachedResponse struct {
	Status      int    `json:"status"`
	ContentType string `json:"content_type,omitzero"`
	Body        []byte `json:"body,omitzero"`
}

// Handle coordinates concurrent requests with an atomic lock and replays
// cached successful responses for duplicate deliveries.
func (m Idempotent) Handle(r *web.Request, next web.Next) *web.Response {
	rawKey := strings.TrimSpace(r.Header.Get(cmp.Or(m.Header, defaultIdempotentHeader)))
	if rawKey == "" {
		if m.AllowMissing {
			return next(r)
		}

		return web.Fail(&web.Error{Status: http.StatusBadRequest, Message: "Missing idempotency key."})
	}
	if len(rawKey) > maxIdempotencyKeyLength {
		return web.Fail(&web.Error{Status: http.StatusBadRequest, Message: "Idempotency key is too long."})
	}

	store := cache.From(r)
	if m.Store != "" {
		store = cache.Use(m.Store).Resolve(r)
	}

	doneKey, lockKey := m.keys(r, rawKey)

	if entry, ok, err := store.Get[cachedResponse](r, doneKey); err != nil {
		return m.onCacheError(r, next, err)
	} else if ok {
		return replayResponse(entry)
	}

	lock := store.Lock(lockKey, cmp.Or(m.LockTTL, defaultIdempotentLockTTL))
	if res := m.acquire(r, next, lock); res != nil {
		return res
	}
	defer func() { _, _ = lock.Release(r) }()

	// Re-check inside the lock in case an earlier delivery finished while waiting.
	if entry, ok, err := store.Get[cachedResponse](r, doneKey); err != nil {
		return m.onCacheError(r, next, err)
	} else if ok {
		return replayResponse(entry)
	}

	res := next(r)
	if !m.shouldCache(res) {
		return res
	}

	entry := m.buildEntry(res)
	if err := store.Put(r, doneKey, entry, cmp.Or(m.TTL, defaultIdempotentTTL)); err != nil {
		// Side effects already ran in next(r), so return res rather than 503
		// to avoid forcing the sender to retry an already-committed event.
		slog.WarnContext(r, "middleware: failed to persist idempotency response", "error", err)
	}

	return res
}

func (m Idempotent) keys(r *web.Request, rawKey string) (doneKey, lockKey string) {
	scopeName := m.Scope
	if scopeName == "" {
		scopeName = r.Method + ":" + r.URL.Path
	}
	sum := sha256.Sum256([]byte(scopeName + "\x00" + rawKey))
	base := cmp.Or(m.Prefix, defaultIdempotentPrefix) + hex.EncodeToString(sum[:])

	return base + ":done", base + ":lock"
}

func (m Idempotent) acquire(r *web.Request, next web.Next, lock *cache.AtomicLock) *web.Response {
	if m.LockWait > 0 {
		err := lock.Block(r, m.LockWait)
		if err == nil {
			return nil
		}
		if errors.As(err, new(*cache.LockTimeoutError)) {
			return web.Fail(err)
		}

		return m.onCacheError(r, next, err)
	}

	acquired, err := lock.Acquire(r)
	if err != nil {
		return m.onCacheError(r, next, err)
	}
	if !acquired {
		return web.Fail(&web.Error{Status: http.StatusConflict, Message: "Request is already in progress."})
	}

	return nil
}

func (m Idempotent) onCacheError(r *web.Request, next web.Next, err error) *web.Response {
	if r.Context().Err() != nil {
		return web.Fail(err)
	}
	if m.FailOpen {
		slog.WarnContext(r, "middleware: cache unavailable, proceeding without idempotency", "error", err)

		return next(r)
	}

	return web.Fail(&web.Error{Status: http.StatusServiceUnavailable, Message: "Service Unavailable.", Err: err})
}

func (m Idempotent) shouldCache(res *web.Response) bool {
	if m.ShouldCache != nil {
		return m.ShouldCache(res)
	}
	status := cmp.Or(res.Status, http.StatusOK)

	return status >= http.StatusOK && status < http.StatusMultipleChoices
}

func (m Idempotent) buildEntry(res *web.Response) cachedResponse {
	status := cmp.Or(res.Status, http.StatusOK)
	entry := cachedResponse{Status: status}

	isStreamed := res.Header.Get("X-Accel-Buffering") == "no" && len(res.Body) == 0 && status != http.StatusNoContent
	if isStreamed {
		return entry
	}

	maxBody := m.MaxBodyBytes
	if maxBody == 0 {
		maxBody = defaultMaxCachedBodyBytes
	}
	if maxBody > 0 && len(res.Body) <= maxBody {
		entry.ContentType = res.Header.Get("Content-Type")
		entry.Body = bytes.Clone(res.Body)
	}

	return entry
}

func replayResponse(entry cachedResponse) *web.Response {
	res := &web.Response{
		Status: cmp.Or(entry.Status, http.StatusOK),
		Header: http.Header{},
		Body:   bytes.Clone(entry.Body),
	}
	if entry.ContentType != "" {
		res.Header.Set("Content-Type", entry.ContentType)
	}
	res.Header.Set("X-Idempotent-Replay", "true")

	return res
}
