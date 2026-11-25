package sms

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/internal/telemetry"
)

// startSend starts the sms.send span of a message that the sender named
// name sends, or returns a nil span when ctx has no span to be its parent.
// The span carries the message's ID, never its number or text.
func startSend(ctx context.Context, name string, sender Sender, message Message) (context.Context, trace.Span) {
	tracer := telemetry.Child(ctx)
	if tracer == nil {
		return ctx, nil
	}

	return tracer.Start(ctx, "sms.send", trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
		attribute.String("sms.sender", name),
		attribute.String("sms.driver", driverName(sender)),
		attribute.String("sms.message.id", message.ID),
	))
}

// driverName names a sender for its span: log or telnyx for this package's
// senders, and the package's name for another's.
func driverName(sender Sender) string {
	switch sender.(type) {
	case LogSender, *LogSender:
		return "log"
	case Telnyx, *Telnyx:
		return "telnyx"
	}

	return telemetry.Provider(sender)
}
