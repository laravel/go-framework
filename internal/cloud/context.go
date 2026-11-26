package cloud

import "context"

type requestKey struct{}

// WithRequestID returns ctx serving the request that Laravel Cloud's proxy
// gave id in its Cloud-Request-ID header.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestKey{}, id)
}

// RequestID returns the Cloud-Request-ID of the request ctx serves, or "".
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestKey{}).(string)

	return id
}
