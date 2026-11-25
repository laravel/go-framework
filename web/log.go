package web

import (
	"context"
	"log/slog"
	"slices"

	"go.laravel.com/internal/values"
)

// LogHandler returns a handler that adds what the context knows to every
// record logged with it: the request's ID, so one ID finds all of a
// request's log lines, the command, job, or scheduled task the record was
// written for, and the values added with package log. A record logged with
// a span's context, when the application exports traces, also becomes one
// of the span's events:
//
//	slog.InfoContext(r, "Order placed.", "order", order.ID)
//
// These attributes stay at the top of the record when the logger has a
// group.
func LogHandler(inner slog.Handler) slog.Handler {
	return logHandler{Handler: inner, ungrouped: inner}
}

// A logHandler remembers the handler it had before its first group and what
// came after, since a group would hold an attribute added to the record.
type logHandler struct {
	slog.Handler

	ungrouped slog.Handler
	grouped   []func(slog.Handler) slog.Handler
}

func (h logHandler) Handle(ctx context.Context, record slog.Record) error {
	addEvent(ctx, record)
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
// request's ID, the attributes of the work it runs for, and its values.
func contextAttrs(ctx context.Context) []slog.Attr {
	var attrs []slog.Attr
	if id := RequestID(ctx); id != "" {
		attrs = append(attrs, slog.String("request_id", id))
	}

	return slices.Concat(attrs, values.Entry(ctx), values.Logged(ctx))
}

func (h logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(h.grouped) == 0 {
		return LogHandler(h.Handler.WithAttrs(attrs))
	}

	return h.with(func(inner slog.Handler) slog.Handler { return inner.WithAttrs(attrs) })
}

func (h logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}

	return h.with(func(inner slog.Handler) slog.Handler { return inner.WithGroup(name) })
}

func (h logHandler) with(apply func(slog.Handler) slog.Handler) logHandler {
	return logHandler{Handler: apply(h.Handler), ungrouped: h.ungrouped, grouped: append(slices.Clip(h.grouped), apply)}
}
