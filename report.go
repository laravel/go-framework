package laravel

import (
	"context"

	"go.laravel.com/internal/scope"
)

// Report reports err without failing the work in progress, for code that
// has a context rather than a request, such as a job, a command, or a
// function that both call:
//
//	if err := search.Index(ctx, post); err != nil {
//		laravel.Report(ctx, fmt.Errorf("indexing post %d: %w", post.ID, err))
//	}
//
// It treats err as a server error that a handler returned: it logs err and
// passes it to the application's Errors.Report hook, and skips an error a
// handler's failure wouldn't report, such as a 404. During a request, it
// reports as r.Report does. Report panics when ctx doesn't carry the
// application, such as context.Background().
func Report(ctx context.Context, err error) {
	scope.Get[interface {
		Report(ctx context.Context, err error)
	}](ctx, "laravel.Report").Report(ctx, err)
}
