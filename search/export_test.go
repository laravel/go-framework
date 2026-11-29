package search

import "context"

// SyncJobOf returns the queued sync of the row of the model named model
// with key, and the name of the row's lock.
func SyncJobOf(ctx context.Context, model string, key any) (any, string) {
	ix, err := from(ctx, "SyncJobOf").lookup(model)
	if err != nil {
		panic(err)
	}
	job, err := newSyncJob(ix, []any{key})
	if err != nil {
		panic(err)
	}

	return job, ix.lockName(key)
}

// UseEngine puts engine in place of the application's search engine.
func UseEngine(ctx context.Context, engine Engine) {
	from(ctx, "UseEngine").configured = engine
}
