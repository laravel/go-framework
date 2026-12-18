//go:build windows

package laravel

import (
	"syscall"
	"testing"
)

func requireSignals(t *testing.T) {
	t.Helper()
	t.Skip("Windows does not support sending POSIX signals to the current process")
}

func sendSignal(t *testing.T, sig syscall.Signal) {
	t.Helper()
	t.Skip("Windows does not support sending POSIX signals to the current process")
}
