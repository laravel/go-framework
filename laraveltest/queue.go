package laraveltest

import (
	"go.laravel.com/queue"
	"go.laravel.com/queuetest"
)

// Attempt executes a single attempt of job against the test application,
// running through its middleware just as a worker would, and returns a
// [*queuetest.Result] matching [queuetest.Attempt]. The job has access to the
// application's services and, under [RefreshDatabase], shares the client's
// database transaction:
//
//	client.Attempt(jobs.ProcessPodcast{PodcastID: podcast.ID}).AssertReleasedAfter(30 * time.Second)
//
// Queued event listeners can be tested the same way.
func (c *Client) Attempt(job queue.Job, options ...queuetest.AttemptOption) *queuetest.Result {
	c.t.Helper()

	return queuetest.Attempt(c.t, c.Context(), job, options...)
}
