package web

import (
	"context"
	"log/slog"
	"slices"

	"go.opentelemetry.io/otel/attribute"

	"go.laravel.com/internal/cloud"
	"go.laravel.com/internal/telemetry"
	"go.laravel.com/internal/values"
)

// LogHandler wraps inner so every log record automatically includes context
// attributes: the request ID from [RequestID], the active command, job, or
// scheduled task metadata, and shared log context values. When tracing is
// enabled and ctx carries a recording span, LogHandler also attaches each log
// record as a span event:
//
//	slog.InfoContext(r, "Order placed.", "order", order.ID)
//
// Context attributes are always placed at the top level of the record, even
// when inner has nested groups via WithGroup.
func LogHandler(inner slog.Handler) slog.Handler {
	return logHandler{Handler: inner, ungrouped: inner}
}

// A logHandler remembers the handler it had before its first group and what
// came after, since a group would hold an attribute added to the record.
type logHandler struct {
	slog.Handler

	ungrouped  slog.Handler
	grouped    []func(slog.Handler) slog.Handler
	eventGroup string
	eventAttrs []attribute.KeyValue
}

func (h logHandler) Handle(ctx context.Context, record slog.Record) error {
	ctx = telemetry.AddLogEvent(ctx, record, h.eventGroup, h.eventAttrs)
	attrs := contextAttrs(ctx)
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

// contextAttrs returns the attributes that ctx adds to each record: the
// request's ID, Laravel Cloud's Cloud-Request-ID when present, the attributes
// of the work it runs for, and its values.
func contextAttrs(ctx context.Context) []slog.Attr {
	var attrs []slog.Attr
	if id := RequestID(ctx); id != "" {
		attrs = append(attrs, slog.String("request_id", id))
	}
	if id := cloud.RequestID(ctx); id != "" {
		attrs = append(attrs, slog.String("cloud_request_id", id))
	}

	return slices.Concat(attrs, values.Entry(ctx), values.Logged(ctx))
}

func (h logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	eventAttrs := append(slices.Clip(h.eventAttrs), telemetry.EventAttrs(h.eventGroup, attrs...)...)
	if len(h.grouped) == 0 {
		inner := h.Handler.WithAttrs(attrs)
		return logHandler{Handler: inner, ungrouped: inner, eventGroup: h.eventGroup, eventAttrs: eventAttrs}
	}

	next := h.with(func(inner slog.Handler) slog.Handler { return inner.WithAttrs(attrs) })
	next.eventAttrs = eventAttrs

	return next
}

func (h logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}

	next := h.with(func(inner slog.Handler) slog.Handler { return inner.WithGroup(name) })
	next.eventGroup = telemetry.JoinGroup(h.eventGroup, name)

	return next
}

func (h logHandler) with(apply func(slog.Handler) slog.Handler) logHandler {
	return logHandler{
		Handler:    apply(h.Handler),
		ungrouped:  h.ungrouped,
		grouped:    append(slices.Clip(h.grouped), apply),
		eventGroup: h.eventGroup,
		eventAttrs: h.eventAttrs,
	}
}
