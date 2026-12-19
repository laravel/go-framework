package queuetest_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
	"go.laravel.com/queue"
	"go.laravel.com/queuetest"
)

// recorder is a testing.TB that keeps the failures reported to it.
type recorder struct {
	testing.TB
	failures []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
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

	if len(failing.failures) != 1 || !strings.Contains(failing.failures[0], "Dispatched: [billing.charge]") {
		t.Errorf("the failures are %q, want one that lists billing.charge", failing.failures)
	}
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

	want := []string{
		"expected a queuetest_test.shipOrder without a chain, but it was dispatched with [queuetest_test.sendReceipt]",
		"expected 1 batches to be dispatched, but 2 were",
	}
	if len(failing.failures) != len(want) {
		t.Fatalf("the failures are %q, want %d", failing.failures, len(want))
	}
	for i, text := range want {
		if !strings.Contains(failing.failures[i], text) {
			t.Errorf("failure %d is %q, want it to contain %q", i, failing.failures[i], text)
		}
	}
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

	if len(failing.failures) != 1 || !strings.Contains(failing.failures[0], "expected the job to chain [queuetest_test.shipOrder], but it chained [queuetest_test.sendReceipt]") {
		t.Errorf("the failures are %q, want one for the wrong chain", failing.failures)
	}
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
	if len(got) != len(wantJobs) {
		t.Fatalf("BatchedJobs returned %+v, want %+v", got, wantJobs)
	}
	for i := range wantJobs {
		if got[i] != wantJobs[i] {
			t.Errorf("BatchedJobs[%d] = %+v, want %+v", i, got[i], wantJobs[i])
		}
	}

	fake.AssertBatchedJob[statusJob]()
	fake.AssertBatchedJobTimes[statusJob](4)
	fake.AssertBatchedJobTimes[shipOrder](0)
	fake.AssertBatchedJob(func(job statusJob) bool { return job.Status == "complete" })
	fake.AssertBatchedJob(
		func(job statusJob) bool { return job.Status != "" },
		func(job statusJob) bool { return job.Status == "queued" },
	)

	if len(failing.failures) != 0 {
		t.Fatalf("unexpected failures: %q", failing.failures)
	}

	fake.AssertBatchedJob[shipOrder]()
	fake.AssertBatchedJob(func(job statusJob) bool { return job.Status == "cancelled" })
	fake.AssertBatchedJob(func(job statusJob) bool { return job.Status == "pushed" })
	fake.AssertBatchedJobTimes[statusJob](2)

	want := []string{
		"expected a queuetest_test.shipOrder to be batched, but it wasn't. Batched: [queuetest_test.statusJob queuetest_test.statusJob queuetest_test.statusJob billing.charge queuetest_test.statusJob]",
		"expected a queuetest_test.statusJob that matches, but none of the 4 batched matches",
		"expected a queuetest_test.statusJob that matches, but none of the 4 batched matches",
		"expected queuetest_test.statusJob to be batched 2 times, but it was batched 4",
	}
	if len(failing.failures) != len(want) {
		t.Fatalf("the failures are %q, want %d", failing.failures, len(want))
	}
	for i, text := range want {
		if !strings.Contains(failing.failures[i], text) {
			t.Errorf("failure %d is %q, want it to contain %q", i, failing.failures[i], text)
		}
	}
}

func TestFailedMatchesShowEachJobAndItsRouting(t *testing.T) {
	failing := &recorder{TB: t}
	fake := queuetest.New(laraveltest.New(failing, laravel.Options{}))
	fake.Record(queue.Pushed{Job: processOrder{ID: 7}, Connection: "redis", Queue: "low", Delay: time.Minute})

	fake.AssertPushed(func(queuetest.Job[processOrder]) bool { return false })

	want := []string{
		"queuetest: expected a queuetest_test.processOrder that matches, but none of the 1 dispatched matches. Dispatched:\n" +
			"  queuetest_test.processOrder {\"ID\":7} on connection \"redis\" on queue \"low\" delayed 1m0s",
	}
	if !slices.Equal(failing.failures, want) {
		t.Errorf("the failures are %q, want %q", failing.failures, want)
	}
}

type processOrder struct{ ID int }
