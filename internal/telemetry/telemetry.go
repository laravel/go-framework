// Package telemetry carries the application's tracer in the context, for
// the framework's spans and package tracing's.
package telemetry

import (
	"context"
	"log/slog"
	"path"
	"reflect"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// Propagator reads and writes W3C Trace Context headers.
var Propagator propagation.TraceContext

type tracerKey struct{}

// WithTracer returns a copy of ctx whose spans the tracer starts.
func WithTracer(ctx context.Context, tracer trace.Tracer) context.Context {
	return context.WithValue(ctx, tracerKey{}, tracer)
}

// Tracer returns ctx's tracer, or nil when the application exports no
// traces.
func Tracer(ctx context.Context) trace.Tracer {
	tracer, _ := ctx.Value(tracerKey{}).(trace.Tracer)

	return tracer
}

// Child returns the tracer for a span inside ctx's span, or nil when ctx
// has no span. Queries, cache operations, and outgoing requests are spans
// only inside another, so a query outside any request, command, or job
// isn't traced.
func Child(ctx context.Context) trace.Tracer {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return nil
	}

	return Tracer(ctx)
}

// Continue returns ctx with the trace that carrier names, such as an
// incoming request's traceparent header, as its remote parent. A ctx that
// already has a span keeps it.
func Continue(ctx context.Context, carrier propagation.TextMapCarrier) context.Context {
	if trace.SpanContextFromContext(ctx).IsValid() {
		return ctx
	}

	return Propagator.Extract(ctx, carrier)
}

// Carrier returns the trace context of ctx's span, for a queued job to
// continue, or nil when ctx has no span.
func Carrier(ctx context.Context) map[string]string {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return nil
	}
	carrier := propagation.MapCarrier{}
	Propagator.Inject(ctx, carrier)

	return carrier
}

// End ends span, marked as failed with err's message when err isn't nil.
func End(span trace.Span, err error) {
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
	}
	span.End()
}

// Method returns the method for a span's name and attributes: one of the
// standard methods, or _OTHER, so a client's made-up methods don't each
// name spans of their own.
func Method(method string) string {
	switch method {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT", "TRACE":
		return method
	}

	return "_OTHER"
}

// Provider returns the name of the package that defines v's type, such as
// resend for a *resend.Transport, for the span attribute that names the
// service a driver talks to. A type without a package is its own name.
func Provider(v any) string {
	typ := reflect.TypeOf(v)
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.PkgPath() == "" {
		return typ.String()
	}

	return path.Base(typ.PkgPath())
}

// AddLogEvent records a log record as an event of ctx's active span.
func AddLogEvent(ctx context.Context, record slog.Record) {
	span := trace.SpanFromContext(ctx)
	if !span.IsRecording() {
		return
	}
	attrs := []attribute.KeyValue{attribute.String("level", record.Level.String())}
	record.Attrs(func(attr slog.Attr) bool {
		attrs = appendEventAttr(attrs, "", attr)
		return true
	})
	span.AddEvent(record.Message, trace.WithTimestamp(record.Time), trace.WithAttributes(attrs...))
}

func appendEventAttr(attrs []attribute.KeyValue, prefix string, attr slog.Attr) []attribute.KeyValue {
	attr.Value = attr.Value.Resolve()
	if attr.Equal(slog.Attr{}) {
		return attrs
	}
	if attr.Value.Kind() == slog.KindGroup {
		next := prefix
		if attr.Key != "" {
			if next != "" {
				next += "."
			}
			next += attr.Key
		}
		for _, member := range attr.Value.Group() {
			attrs = appendEventAttr(attrs, next, member)
		}

		return attrs
	}

	key := attr.Key
	if prefix != "" {
		key = prefix + "." + key
	}

	return append(attrs, attribute.String(key, attr.Value.String()))
}
