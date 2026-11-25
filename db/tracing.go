package db

import (
	"cmp"
	"context"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/internal/telemetry"
)

// trace records a query that started at start as a span of ctx's span.
// The span has the query's SQL, with its placeholders, but not the values
// bound to them.
func (d *DB) trace(ctx context.Context, query string, start time.Time, err error) {
	tracer := telemetry.Child(ctx)
	if tracer == nil {
		return
	}
	operation := operationOf(query)
	_, span := tracer.Start(ctx, cmp.Or(operation, d.dialect.system()), trace.WithTimestamp(start), trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
		attribute.String("db.system.name", d.dialect.system()),
		attribute.String("db.operation.name", operation),
		attribute.String("db.query.text", query),
	))
	telemetry.End(span, d.wrap(query, err))
}

// operationOf returns the query's first keyword, such as SELECT.
func operationOf(query string) string {
	query = strings.TrimLeft(query, " \t\r\n(")
	end := strings.IndexFunc(query, func(r rune) bool { return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z') })
	if end < 0 {
		end = len(query)
	}

	return strings.ToUpper(query[:end])
}

// system returns the database's name in OpenTelemetry's db.system.name.
func (d Dialect) system() string {
	if d == Postgres {
		return "postgresql"
	}

	return d.String()
}
