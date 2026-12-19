//go:build !windows

package cloud

import "net"

func peerClosed(net.Conn) bool {
	return false
}
