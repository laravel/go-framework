package rpc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"google.golang.org/grpc"
)

const defaultShutdown = 10 * time.Second

// Server hosts the gRPC services registered on [Server.GRPC].
type Server struct {
	grpc     *grpc.Server
	shutdown time.Duration
	base     context.Context
	extra    []grpc.ServerOption
}

// ServerOption configures a [Server] from [NewServer].
type ServerOption func(*Server)

// NewServer returns a server with no services. Register generated services on
// [Server.GRPC] before [Server.Serve].
func NewServer(opts ...ServerOption) *Server {
	s := &Server{shutdown: defaultShutdown, base: context.Background()}
	for _, opt := range opts {
		opt(s)
	}
	serverOpts := append([]grpc.ServerOption{grpc.ChainUnaryInterceptor(serverTrace(s))}, s.extra...)
	s.grpc = grpc.NewServer(serverOpts...)

	return s
}

// WithServerOption adds a gRPC server option, such as TLS credentials.
func WithServerOption(opt grpc.ServerOption) ServerOption {
	return func(s *Server) { s.extra = append(s.extra, opt) }
}

// ShutdownTimeout bounds how long Serve waits for in-flight calls after ctx
// is canceled. The default is 10 seconds, after which the server closes
// those calls.
func ShutdownTimeout(d time.Duration) ServerOption {
	return func(s *Server) {
		if d > 0 {
			s.shutdown = d
		}
	}
}

// GRPC returns the server generated Register functions take.
func (s *Server) GRPC() *grpc.Server { return s.grpc }

// Serve listens on addr, such as ":50051", until ctx is canceled. It then
// waits for in-flight calls to finish, up to the shutdown timeout.
func (s *Server) Serve(ctx context.Context, addr string) error {
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("rpc: listen %s: %w", addr, err)
	}

	return s.ServeListener(ctx, lis)
}

// ServeListener serves on lis. Serve uses it after binding addr. Tests pass
// an in-memory listener.
func (s *Server) ServeListener(ctx context.Context, lis net.Listener) error {
	if err := ctx.Err(); err != nil {
		lis.Close()
		return err
	}
	s.base = ctx
	served := make(chan error, 1)
	go func() { served <- s.grpc.Serve(lis) }()

	select {
	case err := <-served:
		if err == nil || errors.Is(err, grpc.ErrServerStopped) {
			return nil
		}
		return err
	case <-ctx.Done():
	}

	stopped := make(chan struct{})
	go func() {
		s.grpc.GracefulStop()
		close(stopped)
	}()
	timer := time.NewTimer(s.shutdown)
	defer timer.Stop()
	select {
	case <-stopped:
	case <-timer.C:
		s.grpc.Stop()
		<-stopped
	}

	return nil
}
