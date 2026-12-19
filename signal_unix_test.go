//go:build unix

package laravel

import (
	"os"
	"syscall"
	"testing"
)

func requireSignals(t *testing.T) {}

func sendSignal(t *testing.T, sig syscall.Signal) {
	t.Helper()
	if err := syscall.Kill(os.Getpid(), sig); err != nil {
		t.Fatal(err)
	}
}
