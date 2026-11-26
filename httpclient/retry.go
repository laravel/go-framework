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

// RetryAfter parses the Retry-After header from a 429 or 503 response and
// returns how long the server asks clients to wait before retrying. It supports
// both integer seconds and HTTP-date values, measuring HTTP dates against the
// application clock in ctx (or the system clock outside an application) so
// time-travel tests observe the expected delay.
//
// RetryAfter returns 0, false for other status codes or when the header is
// absent or unparseable. Queued jobs can use it to release themselves after a
// rate limit:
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
