//go:build windows

package console

import "os"

// ShutdownSignals returns the operating-system signals that request a graceful
// shutdown ([os.Interrupt] and SIGTERM on Unix, [os.Interrupt] on Windows).
// Return it from a command's Signals method so long-running commands can finish
// their current unit of work before exiting without importing syscall directly.
func ShutdownSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}
