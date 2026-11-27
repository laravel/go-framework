package redis

import (
	"context"
	"errors"
	"net"
	"strings"

	goredis "github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/internal/telemetry"
)

// tracingHook records a client span for every Redis command and pipeline run
// inside an active trace. Arguments and keys stay out of spans so secrets are
// never exported.
type tracingHook struct{}

func (tracingHook) DialHook(next goredis.DialHook) goredis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return next(ctx, network, addr)
	}
}

func (tracingHook) ProcessHook(next goredis.ProcessHook) goredis.ProcessHook {
	return func(ctx context.Context, cmd goredis.Cmder) error {
		name := strings.ToUpper(cmd.Name())
		if name == "" {
			name = "REDIS"
		}
		ctx, span := startSpan(ctx, name)
		err := next(ctx, cmd)
		if span != nil {
			telemetry.End(span, commandError(err))
		}

		return err
	}
}

func (tracingHook) ProcessPipelineHook(next goredis.ProcessPipelineHook) goredis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []goredis.Cmder) error {
		ctx, span := startSpan(ctx, "PIPELINE")
		err := next(ctx, cmds)
		if span != nil {
			telemetry.End(span, commandError(err))
		}

		return err
	}
}

// inSpan marks the context of a command's or pipeline's span. A command that
// dials sends the new connection's handshake, such as HELLO and CLIENT
// SETINFO, through the client's hooks with its own context, so the handshake
// is part of the command's span rather than spans of its own.
type inSpan struct{}

// startSpan starts the client span of a command or pipeline inside ctx's
// span. It returns ctx as it is and a nil span outside a span or inside the
// span of the command that sends it.
func startSpan(ctx context.Context, operation string) (context.Context, trace.Span) {
	tracer := telemetry.Child(ctx)
	if tracer == nil || ctx.Value(inSpan{}) != nil {
		return ctx, nil
	}
	ctx, span := tracer.Start(ctx, operation, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
		attribute.String("db.system.name", "redis"),
		attribute.String("db.operation.name", operation),
	))

	return context.WithValue(ctx, inSpan{}, true), span
}

// commandError ignores redis.Nil, which reports a missing key rather than a
// command failure.
func commandError(err error) error {
	if errors.Is(err, goredis.Nil) {
		return nil
	}

	return err
}
