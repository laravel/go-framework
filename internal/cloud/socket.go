// Package cloud sends Laravel Cloud the application's log lines and events
// over Cloud's socket, and carries a request's Cloud-Request-ID through its
// context.
package cloud

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

// timeout is how long connecting to the socket, or writing a line, may
// take before the line is dropped.
const timeout = 2 * time.Second

// A Socket is a connection to Laravel Cloud's socket, such as
// unix:///tmp/cloud-init.sock or tcp://127.0.0.1:9000, opened on the
// first line and again after a line fails. A Socket is safe for concurrent
// use.
//
// A line that can't be written is dropped, so Laravel Cloud being
// unreachable never fails the work that wrote it. The first line dropped
// after a working one says so on standard error, which doesn't go through
// the socket.
type Socket struct {
	address string

	mu       sync.Mutex
	conn     net.Conn
	closed   bool
	dropping bool
}

// NewSocket returns a Socket writing to address. The caller owns the socket
// and should close it with [Socket.Close] when done.
func NewSocket(address string) *Socket {
	return &Socket{address: address}
}

// Address returns the socket address s writes to.
func (s *Socket) Address() string {
	return s.address
}

// Close closes the underlying connection, if one is open, and prevents future
// writes from opening another.
func (s *Socket) Close() error {
	s.mu.Lock()
	s.closed = true
	conn := s.conn
	s.conn = nil
	s.mu.Unlock()
	if conn == nil {
		return nil
	}

	return conn.Close()
}

// Send writes line, which ends with a newline. The error says why the line
// was dropped.
func (s *Socket) Send(line []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return net.ErrClosed
	}
	err := s.write(line)
	switch {
	case err == nil:
		s.dropping = false
	case !s.dropping:
		s.dropping = true
		fmt.Fprintf(os.Stderr, "Laravel Cloud: EVENTS_DROPPED %s can't be written: %v\n", s.address, err)
	}

	return err
}

func (s *Socket) write(line []byte) error {
	for range 2 {
		reused := s.conn != nil
		if s.conn == nil {
			conn, err := Dial(s.address)
			if err != nil {
				return err
			}
			s.conn = conn
		}
		_ = s.conn.SetWriteDeadline(time.Now().Add(timeout))
		if _, err := s.conn.Write(line); err != nil {
			_ = s.conn.Close()
			s.conn = nil
			if !reused {
				return err
			}
			// Reconnect once when a cached connection went stale (for example,
			// after an idle disconnect or Cloud daemon restart).
			continue
		}

		return nil
	}

	return nil
}

// Dial opens a connection of its own to the socket at address, such as
// for a scheduled program's output.
func Dial(address string) (net.Conn, error) {
	network, path := "unix", strings.TrimPrefix(address, "unix://")
	if tcp, ok := strings.CutPrefix(address, "tcp://"); ok {
		network, path = "tcp", tcp
	}

	return net.DialTimeout(network, path, timeout)
}

// ErrorType returns the name of err's type, such as *db.QueryError, looking
// through the wrapping that fmt.Errorf adds, which every error would otherwise
// share.
func ErrorType(err error) string {
	for {
		name := fmt.Sprintf("%T", err)
		next := errors.Unwrap(err)
		if name != "*fmt.wrapError" || next == nil {
			return name
		}
		err = next
	}
}
