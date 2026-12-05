package web_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"go.laravel.com/web"
)

// recorded is an error that records where it happened, as a *db.QueryError
// does.
type recorded struct {
	pcs  []uintptr
	line int
}

func (e *recorded) Error() string         { return "connection refused" }
func (e *recorded) StackTrace() []uintptr { return e.pcs }

func chargeCard() error {
	pcs := make([]uintptr, 32)
	_, _, line, _ := runtime.Caller(0)
	pcs = pcs[:runtime.Callers(1, pcs)]

	return &recorded{pcs: pcs, line: line + 1}
}

func TestAReportedErrorIsLocatedWhereItHappened(t *testing.T) {
	var origin int
	k, logs := kernel(func(r *web.Request) *web.Response {
		err := chargeCard()
		origin = err.(*recorded).line

		return web.Fail(fmt.Errorf("charging order 7: %w", err))
	})
	k.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/orders", nil))

	want := "location=" + strings.TrimSuffix(fileOf(t), "") + ":" + strconv.Itoa(origin)
	if !strings.Contains(logs.String(), want) {
		t.Errorf("logs = %s, want %s", logs, want)
	}
}

func TestStackOfFindsTheInnermostRecordedStack(t *testing.T) {
	inner := &recorded{pcs: []uintptr{1}}
	outer := &recorded{pcs: []uintptr{2}}
	wrapped := fmt.Errorf("outer: %w", errors.Join(&wrapping{outer, inner}))

	if got := web.StackOf(wrapped); len(got) != 1 || got[0] != 1 {
		t.Errorf("StackOf = %v, want the innermost error's stack", got)
	}
	if got := web.StackOf(errors.New("plain")); got != nil {
		t.Errorf("StackOf(plain) = %v, want nil", got)
	}
}

type wrapping struct {
	*recorded
	inner error
}

func (w *wrapping) Unwrap() error { return w.inner }

func fileOf(t *testing.T) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)

	return file
}
