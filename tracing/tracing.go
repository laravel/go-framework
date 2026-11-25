// Package tracing starts spans of your own in the application's traces.
//
// Laravel exports traces with OpenTelemetry once OTEL_EXPORTER_OTLP_ENDPOINT
// is set. Requests, commands, queued jobs, queries, cache operations, and
// outgoing requests are already spans. Start wraps a part of your own code
// in one, so a trace shows which part ran a slow query:
//
//	ctx, span := tracing.Start(ctx, "PopularPosts", attribute.Int64("user.id", user.ID))
//	defer span.End()
package tracing

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"go.laravel.com/internal/telemetry"
)

// Start starts a span named name, with attrs, and returns a copy of ctx
// that holds it. The span is a child of ctx's span, such as the request's,
// a command's, or a job's. Inside a long-running command, which has no
// span, it starts a new trace. The queries, cache operations, and outgoing
// requests that run with the returned context are the span's children.
//
// End the span when its work is done. When the application exports no
// traces, the span records nothing and costs nothing.
func Start(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	tracer := telemetry.Tracer(ctx)
	if tracer == nil {
		return ctx, noop.Span{}
	}

	return tracer.Start(ctx, name, trace.WithAttributes(attrs...))
}
