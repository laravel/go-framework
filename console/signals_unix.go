//go:build !windows

package console

import (
	"os"
	"syscall"
)

// ShutdownSignals returns the operating-system signals that request a graceful
// shutdown ([os.Interrupt] and [syscall.SIGTERM] on Unix, [os.Interrupt] on
// Windows). Return it from a command's Signals method so long-running commands
// can finish their current unit of work before exiting without importing
// syscall directly:
//
//	func (*ImportFeed) Signals() []os.Signal {
//		return console.ShutdownSignals()
//	}
func ShutdownSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}
