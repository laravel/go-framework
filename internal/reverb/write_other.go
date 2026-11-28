//go:build !unix

package reverb

import (
	"errors"
	"net"
	"syscall"
)

// rawConn returns nil, so each connection writes on a writer of its own.
func rawConn(net.Conn) syscall.RawConn { return nil }

func writeNow(syscall.RawConn, []byte) (int, error) { return 0, errors.ErrUnsupported }
