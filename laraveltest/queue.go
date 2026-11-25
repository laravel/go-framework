package laraveltest

import "go.laravel.com/queuetest"

// Attempt runs one attempt of job on the application under test, through
// its middleware, as a worker would, and returns how it ended, as
// queuetest.Attempt does. The job reaches the application's services and,
// with [RefreshDatabase], the client's transaction:
//
//	client.Attempt(jobs.ProcessPodcast{PodcastID: podcast.ID}).AssertReleasedAfter(30 * time.Second)
//
// A queued listener's job runs the same way.
func (c *Client) Attempt(job any, options ...queuetest.AttemptOption) *queuetest.Result {
	c.t.Helper()

	return queuetest.Attempt(c.t, c.Context(), job, options...)
}
