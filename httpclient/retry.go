package httpclient

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/internal/scope"
)

// retry is how often a client tries a request, and how long it waits
// between attempts.
type retry struct {
	times int
	waits []time.Duration
}

// wait returns how long to wait after this attempt, from 1: each wait in
// turn, then the last again.
func (r retry) wait(attempt int) time.Duration {
	if len(r.waits) == 0 {
		return 0
	}

	return r.waits[min(attempt, len(r.waits))-1]
}

// RetryAfter returns how long a 429 or 503 response asks clients to wait
// before they try again, from its Retry-After header, whether the header
// gives a number of seconds or an HTTP date. It reads a date against the
// clock of the application that ctx carries, or the system's clock outside
// an application, so a test that moves the time gets the wait it expects.
// It reports false for another status, or for a
// header that's missing or doesn't parse.
//
// A queued job that a rate-limited service turned away may release itself
// for the wait that the service asked for:
//
//	if status, ok := errors.AsType[*httpclient.StatusError](err); ok {
//		if wait, ok := status.Response.RetryAfter(ctx); ok {
//			return queue.Release(wait)
//		}
//	}
func (r *Response) RetryAfter(ctx context.Context) (time.Duration, bool) {
	if r.Status != http.StatusTooManyRequests && r.Status != http.StatusServiceUnavailable {
		return 0, false
	}

	value := strings.TrimSpace(r.Header.Get("Retry-After"))
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		return time.Duration(min(seconds, math.MaxInt64/uint64(time.Second))) * time.Second, true
	}
	date, err := http.ParseTime(value)
	if err != nil {
		return 0, false
	}

	return max(date.Sub(scope.Now(ctx)), 0), true
}
