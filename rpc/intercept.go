package rpc

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"go.laravel.com/internal/telemetry"
)

func retrying(attempts int, wait time.Duration) grpc.UnaryClientInterceptor {
	if attempts < 1 {
		attempts = 1
	}

	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		var err error
		for attempt := 1; attempt <= attempts; attempt++ {
			err = invoker(ctx, method, req, reply, cc, opts...)
			if err == nil || attempt == attempts || status.Code(err) != codes.Unavailable || ctx.Err() != nil {
				return err
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return err
			case <-timer.C:
			}
		}

		return err
	}
}

func timing(limit time.Duration) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		ctx, cancel := bound(ctx, limit)
		if cancel != nil {
			defer cancel()
		}

		return invoker(ctx, method, req, reply, cc, opts...)
	}
}

func streamTiming(limit time.Duration) grpc.StreamClientInterceptor {
	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		ctx, cancel := bound(ctx, limit)
		stream, err := streamer(ctx, desc, cc, method, opts...)
		if err != nil {
			if cancel != nil {
				cancel()
			}
			return nil, err
		}
		if cancel == nil {
			return stream, nil
		}

		return &timedStream{ClientStream: stream, cancel: cancel}, nil
	}
}

type timedStream struct {
	grpc.ClientStream
	cancel context.CancelFunc
}

func (s *timedStream) RecvMsg(m any) error {
	err := s.ClientStream.RecvMsg(m)
	if err != nil {
		s.cancel()
	}

	return err
}

func bound(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	if limit <= 0 {
		return ctx, nil
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, nil
	}

	return context.WithTimeout(ctx, limit)
}

func sending(md metadata.MD) grpc.UnaryClientInterceptor {
	pairs := pairsOf(md)

	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if len(pairs) > 0 {
			ctx = metadata.AppendToOutgoingContext(ctx, pairs...)
		}

		return invoker(ctx, method, req, reply, cc, opts...)
	}
}

func streamSending(md metadata.MD) grpc.StreamClientInterceptor {
	pairs := pairsOf(md)

	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		if len(pairs) > 0 {
			ctx = metadata.AppendToOutgoingContext(ctx, pairs...)
		}

		return streamer(ctx, desc, cc, method, opts...)
	}
}

func pairsOf(md metadata.MD) []string {
	if len(md) == 0 {
		return nil
	}
	pairs := make([]string, 0, len(md)*2)
	for key, values := range md {
		for _, value := range values {
			pairs = append(pairs, key, value)
		}
	}

	return pairs
}

func tracing(target string) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		ctx, span := startSpan(ctx, method, target, trace.SpanKindClient)
		err := invoker(inject(ctx), method, req, reply, cc, opts...)
		finish(span, err)

		return err
	}
}

func streamTracing(target string) grpc.StreamClientInterceptor {
	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		ctx, span := startSpan(ctx, method, target, trace.SpanKindClient)
		stream, err := streamer(inject(ctx), desc, cc, method, opts...)
		if err != nil {
			finish(span, err)
			return nil, err
		}
		if span == nil {
			return stream, nil
		}

		return &tracedStream{ClientStream: stream, span: span}, nil
	}
}

type tracedStream struct {
	grpc.ClientStream
	span trace.Span
	done bool
}

func (s *tracedStream) RecvMsg(m any) error {
	err := s.ClientStream.RecvMsg(m)
	if err != nil && !s.done {
		s.done = true
		if errors.Is(err, io.EOF) {
			finish(s.span, nil)
		} else {
			finish(s.span, err)
		}
	}

	return err
}

func serverTrace(s *Server) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if md, ok := metadata.FromIncomingContext(ctx); ok {
			ctx = telemetry.Continue(ctx, mdCarrier{md})
		}
		if tracer := telemetry.Tracer(s.base); tracer != nil {
			ctx = telemetry.WithTracer(ctx, tracer)
		}
		ctx, span := startSpan(ctx, info.FullMethod, "", trace.SpanKindServer)
		resp, err := handler(ctx, req)
		finish(span, err)

		return resp, err
	}
}

func startSpan(ctx context.Context, method, target string, kind trace.SpanKind) (context.Context, trace.Span) {
	tracer := telemetry.Tracer(ctx)
	if kind == trace.SpanKindClient {
		tracer = telemetry.Child(ctx)
	}
	if tracer == nil {
		return ctx, nil
	}
	service, name := splitMethod(method)
	attrs := []attribute.KeyValue{
		attribute.String("rpc.system", "grpc"),
		attribute.String("rpc.service", service),
		attribute.String("rpc.method", name),
	}
	if host, port, err := net.SplitHostPort(stripScheme(target)); err == nil {
		attrs = append(attrs, attribute.String("server.address", host))
		if n, err := strconv.Atoi(port); err == nil {
			attrs = append(attrs, attribute.Int("server.port", n))
		}
	}
	ctx, span := tracer.Start(ctx, strings.TrimPrefix(method, "/"), trace.WithSpanKind(kind), trace.WithAttributes(attrs...))

	return ctx, span
}

func stripScheme(target string) string {
	if before, after, ok := strings.Cut(target, ":///"); ok && !strings.Contains(before, "/") {
		return after
	}

	return target
}

func splitMethod(full string) (service, method string) {
	full = strings.TrimPrefix(full, "/")
	service, method, _ = strings.Cut(full, "/")

	return service, method
}

func finish(span trace.Span, err error) {
	if span == nil {
		return
	}
	code := status.Code(err)
	span.SetAttributes(attribute.Int("rpc.grpc.status_code", int(code)))
	if err != nil && status.Code(err) != 0 {
		span.RecordError(err)
		span.SetStatus(otelcodes.Error, code.String())
	}
	span.End()
}

func inject(ctx context.Context) context.Context {
	md, _ := metadata.FromOutgoingContext(ctx)
	md = md.Copy()
	telemetry.Propagator.Inject(ctx, mdCarrier{md})

	return metadata.NewOutgoingContext(ctx, md)
}

// mdCarrier stores W3C trace headers in gRPC metadata.
type mdCarrier struct{ md metadata.MD }

func (c mdCarrier) Get(key string) string {
	values := c.md.Get(key)
	if len(values) == 0 {
		return ""
	}

	return values[0]
}

func (c mdCarrier) Set(key, value string) { c.md.Set(key, value) }

func (c mdCarrier) Keys() []string {
	keys := make([]string, 0, len(c.md))
	for key := range c.md {
		keys = append(keys, key)
	}

	return keys
}

// compile-time check that the carrier writes trace headers.
var _ propagation.TextMapCarrier = mdCarrier{}
