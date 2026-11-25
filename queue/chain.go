package queue

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"go.laravel.com/db"
)

// A Chain is a list of jobs that run one after another. Each job is
// dispatched only after the one before it succeeds, so if one fails for
// good, the rest don't run. A job that releases itself holds up the chain
// until it runs again and succeeds, and a job that deletes itself lets the
// chain continue. Build one with [NewChain] or [Queue.Chain].
type Chain struct {
	q     *Queue
	steps []any
	catch []any
}

// Chain returns a chain of the jobs, in order, on q, as [NewChain] does on
// the application's queue. The queue's connection, queue, and message
// group, when it names them, apply to every job in the chain, and its delay
// and deduplication ID to the first.
func (q *Queue) Chain(jobs ...any) *Chain {
	return &Chain{q: q, steps: jobs}
}

// Then returns a copy of the chain with jobs added at its end.
func (c *Chain) Then(jobs ...any) *Chain {
	copied := *c
	copied.steps = append(append([]any(nil), c.steps...), jobs...)

	return &copied
}

// Catch returns a copy of the chain that calls the callbacks when one of
// its jobs fails for good. A callback is a value of a type with a method
// Catch(ctx context.Context, err error) error, listed in
// laravel.Options.Jobs. A callback that also takes a *queue.Batch, as a
// batch's may, receives nil. The worker calls it straight away, before the
// failed job's Failed method, and logs its error without retrying it.
func (c *Chain) Catch(callbacks ...any) *Chain {
	copied := *c
	copied.catch = append(append([]any(nil), c.catch...), callbacks...)

	return &copied
}

// Dispatch dispatches the chain's first step, and returns its ID, or ""
// when the first step is a batch.
func (c *Chain) Dispatch(ctx context.Context) (JobID, error) {
	q := c.q.in(ctx, "a queue.NewChain dispatch")
	built, err := c.build(q)
	if err != nil {
		return "", err
	}
	if len(built.Jobs) == 0 {
		return "", nil
	}
	var id JobID
	if first := built.Jobs[0]; first.Job != nil {
		id = first.Job.ID
	} else if err := q.deduplicates(len(first.Batch.Jobs)); err != nil {
		return "", err
	}

	return id, db.AfterCommit(ctx, func(ctx context.Context) error {
		return q.dispatchChain(ctx, built, "", q.delayAt(ctx))
	})
}

// build encodes the chain on q, which is c.q bound to a queue.
func (c *Chain) build(q *Queue) (chain, error) {
	links, err := q.links(c.steps)
	if err != nil {
		return chain{}, err
	}
	built := chain{Jobs: links, Connection: q.connection, Queue: q.queue, Group: q.group}
	for _, callback := range c.catch {
		e, err := q.encodeCallback(callback)
		if err != nil {
			return chain{}, err
		}
		built.Catch = append(built.Catch, e)
	}

	return built, nil
}

// links encodes a chain's steps: jobs and batches.
func (q *Queue) links(steps []any) ([]link, error) {
	links := make([]link, 0, len(steps))
	for _, step := range steps {
		switch step := step.(type) {
		case *PendingBatch:
			spec, err := step.build(q.adopt(step.q))
			if err != nil {
				return nil, err
			}
			links = append(links, link{Batch: spec})
		case *Chain:
			return nil, fmt.Errorf("queue: a chain can't hold another chain: add its jobs with Then")
		default:
			e, _, err := q.encode(step)
			if err != nil {
				return nil, err
			}
			links = append(links, link{Job: &e})
		}
	}

	return links, nil
}

// members encodes a batch's jobs: each job is a chain of one, and a chain
// keeps its steps.
func (q *Queue) members(jobs []any) ([]chain, error) {
	members := make([]chain, 0, len(jobs))
	for _, job := range jobs {
		if c, ok := job.(*Chain); ok {
			built, err := c.build(q.adopt(c.q))
			if err != nil {
				return nil, err
			}
			members = append(members, built)
			continue
		}
		links, err := q.links([]any{job})
		if err != nil {
			return nil, err
		}
		members = append(members, chain{Jobs: links})
	}

	return members, nil
}

// dispatchChain dispatches c's first step, holding the rest of c, as a
// member of batch when batch isn't "".
func (q *Queue) dispatchChain(ctx context.Context, c chain, batch BatchID, delay time.Duration) error {
	if len(c.Jobs) == 0 {
		return nil
	}
	first, rest := c.Jobs[0], c
	rest.Jobs = c.Jobs[1:]

	if first.Batch != nil {
		spec := *first.Batch
		spec.Group = cmp.Or(spec.Group, c.Group)
		spec.Options.Next = &rest

		return q.dispatchBatch(ctx, &spec)
	}

	p := q.payload(ctx, *first.Job)
	p.Chain, p.Batch, p.Group = rest, batch, c.Group
	options := q.options(first.Job.Job, first.Job.Data)
	connection, queue := q.routeTo(c.Connection, cmp.Or(c.Queue, options.Queue))

	return q.send(ctx, routed{p: p, value: first.Job.value, options: options, connection: connection, queue: queue}, delay)
}
