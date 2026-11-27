package web

import (
	"net/http"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/internal/reload"
	"go.laravel.com/internal/telemetry"
)

// startSpan starts the request's span, which continues the trace that the
// request's traceparent header names. Without a tracer, or for the dev
// hot-reload stream, it returns hr as it is and a nil span.
func (k *Kernel) startSpan(hr *http.Request) (*http.Request, trace.Span) {
	if k.Tracer == nil || (k.config().App.Debug && hr.Method == http.MethodGet && hr.URL.Path == reload.Path) {
		return hr, nil
	}
	method, attrs := telemetry.MethodAttributes(hr.Method)
	attrs = append(attrs, attribute.String("url.path", hr.URL.Path))
	ctx := telemetry.Continue(telemetry.WithTracer(hr.Context(), k.Tracer), propagation.HeaderCarrier(hr.Header))
	ctx, span := k.Tracer.Start(ctx, method, trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(attrs...))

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
