package task

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestTimeoutOfUnwrapsDeadlineErrors(t *testing.T) {
	timedOut := &TimeoutError{Limit: time.Second}
	limited, cancel := context.WithDeadlineCause(t.Context(), time.Now().Add(-time.Second), timedOut)
	defer cancel()

	wrapped := fmt.Errorf("fetch: %w", limited.Err())
	if got, ok := errors.AsType[*TimeoutError](timeoutOf(limited, wrapped)); !ok || got.Limit != time.Second {
		t.Fatalf("timeoutOf(wrapped) = %v, want *TimeoutError(1s)", timeoutOf(limited, wrapped))
	}
	if got, ok := errors.AsType[*TimeoutError](timeoutOf(limited, limited.Err())); !ok || got.Limit != time.Second {
		t.Fatalf("timeoutOf(bare) = %v, want *TimeoutError(1s)", timeoutOf(limited, limited.Err()))
	}

	other := errors.New("boom")
	if got := timeoutOf(limited, other); !errors.Is(got, other) {
		t.Fatalf("timeoutOf(unrelated) = %v, want %v", got, other)
	}
	if got := timeoutOf(t.Context(), other); !errors.Is(got, other) {
		t.Fatalf("timeoutOf(active, other) = %v, want %v", got, other)
	}
	if got := timeoutOf(t.Context(), nil); got != nil {
		t.Fatalf("timeoutOf(active, nil) = %v, want nil", got)
	}
}
