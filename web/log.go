package web

import (
	"log/slog"

	"go.laravel.com/internal/loghandler"
)

// LogHandler wraps inner so every log record automatically includes context
// attributes: the active trace and span IDs when tracing is enabled, the
// request ID from [RequestID], the active command, job, or scheduled task
// metadata, and shared log context values. When tracing is enabled and ctx
// carries a recording span, LogHandler also attaches each log record as a
// span event:
//
//	slog.InfoContext(r, "Order placed.", "order", order.ID)
//
// Context attributes are always placed at the top level of the record, even
// when inner has nested groups via WithGroup.
func LogHandler(inner slog.Handler) slog.Handler {
	return loghandler.New(inner, loghandler.Options{
		TraceIDs:   true,
		SpanEvents: true,
	})
}
