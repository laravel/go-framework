//go:build unix

package laravel

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// maxSocketPath is the longest socket path every Unix-like system accepts:
// macOS and the BSDs leave room for 103 bytes, and Linux for 107.
const maxSocketPath = 103

// listenUnix listens on the Unix domain socket at path, replacing a socket
// left behind by a server that stopped without removing it, and gives the
// socket mode's permissions unless mode is zero.
//
// It fails, without removing anything, when another server listens on the
// socket or when something other than a socket is at path.
func listenUnix(path string, mode fs.FileMode) (net.Listener, error) {
	switch {
	case path == "":
		return nil, errors.New("the socket path is empty")
	case strings.HasPrefix(path, "@"):
		// Linux reads such a path as an abstract socket, which has no file
		// for permissions to protect.
		return nil, fmt.Errorf("the socket path `%s` starts with @, which names an abstract socket; use a file path, such as /run/app/server.sock", path)
	}
	// The listener removes its socket when it closes, which may be after the
	// process has changed directory.
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}

	if err := removeStaleSocket(path); err != nil {
		return nil, err
	}

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, bindError(path, err)
	}
	// Close would otherwise remove whatever is at the path, even a socket
	// that a newer server created in this one's place.
	listener.SetUnlinkOnClose(false)

	socket := &unixListener{listener: listener, path: absolute}
	if socket.file, err = os.Lstat(absolute); err != nil {
		listener.Close()
		return nil, err
	}
	if mode != 0 {
		if err := os.Chmod(absolute, mode); err != nil {
			socket.Close()
			return nil, fmt.Errorf("failed to set the permissions of `%s`: %w", path, err)
		}
	}

	return socket, nil
}

// removeStaleSocket removes the socket at path if no server listens on it,
// such as one a crashed server left behind.
func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode().Type() != fs.ModeSocket {
		return &socketError{fmt.Sprintf("`%s` already exists and isn't a socket", path), fs.ErrExist}
	}

	conn, err := net.DialTimeout("unix", path, time.Second)
	switch {
	case err == nil:
		conn.Close()
		return &socketError{fmt.Sprintf("another server is already listening on `%s`", path), syscall.EADDRINUSE}
	case errors.Is(err, fs.ErrNotExist):
		// Something else removed it in the meantime.
		return nil
	case !errors.Is(err, syscall.ECONNREFUSED):
		// A server too busy to accept, or a socket this process may not
		// open, isn't known to be stale, so it stays.
		return fmt.Errorf("failed to check whether a server is listening on `%s`: %w", path, err)
	}

	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	return nil
}

// bindError explains the usual reasons a socket can't be created at path.
func bindError(path string, err error) error {
	switch {
	case len(path) > maxSocketPath && errors.Is(err, syscall.EINVAL):
		return &socketError{fmt.Sprintf("the socket path `%s` is %d bytes long, but socket paths are limited to %d", path, len(path), maxSocketPath), err}
	case errors.Is(err, fs.ErrNotExist):
		return &socketError{fmt.Sprintf("the directory `%s` doesn't exist", filepath.Dir(path)), err}
	}

	return err
}

// unixListener accepts connections on a Unix domain socket, and removes the
// socket when it closes.
type unixListener struct {
	listener *net.UnixListener
	path     string
	file     fs.FileInfo

	closing sync.Once
	closed  error
}

func (l *unixListener) Accept() (net.Conn, error) {
	conn, err := l.listener.AcceptUnix()
	if err != nil {
		return nil, err
	}

	return unixConn{conn}, nil
}

// Close stops listening and removes the socket, unless a newer server has
// already replaced it with its own.
func (l *unixListener) Close() error {
	l.closing.Do(func() {
		l.closed = l.listener.Close()
		if current, err := os.Lstat(l.path); err == nil && os.SameFile(current, l.file) {
			os.Remove(l.path)
		}
	})

	return l.closed
}

func (l *unixListener) Addr() net.Addr {
	return l.listener.Addr()
}

// unixConn is a connection accepted on a Unix domain socket. Only processes
// on the same machine can connect to the socket, so requests see their peer
// as 127.0.0.1, as they would behind a proxy forwarding to 127.0.0.1, and
// trusting 127.0.0.1 trusts the web server's forwarded headers.
type unixConn struct {
	*net.UnixConn
}

func (unixConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}
}

// socketError explains a problem with a socket's path in its own words,
// while errors.Is still finds its cause.
type socketError struct {
	message string
	cause   error
}

func (e *socketError) Error() string { return e.message }
func (e *socketError) Unwrap() error { return e.cause }
