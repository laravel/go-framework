package laravel

import (
	"context"

	"go.laravel.com/internal/scope"
)

// Report records err without aborting the current operation. Use it from code
// that holds a context rather than a request, such as a job, command, or
// shared service:
//
//	if err := search.Index(ctx, post); err != nil {
//		laravel.Report(ctx, fmt.Errorf("indexing post %d: %w", post.ID, err))
//	}
//
// Report logs err and invokes the Report hook configured in [Options.Errors],
// skipping errors that handlers do not report (such as 404 responses). When
// called during an HTTP request, it behaves identically to r.Report. Report
// panics when ctx does not carry an application scope, such as
// [context.Background].
func Report(ctx context.Context, err error) {
	scope.Get[interface {
		Report(ctx context.Context, err error)
	}](ctx, "laravel.Report").Report(ctx, err)
}
