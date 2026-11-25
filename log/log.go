// Package log adds values to a context that every log line written with it
// carries, such as the tenant a request is for. The values also cross into
// the queued jobs that the context dispatches, and into the error reports
// of a request that carries them:
//
//	func IdentifyTenant(r *web.Request, next web.Next) *web.Response {
//		tenant, _, _ := strings.Cut(r.Host, ".")
//
//		return next(r.WithContext(log.With(r, "tenant", tenant)))
//	}
//
// Hidden values cross into jobs too, but stay out of the log lines.
//
// A context's values are part of the context, so adding one returns a new
// context, as [context.WithValue] does. The values reach the log lines of
// the application's logger, which [web.LogHandler] wraps.
//
// [web.LogHandler]: https://pkg.go.dev/go.laravel.com/web#LogHandler
package log

import (
	"context"
	"log/slog"
	"slices"

	"go.laravel.com/internal/values"
)

// With returns a copy of ctx that carries the values, which every line
// logged with it shows. The arguments are keys and values, or [slog.Attr]
// values, as [slog.Logger.With] takes them:
//
//	ctx = log.With(ctx, "tenant", tenant.Slug, "plan", tenant.Plan)
//
// A key that ctx already carries takes the new value. A queued job that
// the context dispatches carries the values as JSON. A value that JSON
// can't hold, such as a time.Duration or an error, reaches the job as its
// text.
func With(ctx context.Context, args ...any) context.Context {
	return values.WithLogged(ctx, slog.Group("", args...).Value.Group()...)
}

// Without returns a copy of ctx without the values of the keys, so lines
// logged with it don't show them.
func Without(ctx context.Context, keys ...string) context.Context {
	return values.WithoutLogged(ctx, keys...)
}

// Value returns the value that ctx carries for key, and whether it carries
// one:
//
//	if tenant, ok := log.Value(ctx, "tenant"); ok {
//		slug := tenant.String()
//	}
//
// In a queued job, a value is what it became as JSON: a string, an int64
// for a whole number, or a uint64 for one too large for an int64, a
// float64, a bool, a []any, or a group for an object.
func Value(ctx context.Context, key string) (slog.Value, bool) {
	logged := values.Logged(ctx)
	at := slices.IndexFunc(logged, func(attr slog.Attr) bool { return attr.Key == key })
	if at < 0 {
		return slog.Value{}, false
	}

	return logged[at].Value, true
}

// Attrs returns every value that ctx carries for its log lines, in the
// order they were added, such as for an error tracker's tags. It leaves out
// the hidden values.
func Attrs(ctx context.Context) []slog.Attr {
	return slices.Clone(values.Logged(ctx))
}

// WithHidden returns a copy of ctx that carries value for key, out of its
// log lines, such as an ID that your own code reads in a queued job:
//
//	ctx = log.WithHidden(ctx, "impersonator", admin.ID)
//
// Code in the same process may give its values to the code it calls with
// [context.WithValue] instead. A hidden value is for one that must also
// reach the jobs the context dispatches, which carry it as JSON.
func WithHidden(ctx context.Context, key string, value any) context.Context {
	return values.WithHidden(ctx, key, value)
}

// Hidden returns the hidden value that ctx carries for key as a T, and
// whether it carries one that converts to a T:
//
//	impersonator, ok := log.Hidden[int64](ctx, "impersonator")
//
// A value that isn't a T converts through its JSON, as it does in a queued
// job, so an int that a request added reads as an int64 in the request and
// in its jobs alike.
func Hidden[T any](ctx context.Context, key string) (T, bool) {
	return values.Hidden[T](ctx, key)
}

// WithoutHidden returns a copy of ctx without the hidden values of the
// keys.
func WithoutHidden(ctx context.Context, keys ...string) context.Context {
	return values.WithoutHidden(ctx, keys...)
}
