package queuetest

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"go.laravel.com/queue"
)

// TestDriver runs the contract test suite against a [queue.Driver]. It
// verifies queue priority and job ordering, delayed jobs, attempt counts,
// releases, stale reservations taken over by another worker, clearing,
// concurrent workers, and (when implemented) [queue.BulkPusher] and
// [queue.Sizer]:
//
//	func TestDriverContract(t *testing.T) {
//		queuetest.TestDriver(t, beanstalkd.New("127.0.0.1:11300"))
//	}
//
// Each subtest creates uniquely named queues, so the driver may safely contain
// unrelated jobs. Delayed-job checks use two-second delays (so drivers with
// whole-second resolution pass) and poll for up to four seconds.
func TestDriver(t *testing.T, driver queue.Driver, options ...DriverOption) {
	t.Helper()
	var o driverOptions
	for _, option := range options {
		option(&o)
	}
	// inOrder checks that a queue's jobs came out in want's order, or,
	// for a driver that doesn't keep order, each of them once.
	inOrder := func(t *testing.T, got, want []string) {
		t.Helper()
		if o.unordered {
			got, want = slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))
		}
		if !slices.Equal(got, want) {
			t.Errorf("Reserve returned %q, want %q", got, want)
		}
	}

	t.Run("jobs come out in order, from the first queue that has one", func(t *testing.T) {
		first, second := queueName(t, "first"), queueName(t, "second")
		push(t, driver, second, "c", 0)
		push(t, driver, first, "a", 0)
		push(t, driver, first, "b", 0)

		var got []string
		for _, want := range []string{first, first, second} {
			job := reserve(t, driver, first, second)
			if job == nil || job.Queue() != want || job.Attempts() != 1 {
				t.Fatalf("Reserve returned %s, want a job from %s on its first attempt", describe(job), want)
			}
			got = append(got, string(job.Payload()))
			deleted(t, job, true)
		}
		inOrder(t, got, []string{"a", "b", "c"})
		if job := reserve(t, driver, first, second); job != nil {
			t.Errorf("Reserve returned %s from empty queues, want nil", describe(job))
		}
	})

	t.Run("a delayed job waits out its delay", func(t *testing.T) {
		name := queueName(t, "")
		push(t, driver, name, "later", 2*time.Second)
		if job := reserve(t, driver, name); job != nil {
			t.Fatalf("Reserve returned %s before its delay, want nil", describe(job))
		}

		job := eventually(t, driver, name)
		if string(job.Payload()) != "later" {
			t.Errorf("Reserve returned %s, want the delayed job", describe(job))
		}
	})

	t.Run("a released job comes back with its attempts", func(t *testing.T) {
		name := queueName(t, "")
		push(t, driver, name, "job", 0)

		job := reserve(t, driver, name)
		released(t, job, 0)
		job = reserve(t, driver, name)
		if job == nil || job.Attempts() != 2 {
			t.Fatalf("Reserve returned %s after a release, want its second attempt", describe(job))
		}

		released(t, job, 2*time.Second)
		if again := reserve(t, driver, name); again != nil {
			t.Fatalf("Reserve returned %s during the release's delay, want nil", describe(again))
		}
		if job := eventually(t, driver, name); job.Attempts() != 3 {
			t.Errorf("Reserve returned %s after a delayed release, want its third attempt", describe(job))
		}
	})

	t.Run("a reservation that another worker took leaves the job alone", func(t *testing.T) {
		name := queueName(t, "")
		push(t, driver, name, "job", 0)

		stale := reserve(t, driver, name)
		released(t, stale, 0)
		current := reserve(t, driver, name)

		for method, settle := range map[string]func() (bool, error){
			"Renew":   func() (bool, error) { return stale.Renew(t.Context()) },
			"Delete":  func() (bool, error) { return stale.Delete(t.Context()) },
			"Release": func() (bool, error) { return stale.Release(t.Context(), 0) },
		} {
			if ok, err := settle(); ok || err != nil {
				t.Errorf("%s on the earlier reservation returned %t, %v, want false", method, ok, err)
			}
		}
		if ok, err := current.Renew(t.Context()); !ok || err != nil {
			t.Errorf("Renew on the current reservation returned %t, %v, want true", ok, err)
		}
		deleted(t, current, true)
		deleted(t, current, false)
	})

	t.Run("Clear deletes every job and counts them", func(t *testing.T) {
		name, other := queueName(t, ""), queueName(t, "other")
		push(t, driver, name, "available", 0)
		push(t, driver, name, "delayed", time.Hour)
		push(t, driver, name, "reserved", 0)
		push(t, driver, other, "kept", 0)
		reserve(t, driver, name)
		reserve(t, driver, name)

		if n, err := driver.Clear(t.Context(), name); n != 3 || err != nil {
			t.Errorf("Clear returned %d, %v, want 3", n, err)
		}
		if job := reserve(t, driver, name); job != nil {
			t.Errorf("Reserve returned %s after Clear, want nil", describe(job))
		}
		if job := reserve(t, driver, other); job == nil {
			t.Error("Clear deleted another queue's job")
		}
	})

	t.Run("each job goes to one worker when workers race", func(t *testing.T) {
		name := queueName(t, "")
		const jobs = 40
		for i := range jobs {
			push(t, driver, name, fmt.Sprint(i), 0)
		}

		var mu sync.Mutex
		var got []string
		var workers sync.WaitGroup
		for range 4 {
			workers.Go(func() {
				for {
					job, err := driver.Reserve(t.Context(), []string{name})
					if job == nil || err != nil {
						if err != nil {
							t.Error(err)
						}
						return
					}
					if ok, err := job.Delete(t.Context()); !ok || err != nil {
						t.Errorf("Delete returned %t, %v, want true", ok, err)
					}
					mu.Lock()
					got = append(got, string(job.Payload()))
					mu.Unlock()
				}
			})
		}
		workers.Wait()

		slices.Sort(got)
		if len(got) != jobs || len(slices.Compact(got)) != jobs {
			t.Errorf("the workers took %d jobs, %q, want each of the %d once", len(got), got, jobs)
		}
	})

	if bulk, ok := driver.(queue.BulkPusher); ok {
		t.Run("PushBulk stores jobs in order", func(t *testing.T) {
			name := queueName(t, "")
			if err := bulk.PushBulk(t.Context(), name, [][]byte{[]byte("a"), []byte("b"), []byte("c")}); err != nil {
				t.Fatal(err)
			}
			var got []string
			for range 3 {
				job := reserve(t, driver, name)
				if job == nil {
					t.Fatal("Reserve returned nil, want a job from the bulk push")
				}
				got = append(got, string(job.Payload()))
			}
			inOrder(t, got, []string{"a", "b", "c"})
		})
	}

	if sizer, ok := driver.(queue.Sizer); ok {
		t.Run("Sizes counts jobs by state", func(t *testing.T) {
			name := queueName(t, "")
			dispatched := time.Now().Add(-time.Hour).Truncate(time.Second)
			push(t, driver, name, fmt.Sprintf(`{"dispatched_at":%d}`, dispatched.Unix()), 0)
			push(t, driver, name, `{}`, 0)
			push(t, driver, name, `{}`, 0)
			push(t, driver, name, `{}`, time.Hour)
			reserve(t, driver, name)

			sizes, err := sizer.Sizes(t.Context(), name)
			if err != nil {
				t.Fatal(err)
			}
			if sizes.Pending != 2 || sizes.Delayed != 1 || sizes.Reserved != 1 {
				t.Errorf("Sizes returned %+v, want 2 pending, 1 delayed, and 1 reserved", sizes)
			}
		})
	}
}

// DriverOption configures what [TestDriver] expects from a [queue.Driver].
type DriverOption func(o *driverOptions)

type driverOptions struct{ unordered bool }

// Unordered relaxes [TestDriver]'s per-queue FIFO ordering checks so each job
// must be delivered once in any order, as with an SQS standard queue. Queue
// priority order is still enforced.
func Unordered() DriverOption {
	return func(o *driverOptions) { o.unordered = true }
}

// queueName is a queue that only the current check uses, named with
// letters, digits, and dashes, as SQS requires.
func queueName(t *testing.T, suffix string) string {
	sum := sha256.Sum256([]byte(t.Name()))
	name := fmt.Sprintf("test-%x-%d", sum[:6], time.Now().UnixNano())
	if suffix != "" {
		name += "-" + suffix
	}

	return name
}

func push(t *testing.T, driver queue.Driver, name, payload string, delay time.Duration) {
	t.Helper()
	if err := driver.Push(t.Context(), name, []byte(payload), delay); err != nil {
		t.Fatal(err)
	}
}

func reserve(t *testing.T, driver queue.Driver, queues ...string) queue.Reserved {
	t.Helper()
	job, err := driver.Reserve(t.Context(), queues)
	if err != nil {
		t.Fatal(err)
	}

	return job
}

// eventually reserves the job on name that becomes available within four
// seconds.
func eventually(t *testing.T, driver queue.Driver, name string) queue.Reserved {
	t.Helper()
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if job := reserve(t, driver, name); job != nil {
			return job
		}
	}
	t.Fatal("Reserve found no job once its delay had passed")

	return nil
}

func released(t *testing.T, job queue.Reserved, delay time.Duration) {
	t.Helper()
	if job == nil {
		t.Fatal("Reserve returned nil, want the job")
	}
	if ok, err := job.Release(t.Context(), delay); !ok || err != nil {
		t.Fatalf("Release returned %t, %v, want true", ok, err)
	}
}

func deleted(t *testing.T, job queue.Reserved, want bool) {
	t.Helper()
	if ok, err := job.Delete(t.Context()); ok != want || err != nil {
		t.Errorf("Delete returned %t, %v, want %t", ok, err, want)
	}
}

func describe(job queue.Reserved) string {
	if job == nil {
		return "nil"
	}

	return fmt.Sprintf("%q from %s on attempt %d", job.Payload(), job.Queue(), job.Attempts())
}
