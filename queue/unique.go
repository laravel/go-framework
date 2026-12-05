package queue

import "context"

func uniqueKey(job, id string) string {
	return "laravel:unique:" + job + ":" + id
}

func (q *Queue) claimUnique(ctx context.Context, p *payload, options Options) (claimed bool, err error) {
	if p.UniqueID == "" || options.UniqueFor <= 0 {
		return true, nil
	}
	lock := q.shared.cache.Lock(uniqueKey(p.Job, p.UniqueID), options.UniqueFor)
	claimed, err = lock.Acquire(ctx)
	if err != nil || !claimed {
		return false, err
	}
	p.UniqueOwner = lock.Owner()

	return true, nil
}

func (q *Queue) releaseUnique(ctx context.Context, p *payload) {
	if p.UniqueOwner == "" {
		return
	}
	if _, err := q.shared.cache.RestoreLock(uniqueKey(p.Job, p.UniqueID), p.UniqueOwner).Release(ctx); err != nil {
		q.shared.logger.WarnContext(ctx, "a unique job's key couldn't be released in the cache", "error", err)
	}
}
