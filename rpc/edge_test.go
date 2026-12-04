package rpc_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"

	"go.laravel.com/internal/telemetry"
	"go.laravel.com/rpc"
)

func TestRetryDoesNotRepeatAFinishedCall(t *testing.T) {
	var calls atomic.Int32
	client, stop := dialProbe(t, func(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
		calls.Add(1)
		return nil, status.Error(codes.InvalidArgument, "no")
	}, rpc.WithRetry(4, time.Millisecond), rpc.WithTimeout(time.Second))
	defer stop()

	err := client.Invoke(context.Background(), "/rpc.test.Probe/Call", &emptypb.Empty{}, &emptypb.Empty{})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("Invoke error = %v, want InvalidArgument", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
}

func TestRetryStopsAfterTheLastUnavailableAttempt(t *testing.T) {
	var calls atomic.Int32
	client, stop := dialProbe(t, func(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
		calls.Add(1)
		return nil, status.Error(codes.Unavailable, "down")
	}, rpc.WithRetry(3, time.Millisecond), rpc.WithTimeout(time.Second))
	defer stop()

	err := client.Invoke(context.Background(), "/rpc.test.Probe/Call", &emptypb.Empty{}, &emptypb.Empty{})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("Invoke error = %v, want Unavailable", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls = %d, want 3", calls.Load())
	}
}

func TestOneAttemptDoesNotRetry(t *testing.T) {
	var calls atomic.Int32
	client, stop := dialProbe(t, func(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
		calls.Add(1)
		return nil, status.Error(codes.Unavailable, "down")
	}, rpc.WithRetry(1, time.Millisecond), rpc.WithTimeout(time.Second))
	defer stop()

	if err := client.Invoke(context.Background(), "/rpc.test.Probe/Call", &emptypb.Empty{}, &emptypb.Empty{}); status.Code(err) != codes.Unavailable {
		t.Fatalf("Invoke error = %v, want Unavailable", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
}

func TestCanceledContextStopsTheRetryWait(t *testing.T) {
	started := make(chan struct{})
	client, stop := dialProbe(t, func(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
		select {
		case <-started:
		default:
			close(started)
		}
		return nil, status.Error(codes.Unavailable, "down")
	}, rpc.WithRetry(5, time.Hour), rpc.WithTimeout(time.Second))
	defer stop()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- client.Invoke(ctx, "/rpc.test.Probe/Call", &emptypb.Empty{}, &emptypb.Empty{})
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("call did not reach the server")
	}
	cancel()

	select {
	case err := <-done:
		if status.Code(err) != codes.Unavailable && status.Code(err) != codes.Canceled && status.Code(err) != codes.DeadlineExceeded {
			t.Fatalf("Invoke error = %v, want the failed attempt or cancellation", err)
		}
	case <-time.After(time.Second):
		t.Fatal("retry waited after the context was canceled")
	}
}

func TestCallerDeadlineBeatsTheClientTimeout(t *testing.T) {
	client, stop := dialProbe(t, func(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}, rpc.WithTimeout(5*time.Second))
	defer stop()

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := client.Invoke(ctx, "/rpc.test.Probe/Call", &emptypb.Empty{}, &emptypb.Empty{})
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("Invoke error = %v, want DeadlineExceeded", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("call took %s, want the caller's deadline", time.Since(start))
	}
}

func TestZeroTimeoutLeavesTheDeadlineAlone(t *testing.T) {
	var saw time.Duration
	var has bool
	client, stop := dialProbe(t, func(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
		deadline, ok := ctx.Deadline()
		has = ok
		if ok {
			saw = time.Until(deadline)
		}
		return &emptypb.Empty{}, nil
	}, rpc.WithTimeout(0))
	defer stop()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := client.Invoke(ctx, "/rpc.test.Probe/Call", &emptypb.Empty{}, &emptypb.Empty{}); err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if !has || saw < time.Second || saw > 2*time.Second {
		t.Fatalf("deadline remaining = %s (set %v), want about 2s from the caller", saw, has)
	}
}

func TestDefaultTimeoutIsThirtySeconds(t *testing.T) {
	var saw time.Duration
	client, stop := dialProbe(t, func(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
		deadline, ok := ctx.Deadline()
		if !ok {
			return nil, status.Error(codes.FailedPrecondition, "no deadline")
		}
		saw = time.Until(deadline)
		return &emptypb.Empty{}, nil
	})
	defer stop()

	if err := client.Invoke(context.Background(), "/rpc.test.Probe/Call", &emptypb.Empty{}, &emptypb.Empty{}); err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if saw < 25*time.Second || saw > 30*time.Second {
		t.Fatalf("deadline remaining = %s, want about 30s", saw)
	}
}

func TestDialRejectsACanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := rpc.Dial(ctx, "127.0.0.1:1")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Dial error = %v, want context.Canceled", err)
	}
}

func TestClosedClientRejectsACall(t *testing.T) {
	client, stop := dialProbe(t, func(ctx context.Context, in *emptypb.Empty) (*emptypb.Empty, error) {
		return in, nil
	}, rpc.WithTimeout(time.Second))
	defer stop()
	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	err := client.Invoke(context.Background(), "/rpc.test.Probe/Call", &emptypb.Empty{}, &emptypb.Empty{})
	if err == nil {
		t.Fatal("Invoke on a closed client succeeded")
	}
}

func TestMetadataPanicsOnAnOddList(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("WithMetadata accepted a key without a value")
		}
	}()
	_, _ = rpc.Dial(context.Background(), "127.0.0.1:1", rpc.WithMetadata("authorization"))
}

func TestConcurrentCallsShareTheClient(t *testing.T) {
	client, stop := dialProbe(t, func(ctx context.Context, in *emptypb.Empty) (*emptypb.Empty, error) {
		return in, nil
	}, rpc.WithTimeout(time.Second))
	defer stop()

	var wg sync.WaitGroup
	errc := make(chan error, 32)
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errc <- client.Invoke(context.Background(), "/rpc.test.Probe/Call", &emptypb.Empty{}, &emptypb.Empty{})
		}()
	}
	wg.Wait()
	close(errc)
	for err := range errc {
		if err != nil {
			t.Fatalf("Invoke: %v", err)
		}
	}
}

func TestServeRejectsAnAddressInUse(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer held.Close()

	err = rpc.NewServer().Serve(context.Background(), held.Addr().String())
	if err == nil {
		t.Fatal("Serve bound an address that was already taken")
	}
}

func TestServeListenerRejectsACanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	err = rpc.NewServer().ServeListener(ctx, lis)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ServeListener error = %v, want context.Canceled", err)
	}
	if conn, dialErr := net.DialTimeout("tcp", lis.Addr().String(), 50*time.Millisecond); dialErr == nil {
		conn.Close()
		t.Fatal("listener still accepted a connection")
	}
}

func TestShutdownStopsACallThatDoesNotFinish(t *testing.T) {
	entered := make(chan struct{})
	lis := bufconn.Listen(1 << 20)
	srv := rpc.NewServer(rpc.ShutdownTimeout(50 * time.Millisecond))
	registerProbe(srv.GRPC(), func(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
		close(entered)
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- srv.ServeListener(ctx, lis) }()

	client, err := rpc.Dial(context.Background(), "passthrough:///bufnet",
		rpc.WithTimeout(0),
		rpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
	)
	if err != nil {
		cancel()
		t.Fatalf("Dial: %v", err)
	}
	defer client.Close()

	call := make(chan error, 1)
	go func() {
		call <- client.Invoke(context.Background(), "/rpc.test.Probe/Call", &emptypb.Empty{}, &emptypb.Empty{})
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("call did not reach the server")
	}
	cancel()

	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("ServeListener: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not stop")
	}
	select {
	case err := <-call:
		if err == nil {
			t.Fatal("in-flight call succeeded after shutdown")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight call did not end")
	}
}

func TestTLSCallSucceedsAndPlaintextDoesNot(t *testing.T) {
	cert, pool := testCert(t)
	lis := bufconn.Listen(1 << 20)
	srv := rpc.NewServer(
		rpc.ShutdownTimeout(time.Second),
		rpc.WithServerOption(grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}}))),
	)
	registerProbe(srv.GRPC(), func(ctx context.Context, in *emptypb.Empty) (*emptypb.Empty, error) {
		return in, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.ServeListener(ctx, lis)
	dialer := func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }

	secure, err := rpc.Dial(context.Background(), "passthrough:///rpc.test",
		rpc.WithTimeout(time.Second),
		rpc.WithTLS(&tls.Config{ServerName: "rpc.test", RootCAs: pool}),
		rpc.WithContextDialer(dialer),
	)
	if err != nil {
		t.Fatalf("Dial TLS: %v", err)
	}
	defer secure.Close()
	if err := secure.Invoke(context.Background(), "/rpc.test.Probe/Call", &emptypb.Empty{}, &emptypb.Empty{}); err != nil {
		t.Fatalf("TLS Invoke: %v", err)
	}

	plain, err := rpc.Dial(context.Background(), "passthrough:///rpc.test",
		rpc.WithTimeout(time.Second),
		rpc.WithContextDialer(dialer),
	)
	if err != nil {
		t.Fatalf("Dial plaintext: %v", err)
	}
	defer plain.Close()
	if err := plain.Invoke(context.Background(), "/rpc.test.Probe/Call", &emptypb.Empty{}, &emptypb.Empty{}); err == nil {
		t.Fatal("plaintext call reached a TLS server")
	}
}

func TestStreamCarriesMetadataAndTimesOut(t *testing.T) {
	var got string
	lis := bufconn.Listen(1 << 20)
	srv := rpc.NewServer(rpc.ShutdownTimeout(time.Second))
	srv.GRPC().RegisterService(&grpc.ServiceDesc{
		ServiceName: "rpc.test.Feed",
		HandlerType: (*feed)(nil),
		Streams: []grpc.StreamDesc{{
			StreamName:    "Watch",
			ServerStreams: true,
			Handler: func(srv any, stream grpc.ServerStream) error {
				md, _ := metadata.FromIncomingContext(stream.Context())
				if values := md.Get("authorization"); len(values) > 0 {
					got = values[0]
				}
				if err := stream.SendMsg(&emptypb.Empty{}); err != nil {
					return err
				}
				<-stream.Context().Done()
				return status.FromContextError(stream.Context().Err()).Err()
			},
		}},
	}, feedFunc(func(grpc.ServerStream) error { return nil }))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.ServeListener(ctx, lis)

	client, err := rpc.Dial(context.Background(), "passthrough:///bufnet",
		rpc.WithTimeout(50*time.Millisecond),
		rpc.WithMetadata("authorization", "Bearer stream"),
		rpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
	)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer client.Close()

	stream, err := client.Conn().NewStream(context.Background(), &grpc.StreamDesc{StreamName: "Watch", ServerStreams: true}, "/rpc.test.Feed/Watch")
	if err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	if err := stream.RecvMsg(&emptypb.Empty{}); err != nil {
		t.Fatalf("first Recv: %v", err)
	}
	if got != "Bearer stream" {
		t.Fatalf("authorization = %q, want Bearer stream", got)
	}
	err = stream.RecvMsg(&emptypb.Empty{})
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("second Recv error = %v, want DeadlineExceeded", err)
	}
}

func TestCallIsAChildSpanAndTheServerContinuesIt(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	tracer := provider.Tracer("test")
	base := telemetry.WithTracer(context.Background(), tracer)

	var traceparent string
	lis := bufconn.Listen(1 << 20)
	srv := rpc.NewServer(rpc.ShutdownTimeout(time.Second))
	registerProbe(srv.GRPC(), func(ctx context.Context, in *emptypb.Empty) (*emptypb.Empty, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		if values := md.Get("traceparent"); len(values) > 0 {
			traceparent = values[0]
		}
		return in, nil
	})
	ctx, cancel := context.WithCancel(base)
	defer cancel()
	go srv.ServeListener(ctx, lis)

	client, err := rpc.Dial(context.Background(), "passthrough:///127.0.0.1:50051",
		rpc.WithTimeout(time.Second),
		rpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
	)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer client.Close()

	callCtx, parent := tracer.Start(base, "request")
	if err := client.Invoke(callCtx, "/rpc.test.Probe/Call", &emptypb.Empty{}, &emptypb.Empty{}); err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	parent.End()

	if traceparent == "" {
		t.Fatal("server received no traceparent")
	}
	spans := exporter.GetSpans()
	var clientSpan, serverSpan *tracetest.SpanStub
	for i := range spans {
		span := &spans[i]
		switch span.Name {
		case "rpc.test.Probe/Call":
			if span.SpanKind == trace.SpanKindClient && clientSpan == nil {
				clientSpan = span
			}
			if span.SpanKind == trace.SpanKindServer {
				serverSpan = span
			}
		}
	}
	if clientSpan == nil || serverSpan == nil {
		t.Fatalf("spans = %+v, want a client and a server span named rpc.test.Probe/Call", spans)
	}
	if clientSpan.Parent.SpanID() != parent.SpanContext().SpanID() {
		t.Fatal("client span is not a child of the request span")
	}
	if serverSpan.Parent.SpanID() != clientSpan.SpanContext.SpanID() {
		t.Fatal("server span does not continue the client span")
	}
	attrs := map[string]string{}
	for _, kv := range clientSpan.Attributes {
		if kv.Value.Type() == attribute.STRING {
			attrs[string(kv.Key)] = kv.Value.AsString()
		}
	}
	if attrs["rpc.system"] != "grpc" || attrs["rpc.service"] != "rpc.test.Probe" || attrs["rpc.method"] != "Call" {
		t.Fatalf("client attributes = %v", attrs)
	}
	if attrs["server.address"] != "127.0.0.1" {
		t.Fatalf("server.address = %q, want 127.0.0.1", attrs["server.address"])
	}
}

func dialProbe(t *testing.T, call func(context.Context, *emptypb.Empty) (*emptypb.Empty, error), opts ...rpc.Option) (*rpc.Client, func()) {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := rpc.NewServer(rpc.ShutdownTimeout(time.Second))
	registerProbe(srv.GRPC(), call)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.ServeListener(ctx, lis) }()

	opts = append([]rpc.Option{rpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
		return lis.DialContext(ctx)
	})}, opts...)
	client, err := rpc.Dial(context.Background(), "passthrough:///bufnet", opts...)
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

func registerProbe(server *grpc.Server, call func(context.Context, *emptypb.Empty) (*emptypb.Empty, error)) {
	server.RegisterService(&grpc.ServiceDesc{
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
}

type feed interface {
	Watch(grpc.ServerStream) error
}

type feedFunc func(grpc.ServerStream) error

func (f feedFunc) Watch(stream grpc.ServerStream) error { return f(stream) }

func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		DNSNames:              []string{"rpc.test"},
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("certificate: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})) {
		t.Fatal("certificate pool rejected the test certificate")
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}
