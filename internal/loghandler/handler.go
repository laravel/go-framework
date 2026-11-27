// Package loghandler wraps an [slog.Handler] to attach context attributes
// (trace and span IDs, request IDs, active work tags, and log.With values) at
// the top level of every log record, even when WithGroup is active.
package loghandler

import (
	"context"
	"log/slog"
	"slices"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/internal/cloud"
	"go.laravel.com/internal/telemetry"
	"go.laravel.com/internal/values"
)

type requestIDKey struct{}

// WithRequestID returns a copy of ctx carrying the HTTP request ID.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestID returns the HTTP request ID carried by ctx, or "".
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)

	return id
}

// Options configures how [New] enriches log records from context.
type Options struct {
	// GroupContext nests log.With values under a "context" group instead of
	// placing them flat at the top level.
	GroupContext bool
	// TraceIDs attaches trace_id and span_id when ctx carries a valid span.
	TraceIDs bool
	// SpanEvents attaches each handled record as an event on ctx's active span.
	SpanEvents bool
}

// New wraps inner so every log record includes context attributes at the top
// level, even when inner has nested groups via WithGroup.
func New(inner slog.Handler, options Options) slog.Handler {
	return handler{Handler: inner, ungrouped: inner, options: options}
}

// handler remembers the handler it had before its first group and replays
// subsequent WithAttrs and WithGroup calls after attaching context attributes,
// so context attributes stay at the top level.
type handler struct {
	slog.Handler

	ungrouped  slog.Handler
	grouped    []func(slog.Handler) slog.Handler
	options    Options
	eventGroup string
	eventAttrs []attribute.KeyValue
}

func (h handler) Handle(ctx context.Context, record slog.Record) error {
	if h.options.SpanEvents {
		ctx = telemetry.AddLogEvent(ctx, record, h.eventGroup, h.eventAttrs)
	}
	attrs := h.contextAttrs(ctx)
	switch {
	case len(attrs) == 0:
		return h.Handler.Handle(ctx, record)
	case len(h.grouped) == 0:
		record = record.Clone()
		record.AddAttrs(attrs...)

		return h.Handler.Handle(ctx, record)
	}

	inner := h.ungrouped.WithAttrs(attrs)
	for _, apply := range h.grouped {
		inner = apply(inner)
	}

	return inner.Handle(ctx, record)
}

func (h handler) contextAttrs(ctx context.Context) []slog.Attr {
	var attrs []slog.Attr
	if h.options.TraceIDs {
		if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
			attrs = append(attrs,
				slog.String("trace_id", sc.TraceID().String()),
				slog.String("span_id", sc.SpanID().String()),
			)
		}
	}
	if id := RequestID(ctx); id != "" {
		attrs = append(attrs, slog.String("request_id", id))
	}
	if id := cloud.RequestID(ctx); id != "" {
		attrs = append(attrs, slog.String("cloud_request_id", id))
	}
	attrs = append(attrs, values.Entry(ctx)...)
	if logged := values.Logged(ctx); len(logged) > 0 {
		if h.options.GroupContext {
			attrs = append(attrs, slog.GroupAttrs("context", logged...))
		} else {
			attrs = append(attrs, logged...)
		}
	}

	return attrs
}

func (h handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	eventAttrs := h.eventAttrs
	if h.options.SpanEvents {
		eventAttrs = append(slices.Clip(h.eventAttrs), telemetry.EventAttrs(h.eventGroup, attrs...)...)
	}
	if len(h.grouped) == 0 {
		inner := h.Handler.WithAttrs(attrs)
		return handler{
			Handler:    inner,
			ungrouped:  inner,
			options:    h.options,
			eventGroup: h.eventGroup,
			eventAttrs: eventAttrs,
		}
	}

	next := h.with(func(inner slog.Handler) slog.Handler { return inner.WithAttrs(attrs) })
	next.eventAttrs = eventAttrs

	return next
}

func (h handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}

	next := h.with(func(inner slog.Handler) slog.Handler { return inner.WithGroup(name) })
	if h.options.SpanEvents {
		next.eventGroup = telemetry.JoinGroup(h.eventGroup, name)
	}

	return next
}

func (h handler) with(apply func(slog.Handler) slog.Handler) handler {
	return handler{
		Handler:    apply(h.Handler),
		ungrouped:  h.ungrouped,
		grouped:    append(slices.Clip(h.grouped), apply),
		options:    h.options,
		eventGroup: h.eventGroup,
		eventAttrs: h.eventAttrs,
	}
}
