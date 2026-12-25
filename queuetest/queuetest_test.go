package queuetest_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
	"go.laravel.com/queue"
	"go.laravel.com/queuetest"
)

type recorder struct {
	testing.TB
	failures []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func (r *recorder) assertFailures(want ...string) {
	r.Helper()
	if len(r.failures) != len(want) {
		r.Fatalf("the failures are %q, want %d", r.failures, len(want))
	}
	for i, text := range want {
		if !strings.Contains(r.failures[i], text) {
			r.TB.Errorf("failure %d is %q, want it to contain %q", i, r.failures[i], text)
		}
	}
}

type shipOrder struct{}

type sendReceipt struct{}

type renamedJob struct{}

func (renamedJob) JobName() string { return "billing.charge" }

func TestFailuresNameJobsByTheirJobName(t *testing.T) {
	failing := &recorder{TB: t}
	fake := queuetest.New(laraveltest.New(failing, laravel.Options{}))
	fake.Record(queue.Pushed{Job: renamedJob{}})

	fake.AssertNothingPushed()

	failing.assertFailures("Dispatched: [billing.charge]")
}

func TestChainAndBatchAssertions(t *testing.T) {
	failing := &recorder{TB: t}
	fake := queuetest.New(laraveltest.New(failing, laravel.Options{}))
	fake.Record(queue.Pushed{Job: shipOrder{}, Chain: []any{sendReceipt{}}})
	fake.Record(queue.Pushed{Job: sendReceipt{}})
	fake.RecordBatch(queue.Batched{Name: "Import"})
	fake.RecordBatch(queue.Batched{Name: "Export"})

	fake.AssertPushedWithoutChain[sendReceipt]()
	fake.AssertBatchCount(2)
	fake.AssertPushedWithoutChain[shipOrder]()
	fake.AssertBatchCount(1)

	failing.assertFailures(
		"expected a queuetest_test.shipOrder without a chain, but it was dispatched with [queuetest_test.sendReceipt]",
		"expected 1 batches to be dispatched, but 2 were",
	)
}

type chainingJob struct{}

func (chainingJob) Handle(ctx context.Context) error {
	queue.AttemptOf(ctx).AppendToChain(sendReceipt{})
	return nil
}

func (sendReceipt) Handle(context.Context) error { return nil }

func TestAssertChainedNamesTheJobsTheAttemptChained(t *testing.T) {
	failing := &recorder{TB: t}
	client := laraveltest.New(failing, laravel.Options{Jobs: []any{chainingJob{}, sendReceipt{}}})

	client.Attempt(chainingJob{}).AssertChained(sendReceipt{})
	client.Attempt(chainingJob{}).AssertChained(shipOrder{})

	failing.assertFailures("expected the job to chain [queuetest_test.shipOrder], but it chained [queuetest_test.sendReceipt]")
}

type statusJob struct {
	Status string
}

func TestBatchedJobAssertions(t *testing.T) {
	failing := &recorder{TB: t}
	fake := queuetest.New(laraveltest.New(failing, laravel.Options{}))

	fake.AssertBatchedJobTimes[statusJob](0)

	fake.Record(queue.Pushed{Job: statusJob{Status: "pushed"}})
	fake.RecordBatch(queue.Batched{
		Name: "Import",
		Jobs: []any{
			[]any{statusJob{Status: "pending"}, statusJob{Status: "complete"}},
			statusJob{Status: "failed"},
			renamedJob{},
		},
	})
	fake.RecordBatch(queue.Batched{
		Name: "FollowUp",
		Jobs: []any{statusJob{Status: "queued"}},
	})

	got := fake.BatchedJobs[statusJob]()
	wantJobs := []statusJob{
		{Status: "pending"},
		{Status: "complete"},
		{Status: "failed"},
		{Status: "queued"},
	}
	if !slices.Equal(got, wantJobs) {
		t.Fatalf("BatchedJobs returned %+v, want %+v", got, wantJobs)
	}

	fake.AssertBatchedJob[statusJob]()
	fake.AssertBatchedJobTimes[statusJob](4)
	fake.AssertBatchedJobTimes[shipOrder](0)
	fake.AssertBatchedJob(
		func(job statusJob) bool { return job.Status != "" },
		func(job statusJob) bool { return job.Status == "queued" },
	)

	failing.assertFailures()

	fake.AssertBatchedJob[shipOrder]()
	fake.AssertBatchedJob(
		func(job statusJob) bool { return job.Status == "complete" },
		func(job statusJob) bool { return job.Status == "queued" },
	)
	fake.AssertBatchedJob(func(job statusJob) bool { return job.Status == "pushed" })
	fake.AssertBatchedJobTimes[statusJob](2)

	failing.assertFailures(
		"expected a queuetest_test.shipOrder to be batched, but it wasn't. Batched: [queuetest_test.statusJob queuetest_test.statusJob queuetest_test.statusJob billing.charge queuetest_test.statusJob]",
		"expected a queuetest_test.statusJob that matches, but none of the 4 batched matches",
		"expected a queuetest_test.statusJob that matches, but none of the 4 batched matches",
		"expected queuetest_test.statusJob to be batched 2 times, but it was batched 4",
	)
}
