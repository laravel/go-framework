//go:build unix

package reverb

import (
	"errors"
	"net"
	"syscall"
)

// rawConn returns the socket under conn, which the pool writes to without
// blocking, or nil when conn isn't a plain TCP connection.
func rawConn(conn net.Conn) syscall.RawConn {
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		return nil
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return nil
	}

	return raw
}

// writeNow writes as much of b to raw as the socket takes without waiting,
// and returns how much it wrote.
func writeNow(raw syscall.RawConn, b []byte) (int, error) {
	written := 0
	var failed error
	err := raw.Write(func(fd uintptr) bool {
		for written < len(b) {
			n, err := syscall.Write(int(fd), b[written:])
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			if err != nil {
				if !errors.Is(err, syscall.EAGAIN) {
					failed = err
				}
				break
			}
			written += n
		}

		return true
	})
	if failed == nil {
		failed = err
	}

	return written, failed
}
