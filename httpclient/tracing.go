package httpclient

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/internal/telemetry"
)

// startSpan starts the span of a request and its retries, as a child of
// ctx's span. It returns a nil span when ctx has no span.
func startSpan(ctx context.Context, method string, u *url.URL) (context.Context, trace.Span) {
	tracer := telemetry.Child(ctx)
	if tracer == nil {
		return ctx, nil
	}
	method, attrs := telemetry.MethodAttributes(method)
	attrs = append(attrs,
		attribute.String("url.full", redact(u.String())),
		attribute.String("server.address", u.Hostname()),
	)
	if port, err := strconv.Atoi(u.Port()); err == nil {
		attrs = append(attrs, attribute.Int("server.port", port))
	} else if port := map[string]int{"http": 80, "https": 443}[u.Scheme]; port > 0 {
		attrs = append(attrs, attribute.Int("server.port", port))
	}

	return tracer.Start(ctx, method, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
}

// recordSpanOutcome records the last attempt's HTTP status and error status on
// span without ending it yet. A 4xx or 5xx response, or none, marks it as
// failed.
func recordSpanOutcome(span trace.Span, result sent, err error) {
	if span == nil {
		return
	}
	status := 0
	if res := result.response; res != nil {
		status = res.Status
	} else if failed, ok := errors.AsType[*StatusError](err); ok {
		status = failed.Response.Status
	}
	if status > 0 {
		span.SetAttributes(attribute.Int("http.response.status_code", status))
	}
	switch {
	case status >= 400:
		span.SetStatus(codes.Error, http.StatusText(status))
	case err != nil:
		span.SetStatus(codes.Error, err.Error())
	}
}

// endSpan ends a request's span with the last attempt's status. A 4xx or
// 5xx response, or none, marks it as failed.
func endSpan(span trace.Span, result sent, err error) {
	if span == nil {
		return
	}
	recordSpanOutcome(span, result, err)
	span.End()
}
