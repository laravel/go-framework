// Package cause builds the error that work returns when its context ends.
package cause

import (
	"context"
	"errors"
)

// Of returns the error for work stopped because ctx ended. It matches both
// ctx.Err() and context.Cause(ctx) with errors.Is, so a caller checking for
// context.Canceled still matches when the context ended with a cause, such as
// a route's timeout, and its message is the cause's. It returns nil while ctx
// hasn't ended.
func Of(ctx context.Context) error {
	err, cause := ctx.Err(), context.Cause(ctx)
	if errors.Is(cause, err) {
		return cause
	}

	return &ended{err: err, cause: cause}
}

type ended struct {
	err, cause error
}

func (e *ended) Error() string { return e.cause.Error() }

func (e *ended) Unwrap() []error { return []error{e.err, e.cause} }
