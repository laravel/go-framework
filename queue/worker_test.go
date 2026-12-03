package queue

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// noopDriver is a driver that stores nothing; these tests hand the worker its
// reservations directly.
type noopDriver struct{}

func (noopDriver) Push(context.Context, string, []byte, time.Duration) error { return nil }

func (noopDriver) Reserve(context.Context, []string) (Reserved, error) { return nil, nil }

func (noopDriver) Clear(context.Context, string) (int64, error) { return 0, nil }

// fakeReserved is a Reserved that records how the worker settled it.
type fakeReserved struct {
	queue    string
	payload  []byte
	attempts int

	mu          sync.Mutex
	renew       func(context.Context) (bool, error)
	releaseHeld bool
	releases    []time.Duration
	deleteHeld  bool
	deletes     int
}

func newFakeReserved(queue string, payload []byte) *fakeReserved {
	return &fakeReserved{queue: queue, payload: payload, attempts: 1, releaseHeld: true, deleteHeld: true}
}

func (j *fakeReserved) Queue() string   { return j.queue }
func (j *fakeReserved) Payload() []byte { return j.payload }
func (j *fakeReserved) Attempts() int   { return j.attempts }

func (j *fakeReserved) Renew(ctx context.Context) (bool, error) {
	j.mu.Lock()
	renew := j.renew
	j.mu.Unlock()
	if renew != nil {
		return renew(ctx)
	}

	return true, nil
}

func (j *fakeReserved) Delete(context.Context) (bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.deletes++

	return j.deleteHeld, nil
}

func (j *fakeReserved) Release(_ context.Context, delay time.Duration) (bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.releases = append(j.releases, delay)

	return j.releaseHeld, nil
}

func testWorker(t *testing.T, jobs ...any) (*Queue, *Worker) {
	t.Helper()
	q, err := New(Config{
		Default:     "fake",
		Connections: map[string]Connection{"fake": {Driver: noopDriver{}, Queue: "default"}},
		Jobs:        jobs,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	w, err := q.Worker("fake")
	if err != nil {
		t.Fatal(err)
	}

	return q, w
}

// testPayload encodes job as a worker would read it from a driver.
func testPayload(t *testing.T, q *Queue, job any) []byte {
	t.Helper()
	e, _, err := q.encode(job)
	if err != nil {
		t.Fatal(err)
	}
	p := &payload{Version: payloadVersion, ID: e.ID, Job: e.Job, Data: e.Data, DispatchedAt: time.Now().Unix()}
	data, err := p.encode()
	if err != nil {
		t.Fatal(err)
	}

	return data
}

// countedDecodes counts how often a countedJob is decoded from its payload.
var countedDecodes atomic.Int64

// countedJob has options, so the worker used to decode it once for its
// options and again to run it.
type countedJob struct {
	Key   string
	Tries int
}

func (j *countedJob) UnmarshalJSON(data []byte) error {
	type plain countedJob
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	countedDecodes.Add(1)
	*j = countedJob(decoded)

	return nil
}

func (j countedJob) JobOptions() Options { return Options{Tries: max(j.Tries, 1)} }

func (countedJob) Handle(context.Context) error { return nil }

func TestAJobWithOptionsIsDecodedOncePerAttempt(t *testing.T) {
	countedDecodes.Store(0)
	q, w := testWorker(t, countedJob{})
	job := newFakeReserved("default", testPayload(t, q, countedJob{Key: "k", Tries: 2}))

	processed, err := w.Process(t.Context(), job)
	if err != nil {
		t.Fatal(err)
	}
	if processed.Outcome != Succeeded {
		t.Errorf("the job ended as %s, want succeeded", processed.Outcome)
	}
	if got := countedDecodes.Load(); got != 1 {
		t.Errorf("the worker decoded the job %d times, want 1", got)
	}
	if job.deletes != 1 {
		t.Errorf("the worker deleted the job %d times, want 1", job.deletes)
	}
}

// optionedFailingJob fails, with the number of tries its options carry.
type optionedFailingJob struct{ Tries int }

func (j optionedFailingJob) JobOptions() Options { return Options{Tries: j.Tries} }

func (optionedFailingJob) Handle(context.Context) error { return errors.New("the service timed out") }

func TestOptionsFromTheDecodedJobStillDecideItsRetries(t *testing.T) {
	q, w := testWorker(t, optionedFailingJob{})
	job := newFakeReserved("default", testPayload(t, q, optionedFailingJob{Tries: 3}))

	processed, err := w.Process(t.Context(), job)
	if err != nil {
		t.Fatal(err)
	}
	if processed.Outcome != Retrying {
		t.Errorf("the job ended as %s, want retrying", processed.Outcome)
	}
	if processed.Err == nil {
		t.Error("the retrying attempt reported no error")
	}
	if len(job.releases) != 1 || job.deletes != 0 {
		t.Errorf("the worker released the job %d times and deleted it %d times, want 1 release", len(job.releases), job.deletes)
	}
}

// blockingJob waits for its context to end, as a job that checks for a lost
// lease would.
type blockingJob struct{}

func (blockingJob) JobOptions() Options { return Options{Tries: 3} }

func (blockingJob) Handle(ctx context.Context) error {
	<-ctx.Done()

	return ctx.Err()
}

func TestTheWorkerStopsAnAttemptWhenItsLeaseIsLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q, w := testWorker(t, blockingJob{})
		job := newFakeReserved("default", testPayload(t, q, blockingJob{}))
		job.renew = func(context.Context) (bool, error) { return false, nil }
		job.releaseHeld = false

		done := make(chan struct{})
		var (
			processed  Processed
			processErr error
		)
		go func() {
			defer close(done)
			processed, processErr = w.Process(t.Context(), job)
		}()

		time.Sleep(Heartbeat)
		synctest.Wait()

		select {
		case <-done:
		default:
			t.Fatal("Process kept running after another worker took the job over")
		}
		if processErr != nil {
			t.Fatal(processErr)
		}
		if !errors.Is(processed.Err, ErrLeaseLost) {
			t.Errorf("the attempt failed with %v, want ErrLeaseLost", processed.Err)
		}
		if processed.Outcome != Retrying {
			t.Errorf("the job ended as %s, want retrying", processed.Outcome)
		}
	})
}

func TestStoppingAHeartbeatWaitsAtMostForItsRenewal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, w := testWorker(t)
		job := newFakeReserved("default", nil)
		unblock := make(chan struct{})
		job.renew = func(context.Context) (bool, error) {
			<-unblock
			return true, nil
		}

		_, stop := w.heartbeat(t.Context(), job)
		time.Sleep(Heartbeat)
		synctest.Wait()

		started := time.Now()
		stop()
		if elapsed := time.Since(started); elapsed < renewStopTimeout || elapsed > 2*renewStopTimeout {
			t.Errorf("stop returned after %s, want about %s even though the renewal never returns", elapsed, renewStopTimeout)
		}

		close(unblock)
		synctest.Wait()
	})
}
