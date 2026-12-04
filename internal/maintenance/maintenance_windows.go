//go:build windows

package maintenance

import (
	"errors"
	"syscall"
	"time"
)

const errSharingViolation syscall.Errno = 32

// retry retries transient Windows access-denied and sharing-violation errors
// briefly when concurrent writers, readers, or external tools contend on the
// down file without delete sharing.
func retry(op func() error) error {
	err := op()
	if !isRetryable(err) {
		return err
	}

	deadline := time.Now().Add(500 * time.Millisecond)
	for delay := time.Millisecond; time.Now().Before(deadline); delay = min(delay*2, 25*time.Millisecond) {
		time.Sleep(delay)
		err = op()
		if !isRetryable(err) {
			return err
		}
	}

	return err
}

func isRetryable(err error) bool {
	if err == nil {
		return false
	}
	errno, ok := errors.AsType[syscall.Errno](err)

	return ok && (errno == syscall.ERROR_ACCESS_DENIED || errno == errSharingViolation)
}
