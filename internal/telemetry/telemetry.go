// Package telemetry carries the application's tracer in the context, for
// the framework's spans and package tracing's.
package telemetry

import (
	"context"
	"log/slog"
	"os"
	"path"
	"reflect"
	"strings"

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

// Untraced returns a copy of ctx with no active span so child operations such
// as scheduler polling or queue bookkeeping do not record spans.
func Untraced(ctx context.Context) context.Context {
	return trace.ContextWithSpanContext(ctx, trace.SpanContext{})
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

// ContinueFromEnv returns ctx with the trace named by the process's TRACEPARENT
// and TRACESTATE environment variables as its remote parent, when ctx has no
// active span.
func ContinueFromEnv(ctx context.Context) context.Context {
	if trace.SpanContextFromContext(ctx).IsValid() {
		return ctx
	}
	carrier := propagation.MapCarrier{}
	for _, key := range []string{"traceparent", "tracestate"} {
		if value, ok := os.LookupEnv(strings.ToUpper(key)); ok && value != "" {
			carrier[key] = value
		}
	}
	if len(carrier) == 0 {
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

// Env returns TRACEPARENT and TRACESTATE environment entries for ctx's active
// span, or nil when ctx has no valid span.
func Env(ctx context.Context) []string {
	carrier := Carrier(ctx)
	if len(carrier) == 0 {
		return nil
	}
	env := make([]string, 0, len(carrier))
	for _, key := range []string{"traceparent", "tracestate"} {
		if value := carrier[key]; value != "" {
			env = append(env, strings.ToUpper(key)+"="+value)
		}
	}

	return env
}

// SetProviderMessageID attaches id as attrKey on ctx's active span when id is
// non-empty and the span is recording.
func SetProviderMessageID(ctx context.Context, attrKey, id string) {
	if id == "" {
		return
	}
	if span := trace.SpanFromContext(ctx); span.IsRecording() {
		span.SetAttributes(attribute.String(attrKey, id))
	}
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

// MethodAttributes returns the normalized HTTP method and its semantic
// convention attributes, including http.request.method_original when the
// method is non-standard.
func MethodAttributes(raw string) (string, []attribute.KeyValue) {
	normalized := Method(raw)
	if normalized == "_OTHER" && raw != "" {
		return normalized, []attribute.KeyValue{
			attribute.String("http.request.method", normalized),
			attribute.String("http.request.method_original", raw),
		}
	}

	return normalized, []attribute.KeyValue{
		attribute.String("http.request.method", normalized),
	}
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

type logEventKey struct{}

// AddLogEvent records record (along with any pre-attached attributes and active
// group prefix) as an event on ctx's active span, and returns a context marking
// that this record has been recorded so nested handlers do not duplicate it.
func AddLogEvent(ctx context.Context, record slog.Record, group string, pre []attribute.KeyValue) context.Context {
	if ctx.Value(logEventKey{}) != nil {
		return ctx
	}
	span := trace.SpanFromContext(ctx)
	if !span.IsRecording() {
		return ctx
	}
	attrs := make([]attribute.KeyValue, 0, 1+len(pre)+record.NumAttrs())
	attrs = append(attrs, attribute.String("level", record.Level.String()))
	attrs = append(attrs, pre...)
	record.Attrs(func(attr slog.Attr) bool {
		attrs = appendEventAttr(attrs, group, attr)
		return true
	})
	span.AddEvent(record.Message, trace.WithTimestamp(record.Time), trace.WithAttributes(attrs...))

	return context.WithValue(ctx, logEventKey{}, true)
}

// EventAttrs converts attrs to span event attributes under prefix, flattening
// groups using dot-separated keys.
func EventAttrs(prefix string, attrs ...slog.Attr) []attribute.KeyValue {
	out := make([]attribute.KeyValue, 0, len(attrs))
	for _, attr := range attrs {
		out = appendEventAttr(out, prefix, attr)
	}

	return out
}

// JoinGroup appends name to an existing dot-separated group prefix.
func JoinGroup(prefix, name string) string {
	if prefix == "" {
		return name
	}
	if name == "" {
		return prefix
	}

	return prefix + "." + name
}

func appendEventAttr(attrs []attribute.KeyValue, prefix string, attr slog.Attr) []attribute.KeyValue {
	attr.Value = attr.Value.Resolve()
	if attr.Equal(slog.Attr{}) {
		return attrs
	}
	if attr.Value.Kind() == slog.KindGroup {
		next := JoinGroup(prefix, attr.Key)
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
