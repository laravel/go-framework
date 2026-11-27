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
		tracer := telemetry.Child(ctx)
		if tracer == nil {
			return next(ctx, cmd)
		}
		name := strings.ToUpper(cmd.Name())
		if name == "" {
			name = "REDIS"
		}
		ctx, span := tracer.Start(ctx, name, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
			attribute.String("db.system.name", "redis"),
			attribute.String("db.operation.name", name),
		))
		err := next(ctx, cmd)
		telemetry.End(span, commandError(err))

		return err
	}
}

func (tracingHook) ProcessPipelineHook(next goredis.ProcessPipelineHook) goredis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []goredis.Cmder) error {
		tracer := telemetry.Child(ctx)
		if tracer == nil {
			return next(ctx, cmds)
		}
		ctx, span := tracer.Start(ctx, "PIPELINE", trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
			attribute.String("db.system.name", "redis"),
			attribute.String("db.operation.name", "PIPELINE"),
		))
		err := next(ctx, cmds)
		telemetry.End(span, commandError(err))

		return err
	}
}

// commandError ignores redis.Nil, which reports a missing key rather than a
// command failure.
func commandError(err error) error {
	if errors.Is(err, goredis.Nil) {
		return nil
	}

	return err
}
