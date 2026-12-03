//go:build !unix

package laravel

import (
	"errors"
	"io/fs"
	"net"
)

func listenUnix(string, fs.FileMode) (net.Listener, error) {
	return nil, errors.New("this system doesn't support Unix domain sockets")
}
