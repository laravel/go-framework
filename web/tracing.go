package web

import (
	"context"
	"log/slog"
	"net/http"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/internal/telemetry"
)

// startSpan starts the request's span, which continues the trace that the
// request's traceparent header names. Without a tracer it returns hr as it
// is and a nil span.
func (k *Kernel) startSpan(hr *http.Request) (*http.Request, trace.Span) {
	if k.Tracer == nil {
		return hr, nil
	}
	method := telemetry.Method(hr.Method)
	ctx := telemetry.Continue(telemetry.WithTracer(hr.Context(), k.Tracer), propagation.HeaderCarrier(hr.Header))
	ctx, span := k.Tracer.Start(ctx, method, trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(
		attribute.String("http.request.method", method),
		attribute.String("url.path", hr.URL.Path),
	))

	return hr.WithContext(ctx), span
}

// endSpan names the request's span after its route, and ends it with the
// status that was sent. A 5xx marks it as failed.
func endSpan(span trace.Span, r *Request, status int) {
	if span == nil {
		return
	}
	span.SetAttributes(attribute.String("url.scheme", scheme(r.state.secure)), attribute.Int("http.response.status_code", status))
	if route := r.state.route.URI; route != "" {
		span.SetName(telemetry.Method(r.Method) + " " + route)
		span.SetAttributes(attribute.String("http.route", route))
	}
	if status >= 500 {
		span.SetStatus(codes.Error, http.StatusText(status))
	}
	span.End()
}

// addEvent records a log record as an event of ctx's span.
func addEvent(ctx context.Context, record slog.Record) {
	span := trace.SpanFromContext(ctx)
	if !span.IsRecording() {
		return
	}
	attrs := []attribute.KeyValue{attribute.String("level", record.Level.String())}
	record.Attrs(func(attr slog.Attr) bool {
		attrs = append(attrs, attribute.String(attr.Key, attr.Value.Resolve().String()))
		return true
	})
	span.AddEvent(record.Message, trace.WithTimestamp(record.Time), trace.WithAttributes(attrs...))
}
