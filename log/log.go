// Package log attaches contextual key-value pairs to a [context.Context] so
// every log entry written with that context includes them. Values attached with
// [With] also propagate into queued jobs dispatched from the context and into
// error reports recorded during the request:
//
//	func IdentifyTenant(r *web.Request, next web.Next) *web.Response {
//		tenant, _, _ := strings.Cut(r.Host, ".")
//
//		return next(r.WithContext(log.With(r, "tenant", tenant)))
//	}
//
// Use [WithHidden] and [Hidden] for values that should travel into queued jobs
// without appearing in log output. Remove values with [Without] or
// [WithoutHidden], and inspect logged attributes with [Value] and [Attrs].
//
// Because context values are immutable, adding or removing attributes returns a
// derived context, just like [context.WithValue]. The application's logger
// reads these attributes automatically through [web.LogHandler].
//
// [web.LogHandler]: https://pkg.go.dev/go.laravel.com/web#LogHandler
package log

import (
	"context"
	"log/slog"
	"slices"

	"go.laravel.com/internal/values"
)

// With returns a copy of ctx carrying the given logging attributes so every log
// line written with that context includes them. Pass alternating key-value
// pairs or [slog.Attr] values, matching [slog.Logger.With]:
//
//	ctx = log.With(ctx, "tenant", tenant.Slug, "plan", tenant.Plan)
//
// If ctx already carries a key, the new value replaces it. Queued jobs
// dispatched from ctx receive these values serialized as JSON. Values that JSON
// cannot represent natively, such as a time.Duration or an error, are preserved
// as their text representation.
func With(ctx context.Context, args ...any) context.Context {
	return values.WithLogged(ctx, slog.Group("", args...).Value.Group()...)
}

// Without returns a copy of ctx with the named keys removed from its logging
// attributes so subsequent log lines omit them.
func Without(ctx context.Context, keys ...string) context.Context {
	return values.WithoutLogged(ctx, keys...)
}

// Value returns the logged attribute value stored in ctx for key, along with a
// boolean reporting whether the key is present:
//
//	if tenant, ok := log.Value(ctx, "tenant"); ok {
//		slug := tenant.String()
//	}
//
// Inside a queued job, values reflect their JSON-decoded types: string, int64
// for whole numbers (or uint64 when too large for int64), float64, bool, []any,
// or an [slog.KindGroup] for objects.
func Value(ctx context.Context, key string) (slog.Value, bool) {
	logged := values.Logged(ctx)
	at := slices.IndexFunc(logged, func(attr slog.Attr) bool { return attr.Key == key })
	if at < 0 {
		return slog.Value{}, false
	}

	return logged[at].Value, true
}

// Attrs returns a copy of every logged attribute carried by ctx in the order
// they were added, excluding hidden values. Use it when forwarding request
// metadata to an external error tracker or custom logger.
func Attrs(ctx context.Context) []slog.Attr {
	return slices.Clone(values.Logged(ctx))
}

// WithHidden returns a copy of ctx carrying a hidden value under key. Hidden
// values are omitted from log output, but they still propagate as JSON into
// queued jobs dispatched from ctx:
//
//	ctx = log.WithHidden(ctx, "impersonator", admin.ID)
//
// For values that only stay within the current process, use [context.WithValue]
// instead.
func WithHidden(ctx context.Context, key string, value any) context.Context {
	return values.WithHidden(ctx, key, value)
}

// Hidden retrieves the hidden value stored in ctx under key as type T, along
// with a boolean reporting whether a convertible value is present:
//
//	impersonator, ok := log.Hidden[int64](ctx, "impersonator")
//
// If the stored value is not already of type T, Hidden converts it through JSON
// so an int added during a request reads back consistently as an int64 in both
// the request and any queued jobs it dispatches.
func Hidden[T any](ctx context.Context, key string) (T, bool) {
	return values.Hidden[T](ctx, key)
}

// WithoutHidden returns a copy of ctx with the named keys removed from its
// hidden values.
func WithoutHidden(ctx context.Context, keys ...string) context.Context {
	return values.WithoutHidden(ctx, keys...)
}
