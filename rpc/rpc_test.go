package rpc_test

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"

	"go.laravel.com/rpc"
)

func TestDialCallsAServerAndStopsWithTheContext(t *testing.T) {
	lis := bufconn.Listen(1 << 20)
	srv := rpc.NewServer(rpc.ShutdownTimeout(time.Second))
	hs := health.NewServer()
	hs.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(srv.GRPC(), hs)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.ServeListener(ctx, lis) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	client, err := rpc.Dial(context.Background(), "passthrough:///bufnet",
		rpc.WithTimeout(time.Second),
		rpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
	)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { client.Close() })

	reply, err := healthpb.NewHealthClient(client.Conn()).Check(context.Background(), &healthpb.HealthCheckRequest{})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if reply.Status != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("status = %s, want SERVING", reply.Status)
	}
}

func TestRetryRepeatsAnUnavailableCall(t *testing.T) {
	var calls atomic.Int32
	client, stop := probeServer(t, func(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
		if calls.Add(1) == 1 {
			return nil, status.Error(codes.Unavailable, "down")
		}
		return &emptypb.Empty{}, nil
	})
	defer stop()

	err := client.Invoke(context.Background(), "/rpc.test.Probe/Call", &emptypb.Empty{}, &emptypb.Empty{})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}

func TestTimeoutEndsACallThatStalls(t *testing.T) {
	client, stop := probeServer(t, func(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	})
	defer stop()

	err := client.Invoke(context.Background(), "/rpc.test.Probe/Call", &emptypb.Empty{}, &emptypb.Empty{})
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("Invoke error = %v, want DeadlineExceeded", err)
	}
}

func TestMetadataReachesTheServer(t *testing.T) {
	var got string
	client, stop := probeServer(t, func(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		got = md.Get("authorization")[0]
		return &emptypb.Empty{}, nil
	})
	defer stop()

	err := client.Invoke(context.Background(), "/rpc.test.Probe/Call", &emptypb.Empty{}, &emptypb.Empty{})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if got != "Bearer secret" {
		t.Fatalf("authorization = %q, want Bearer secret", got)
	}
}

func TestServeStopsWhenTheContextIsCanceled(t *testing.T) {
	srv := rpc.NewServer(rpc.ShutdownTimeout(time.Second))
	ctx, cancel := context.WithCancel(context.Background())
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.ServeListener(ctx, lis) }()
	waitUntilAccepting(t, lis.Addr().String())

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeListener: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not stop")
	}
}

func waitUntilAccepting(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		conn, err := net.DialTimeout("tcp", addr, 50*time.Millisecond)
		if err == nil {
			conn.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("server did not accept: %v", err)
		}
	}
}

func TestDialRejectsAnEmptyTarget(t *testing.T) {
	if _, err := rpc.Dial(context.Background(), ""); err == nil {
		t.Fatal("Dial accepted an empty target")
	}
}

// probeServer serves one unary method and returns a client aimed at it.
// The client retries twice and times out quickly. stop releases both.
func probeServer(t *testing.T, call func(context.Context, *emptypb.Empty) (*emptypb.Empty, error)) (*rpc.Client, func()) {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := rpc.NewServer(rpc.ShutdownTimeout(time.Second))
	srv.GRPC().RegisterService(&grpc.ServiceDesc{
		ServiceName: "rpc.test.Probe",
		HandlerType: (*probe)(nil),
		Methods: []grpc.MethodDesc{{
			MethodName: "Call",
			Handler: func(s any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(emptypb.Empty)
				if err := dec(in); err != nil {
					return nil, err
				}
				if interceptor == nil {
					return s.(probe).Call(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: s, FullMethod: "/rpc.test.Probe/Call"}
				return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
					return s.(probe).Call(ctx, req.(*emptypb.Empty))
				})
			},
		}},
	}, probeFunc(call))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.ServeListener(ctx, lis) }()

	client, err := rpc.Dial(context.Background(), "passthrough:///bufnet",
		rpc.WithTimeout(50*time.Millisecond),
		rpc.WithRetry(2, time.Millisecond),
		rpc.WithMetadata("authorization", "Bearer secret"),
		rpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
	)
	if err != nil {
		cancel()
		t.Fatalf("Dial: %v", err)
	}

	return client, func() {
		client.Close()
		cancel()
		<-done
	}
}

type probe interface {
	Call(context.Context, *emptypb.Empty) (*emptypb.Empty, error)
}

type probeFunc func(context.Context, *emptypb.Empty) (*emptypb.Empty, error)

func (f probeFunc) Call(ctx context.Context, in *emptypb.Empty) (*emptypb.Empty, error) {
	return f(ctx, in)
}
