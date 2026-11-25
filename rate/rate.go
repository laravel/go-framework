// Package rate limits how often something may happen, such as how many
// messages a user may send a minute or how many times someone may guess a
// password.
//
// [Attempt] counts an attempt for a key and reports whether it was within a
// [Limit]. [Check], [Hit], and [Clear] split that into steps, for counting
// only some attempts. Counts live in a cache, so every server that shares
// the cache's store shares them. Each function counts in the cache of the
// application that its context carries:
//
//	if _, err := rate.Attempt(r, "messages:"+userID, rate.PerMinute(5)); err != nil {
//		return web.Fail(err)
//	}
//
// A limit allows its attempts all at once, then gives them back one at a
// time: a limit of 60 a minute allows a burst of 60, then one more each
// second. Over time a key averages the limit, but within one span it may use
// the burst and the attempts it gets back meanwhile. A key that uses up
// PerHour(1) gets its next attempt exactly an hour later. An attempt over
// the limit doesn't count, so retrying doesn't make the wait longer.
//
// A key has one count for each span it's limited over. When its limit
// changes, such as when a team's plan changes, the share of the limit it
// used carries over, so a key that used half of 4 a minute has used half of
// 2 a minute.
//
// To limit the requests to a route, use the middleware.Throttle middleware.
package rate

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/cache"
	"go.laravel.com/internal/scope"
	"go.laravel.com/validation"
	"go.laravel.com/web"
)

// A Limit is a number of attempts within a span of time.
type Limit struct {
	max  int
	span time.Duration
}

// PerSecond allows max attempts a second.
func PerSecond(max int) Limit { return Per(max, time.Second) }

// PerMinute allows max attempts a minute.
func PerMinute(max int) Limit { return Per(max, time.Minute) }

// PerHour allows max attempts an hour.
func PerHour(max int) Limit { return Per(max, time.Hour) }

// PerDay allows max attempts a day.
func PerDay(max int) Limit { return Per(max, 24*time.Hour) }

// Per allows max attempts within span, such as Per(100, 5*time.Minute). It
// panics when max is less than one or span is shorter than a millisecond.
func Per(max int, span time.Duration) Limit {
	if max < 1 {
		panic(fmt.Sprintf("rate: a limit must allow at least one attempt, but it was given %d", max))
	}
	if span < time.Millisecond {
		panic(fmt.Sprintf("rate: a limit's span must be at least a millisecond, but it was given %s", span))
	}

	return Limit{max: max, span: span.Truncate(time.Millisecond)}
}

// String returns the limit as max/span, such as 60/1m0s.
func (l Limit) String() string {
	return strconv.Itoa(l.max) + "/" + l.span.String()
}

// interval is how long the limit takes to give one attempt back.
func (l Limit) interval() time.Duration {
	return max(l.span/time.Duration(l.max), 1)
}

// A Quota is what's left of a limit after an attempt.
type Quota struct {
	// Limit is the number of attempts the limit allows.
	Limit int
	// Remaining is how many more attempts are allowed right now.
	Remaining int
}

// TooManyAttemptsError is the error of an attempt over its limit. It responds
// with a 429, with a Retry-After header that says how many seconds the
// client must wait.
type TooManyAttemptsError struct {
	// Limit is the number of attempts the limit allows.
	Limit int
	// RetryAfter is how long until the next attempt is allowed.
	RetryAfter time.Duration

	// refused is when the limit refused the attempt, on the application's
	// clock, or zero for time.Now.
	refused time.Time
}

func (e *TooManyAttemptsError) Error() string {
	return "Too Many Attempts."
}

// StatusCode returns 429.
func (e *TooManyAttemptsError) StatusCode() int { return http.StatusTooManyRequests }

// On returns the error as a validation error on a form's field, so a form
// that's over its limit sends the visitor back with their input instead of
// to a 429 page. :seconds in message becomes the wait in whole seconds,
// rounded up:
//
//	_, err := rate.Attempt(r, key, rate.PerMinute(3))
//	if tooMany, ok := errors.AsType[*rate.TooManyAttemptsError](err); ok {
//		return web.Fail(tooMany.On("body", "You're commenting too often. Try again in :seconds seconds."))
//	}
func (e *TooManyAttemptsError) On(field, message string) *web.InputError {
	message = strings.ReplaceAll(message, ":seconds", strconv.FormatInt(e.seconds(), 10))

	return &web.InputError{Fields: validation.Errors{{Field: field, Messages: []string{message}}}}
}

// seconds returns the wait in whole seconds, rounded up and at least 1.
func (e *TooManyAttemptsError) seconds() int64 {
	return int64(max((e.RetryAfter+time.Second-1)/time.Second, 1))
}

// Header returns the response's rate limit headers: Retry-After, in whole
// seconds and at least 1, and X-RateLimit-Limit, X-RateLimit-Remaining, and
// X-RateLimit-Reset, the Unix time when the next attempt is allowed.
func (e *TooManyAttemptsError) Header() http.Header {
	seconds := e.seconds()
	refused := e.refused
	if refused.IsZero() {
		refused = time.Now()
	}
	reset := refused.Unix() + seconds

	return http.Header{
		"Retry-After":           {strconv.FormatInt(seconds, 10)},
		"X-Ratelimit-Limit":     {strconv.Itoa(e.Limit)},
		"X-Ratelimit-Remaining": {"0"},
		"X-Ratelimit-Reset":     {strconv.FormatInt(reset, 10)},
	}
}

// Attempt counts an attempt for key when it's within limit. It returns the
// quota that's left, or a [*TooManyAttemptsError] when the attempt is over the
// limit. Pass that to web.Fail, and the client gets a 429.
//
// With more limits, the attempt must be within every one, such as
// PerMinute(10) and PerDay(100), and it counts against all of them or none.
// The quota is the one with the fewest attempts left, and the refusal is the
// one with the longest wait. Give each limit of one key its own span.
func Attempt(ctx context.Context, key string, limit Limit, more ...Limit) (Quota, error) {
	return count(ctx, cacheOf(ctx, "rate.Attempt"), key, append([]Limit{limit}, more...), ifAllowed)
}

// Check reports whether an attempt for key would be within limit, without
// counting one. Count it afterward with [Hit].
func Check(ctx context.Context, key string, limit Limit) (Quota, error) {
	return count(ctx, cacheOf(ctx, "rate.Check"), key, []Limit{limit}, never)
}

// Hit counts an attempt for key, even when it's over limit.
func Hit(ctx context.Context, key string, limit Limit) error {
	_, err := count(ctx, cacheOf(ctx, "rate.Hit"), key, []Limit{limit}, always)
	if _, over := err.(*TooManyAttemptsError); over {
		return nil
	}

	return err
}

// Clear forgets key's attempts, such as after a successful login.
func Clear(ctx context.Context, key string) error {
	return cacheOf(ctx, "rate.Clear").Forget(ctx, cacheKey(key))
}

// application is what package rate reads from the application that a
// context carries.
type application interface {
	Cache() *cache.Cache
}

// cacheOf returns the cache of the application that ctx carries. function
// names the exported function that needed it, for the panic.
func cacheOf(ctx context.Context, function string) *cache.Cache {
	return scope.Get[application](ctx, function).Cache()
}

// tries is how many times a count is tried when other attempts keep
// changing it at the same moment.
const tries = 100

type take int

const (
	ifAllowed take = iota
	never
	always
)

// cacheKey is where the cache keeps a key's buckets. The limits aren't part
// of it, so a key keeps its count when its limit changes.
func cacheKey(key string) string {
	hash := sha256.Sum256([]byte(key))

	return "rate_limit:" + hex.EncodeToString(hash[:16])
}

// A bucket is a key's count over one span. Full is the time at which the
// bucket is full again, in Unix nanoseconds: each attempt moves it a
// limit's interval later, and an attempt is allowed while that time is at
// most a span away. A key keeps a bucket for each span it's limited over,
// in order of span, so one compare and swap counts an attempt against all
// of them.
type bucket struct {
	Span int64 `json:"span"`
	Full int64 `json:"full"`
}

// count takes an attempt for key from a bucket for each of the limits, as
// take says, and returns the quota that's left or the refusal.
func count(ctx context.Context, c *cache.Cache, key string, limits []Limit, take take) (Quota, error) {
	key = cacheKey(key)
	for lost := range tries {
		now := scope.Now(ctx).UnixNano()
		stored, found, err := c.Get[[]bucket](ctx, key)
		if err != nil {
			return Quota{}, err
		}

		buckets, quota, refused := tally(stored, limits, now, take != never)
		if take == always || take == ifAllowed && refused == nil {
			var old any
			if found {
				old = stored
			}
			swapped, err := c.CompareAndSwap(ctx, key, old, buckets, lifetime(buckets, now))
			if err != nil {
				return Quota{}, err
			}
			if !swapped {
				if err := backOff(ctx, lost); err != nil {
					return Quota{}, err
				}
				continue
			}
		}

		if refused != nil {
			return Quota{}, refused
		}
		return quota, nil
	}

	return Quota{}, fmt.Errorf("rate: the count %s kept changing while it was counted", key)
}

// tally returns a copy of the stored buckets, with one for each of the
// limits, and the attempt counted in each when take is true. It also returns
// the quota with the fewest attempts left, and the refusal with the longest
// wait, or nil when every limit allows the attempt.
func tally(stored []bucket, limits []Limit, now int64, take bool) ([]bucket, Quota, *TooManyAttemptsError) {
	// A bucket that's full again is the same as none.
	buckets := slices.DeleteFunc(slices.Clone(stored), func(b bucket) bool { return b.Full <= now })
	var fewest Quota
	var refused *TooManyAttemptsError
	for i, limit := range limits {
		span := limit.span.Milliseconds()
		at, ok := slices.BinarySearchFunc(buckets, span, func(b bucket, span int64) int { return cmp.Compare(b.Span, span) })
		if !ok {
			buckets = slices.Insert(buckets, at, bucket{Span: span, Full: now})
		}

		full, wait := limit.decide(buckets[at].Full, now)
		if wait > 0 && (refused == nil || wait > refused.RetryAfter) {
			refused = &TooManyAttemptsError{Limit: limit.max, RetryAfter: wait, refused: time.Unix(0, now)}
		}
		if take {
			buckets[at].Full = full
		}
		if quota := limit.quota(buckets[at].Full, now); i == 0 || quota.Remaining < fewest.Remaining {
			fewest = quota
		}
	}

	return buckets, fewest, refused
}

// decide returns when a bucket that's full again at stored is full again
// after one more attempt, and how long the attempt must wait, which is
// zero when it's allowed.
func (l Limit) decide(stored, now int64) (full int64, wait time.Duration) {
	full = max(stored, now) + int64(l.interval())
	latest := now + int64(l.span)
	if full <= latest {
		return full, 0
	}

	return full, time.Duration(full - latest)
}

// quota returns the attempts left in a bucket that's full again at full.
func (l Limit) quota(full, now int64) Quota {
	used := max(full-now, 0)
	left := (int64(l.span) - used) / int64(l.interval())

	return Quota{Limit: l.max, Remaining: int(min(max(left, 0), int64(l.max)))}
}

// lifetime keeps a key's buckets in the cache until the last of them is
// full again, when no buckets mean the same.
func lifetime(buckets []bucket, now int64) time.Duration {
	latest := slices.MaxFunc(buckets, func(a, b bucket) int { return cmp.Compare(a.Full, b.Full) })

	return max(time.Duration(latest.Full-now), time.Millisecond)
}

// backOff waits a random time that grows with each lost race, so attempts
// that collide spread out.
func backOff(ctx context.Context, lost int) error {
	longest := time.Duration(1<<min(lost, 6)) * time.Millisecond
	timer := time.NewTimer(rand.N(longest))
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
