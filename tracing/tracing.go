// Package tracing creates custom OpenTelemetry spans within your application's
// traces.
//
// When OTEL_EXPORTER_OTLP_ENDPOINT is set, Laravel exports traces automatically
// for HTTP requests, console commands, queued jobs, database queries, cache
// operations, and outgoing HTTP requests. Call [Start] to wrap a section of
// your own code in a span so traces show which operation triggered a slow query
// or external request:
//
//	ctx, span := tracing.Start(ctx, "PopularPosts", "user.id", user.ID)
//	defer span.End()
package tracing

import (
	"context"
	"fmt"
	"log/slog"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"go.laravel.com/internal/telemetry"
)

// Span is an active OpenTelemetry span returned by [Start].
type Span = trace.Span

// Start creates a new span with the given name and optional attributes,
// returning a derived context that carries it. The span becomes a child of any
// active span in ctx, such as a request, command, or job span. When ctx has no
// active span, such as inside a long-running command, Start begins a new trace.
// Database queries, cache operations, and outgoing HTTP requests that use the
// returned context are recorded as children of the new span.
//
// Attributes may be passed as alternating key-value pairs (like [slog]), as
// [slog.Attr] values, or as OpenTelemetry [attribute.KeyValue] values:
//
//	ctx, span := tracing.Start(ctx, "PopularPosts", "user.id", user.ID, "limit", 10)
//	defer span.End()
//
// Always call span.End when the operation finishes. If the application is not
// exporting traces, Start returns ctx unchanged and a no-op span that records
// nothing.
func Start(ctx context.Context, name string, args ...any) (context.Context, Span) {
	tracer := telemetry.Tracer(ctx)
	if tracer == nil {
		return ctx, noop.Span{}
	}

	attrs := parseAttrs(args)
	if len(attrs) == 0 {
		return tracer.Start(ctx, name)
	}

	return tracer.Start(ctx, name, trace.WithAttributes(attrs...))
}

func parseAttrs(args []any) []attribute.KeyValue {
	if len(args) == 0 {
		return nil
	}
	attrs := make([]attribute.KeyValue, 0, len(args))
	for i := 0; i < len(args); {
		switch a := args[i].(type) {
		case attribute.KeyValue:
			attrs = append(attrs, a)
			i++
		case slog.Attr:
			attrs = append(attrs, toAttribute(a.Key, a.Value.Any()))
			i++
		case string:
			if i+1 < len(args) {
				attrs = append(attrs, toAttribute(a, args[i+1]))
				i += 2
			} else {
				attrs = append(attrs, attribute.String("!BADKEY", a))
				i++
			}
		default:
			attrs = append(attrs, attribute.String("!BADKEY", fmt.Sprint(a)))
			i++
		}
	}

	return attrs
}

func toAttribute(key string, value any) attribute.KeyValue {
	switch v := value.(type) {
	case string:
		return attribute.String(key, v)
	case bool:
		return attribute.Bool(key, v)
	case int:
		return attribute.Int(key, v)
	case int64:
		return attribute.Int64(key, v)
	case int32:
		return attribute.Int64(key, int64(v))
	case int16:
		return attribute.Int64(key, int64(v))
	case int8:
		return attribute.Int64(key, int64(v))
	case uint:
		return attribute.Int64(key, int64(v))
	case uint64:
		return attribute.Int64(key, int64(v))
	case uint32:
		return attribute.Int64(key, int64(v))
	case uint16:
		return attribute.Int64(key, int64(v))
	case uint8:
		return attribute.Int64(key, int64(v))
	case float64:
		return attribute.Float64(key, v)
	case float32:
		return attribute.Float64(key, float64(v))
	case []string:
		return attribute.StringSlice(key, v)
	case []int:
		return attribute.IntSlice(key, v)
	case []int64:
		return attribute.Int64Slice(key, v)
	case []float64:
		return attribute.Float64Slice(key, v)
	case []bool:
		return attribute.BoolSlice(key, v)
	case fmt.Stringer:
		return attribute.String(key, v.String())
	default:
		return attribute.String(key, fmt.Sprint(v))
	}
}
