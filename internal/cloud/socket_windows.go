//go:build windows

package cloud

import (
	"net"
	"syscall"
	"unsafe"
)

const (
	pollRDNORM = 0x0100
	pollERR    = 0x0001
	pollHUP    = 0x0002
	pollNVAL   = 0x0004
)

type wsaPollFD struct {
	fd      uintptr
	events  int16
	revents int16
}

var (
	modws2_32   = syscall.NewLazyDLL("ws2_32.dll")
	procWSAPoll = modws2_32.NewProc("WSAPoll")
)

// peerClosed reports whether the remote end of conn has already closed the
// connection. On Windows, the first Write after a peer disconnects on an
// AF_UNIX or TCP socket can succeed into the local send buffer before the
// disconnect is reported, so probing with a zero-timeout WSAPoll lets Socket
// reconnect before sending.
func peerClosed(conn net.Conn) bool {
	sc, ok := conn.(syscall.Conn)
	if !ok {
		return false
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return false
	}
	closed := false
	_ = raw.Control(func(fd uintptr) {
		pfd := wsaPollFD{fd: fd, events: pollRDNORM}
		r1, _, _ := procWSAPoll.Call(uintptr(unsafe.Pointer(&pfd)), 1, 0)
		if int32(r1) > 0 && pfd.revents&(pollHUP|pollERR|pollNVAL|pollRDNORM) != 0 {
			closed = true
		}
	})

	return closed
}
