// Package tracing creates custom OpenTelemetry spans within your application's
// traces.
//
// When OTEL_EXPORTER_OTLP_ENDPOINT is set, Laravel exports traces automatically
// for HTTP requests, console commands, queued jobs, database queries, cache
// operations, and outgoing HTTP requests. Call [Start] to wrap a section of
// your own code in a span so traces show which operation triggered a slow query
// or external request:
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

// Start creates a new span with the given name and attributes, returning a
// derived context that carries it. The span becomes a child of any active span
// in ctx, such as a request, command, or job span. When ctx has no active span,
// such as inside a long-running command, Start begins a new trace. Database
// queries, cache operations, and outgoing HTTP requests that use the returned
// context are recorded as children of the new span.
//
// Always call span.End when the operation finishes. If the application is not
// exporting traces, Start returns ctx unchanged and a no-op span that records
// nothing.
func Start(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	tracer := telemetry.Tracer(ctx)
	if tracer == nil {
		return ctx, noop.Span{}
	}

	return tracer.Start(ctx, name, trace.WithAttributes(attrs...))
}
