package queue

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/internal/telemetry"
)

// startSpan starts the span of one attempt of a job, which continues the
// trace of the span that dispatched it. Without a tracer it returns ctx as
// it is and a nil span.
func startSpan(ctx context.Context, p *payload, pl place) (context.Context, trace.Span) {
	tracer := telemetry.Tracer(ctx)
	if tracer == nil {
		return ctx, nil
	}
	ctx = telemetry.Continue(ctx, propagation.MapCarrier(p.Trace))

	return tracer.Start(ctx, p.Job, trace.WithSpanKind(trace.SpanKindConsumer), trace.WithAttributes(
		attribute.String("messaging.system", pl.connection),
		attribute.String("messaging.operation.type", "process"),
		attribute.String("messaging.destination.name", pl.queue),
		attribute.String("messaging.message.id", string(p.ID)),
	))
}

// endSpan ends an attempt's span. A failed attempt marks it as failed.
func endSpan(span trace.Span, res result) {
	if span == nil {
		return
	}
	if res.kind == ranFailed {
		span.SetStatus(codes.Error, res.err.Error())
	}
	span.End()
}
