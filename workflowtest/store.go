package workflowtest

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"go.laravel.com/workflow"
)

// StoreContract checks that store keeps the contract of [workflow.Store]:
// it hands a run's lease to one claimer at a time, keeps a resume that
// arrives before its wait, gives a resume to the run that waits, numbers a
// token's values in order, holds unique keys while runs are unfinished, and
// deletes a purged run's data. Run it against an empty store of your own:
//
//	func TestDynamoStore(t *testing.T) {
//		workflowtest.StoreContract(t, t.Context(), dynamo.NewStore(testTable(t)))
//	}
//
// ctx is the context the store's methods receive, such as one whose
// queries run on a test database.
func StoreContract(t testing.TB, ctx context.Context, store workflow.Store) {
	t.Helper()

	c := contract{t: t, ctx: ctx, store: store, now: time.UnixMilli(1_800_000_000_000)}
	c.leasesAndJournal()
	c.uniqueKeys()
	c.purging()
}

type contract struct {
	t     testing.TB
	ctx   context.Context
	store workflow.Store
	now   time.Time
}

func (c contract) newRun(id workflow.RunID) workflow.NewRun {
	return workflow.NewRun{
		ID:         id,
		Workflow:   "orders.checkout",
		Input:      `{"order_id":1}`,
		Context:    "{}",
		Connection: "sync",
		Queue:      "default",
		CreatedAt:  c.now,
		WakeAt:     c.now,
		Attributes: map[string]string{"tenant": "acme"},
	}
}

func (c contract) check(err error) {
	c.t.Helper()
	if err != nil {
		c.t.Fatal(err)
	}
}

func (c contract) must[T any](value T, err error) T {
	c.t.Helper()
	c.check(err)

	return value
}

func (c contract) ids(runs []workflow.RunRecord) []workflow.RunID {
	ids := make([]workflow.RunID, len(runs))
	for i, run := range runs {
		ids[i] = run.ID
	}

	return ids
}

func (c contract) expect(ok bool, format string, args ...any) {
	c.t.Helper()
	if !ok {
		c.t.Fatalf("workflowtest: the store breaks the contract: "+format, args...)
	}
}

func (c contract) claimed(id workflow.RunID) workflow.Claim {
	c.t.Helper()
	claim := c.must(c.store.Claim(c.ctx, id, 0))
	c.expect(claim.State == workflow.Claimed, "a run whose lease ran out is claimed, but the claim is %v", claim.State)

	return claim
}

func (c contract) wait(id workflow.RunID, token string, number int) (string, bool) {
	c.t.Helper()
	value, ok, err := c.store.Wait(c.ctx, id, token, number)
	c.check(err)

	return value, ok
}

func (c contract) leasesAndJournal() {
	c.t.Helper()
	ctx, store := c.ctx, c.store
	id := workflow.RunID("0190a000-0000-7000-8000-000000000001")

	existing := c.must(store.Create(ctx, c.newRun(id)))
	c.expect(existing == "", "a run without a unique key is created, but Create returned %q", existing)

	claim := c.must(store.Claim(ctx, id, time.Minute))
	c.expect(claim.State == workflow.Claimed, "the first claim takes the lease")
	c.expect(claim.Run.Status == workflow.Running && claim.Run.Input == `{"order_id":1}` && len(claim.Entries) == 0, "a claimed run is running with its input and no entries, but it's %+v", claim)
	c.expect(claim.Run.Attributes["tenant"] == "acme", "a run keeps the attributes it started with")
	c.expect(c.must(store.Claim(ctx, id, time.Minute)).State == workflow.Held, "a second claim finds the lease held")

	entry := workflow.Entry{Kind: workflow.KindStep, Name: "charge card", Status: workflow.Pending, Tries: 1, Error: "declined", WakeAt: c.now, StartedAt: c.now}
	c.expect(c.must(store.Record(ctx, id, entry)), "a running run records an entry")
	completed := entry
	completed.Status, completed.Tries, completed.Output, completed.Error, completed.FinishedAt = workflow.Completed, 2, `"re_1"`, "", c.now
	c.expect(c.must(store.Record(ctx, id, completed)), "a running run records an entry")
	entries := c.must(store.Entries(ctx, id))
	c.expect(len(entries) == 1 && entries[0].Status == workflow.Completed && entries[0].Tries == 2 && entries[0].Output == `"re_1"` && entries[0].Error == "", "an entry replaces its namesake, but the entries are %+v", entries)

	// A resume before the wait is kept, and a wait before the resume is
	// given the value.
	c.expect(len(c.must(store.Resume(ctx, "early", "1"))) == 0, "no run waits for a token yet")
	value, ok := c.wait(id, "early", 1)
	c.expect(ok && value == "1", "a wait gets the value that arrived before it")
	_, ok = c.wait(id, "late", 1)
	c.expect(!ok, "a wait before any value gets none")
	c.expect(slices.Equal(c.must(store.Waiting(ctx, "late")), []workflow.RunID{id}), "the run waits for late")
	c.expect(len(c.must(store.Waiting(ctx, "early"))) == 0, "a run that took its value doesn't wait")
	c.expect(slices.Equal(c.must(store.Resume(ctx, "late", "2")), []workflow.RunID{id}), "a resume returns the run that waits")
	value, ok = c.wait(id, "late", 1)
	c.expect(ok && value == "2", "the wait gets the value")

	// An inbox reads on by number, and a value that arrives while the run
	// doesn't wait is kept.
	c.expect(len(c.must(store.Resume(ctx, "late", "3"))) == 0, "a run that took its value doesn't wait")
	value, ok = c.wait(id, "late", 2)
	c.expect(ok && value == "3", "an inbox reads the second value")
	_, ok = c.wait(id, "late", 3)
	c.expect(!ok, "the third value hasn't arrived")
	c.expect(slices.Equal(c.must(store.Resume(ctx, "late", "4")), []workflow.RunID{id}), "a resume returns the run that waits for its number")
	c.expect(len(c.must(store.Resume(ctx, "late", "4b"))) == 0, "a resume after the one that answered a wait doesn't return its run again")
	_, ok = c.wait(id, "timeout", 1)
	c.expect(!ok, "no value has arrived for timeout")
	c.check(store.StopWaiting(ctx, id, "timeout"))
	c.expect(len(c.must(store.Resume(ctx, "timeout", "5"))) == 0, "a run that stopped waiting isn't resumed")

	c.expect(c.must(store.Release(ctx, id, workflow.Outcome{Status: workflow.Waiting}, c.now)), "a running run is released")
	c.expect(!c.must(store.Release(ctx, id, workflow.Outcome{Status: workflow.Waiting}, c.now)), "a released run isn't released again")
	overdue := c.ids(c.must(store.Overdue(ctx, c.now)))
	c.expect(slices.Equal(overdue, []workflow.RunID{id}), "a value the run waits for and hasn't read is due, but the overdue runs are %v", overdue)

	// Reading the value ends the wait, so the run is no longer due.
	c.claimed(id)
	value, ok = c.wait(id, "late", 3)
	c.expect(ok && value == "4", "the wait gets the fourth value")
	c.expect(c.must(store.Release(ctx, id, workflow.Outcome{Status: workflow.Waiting}, c.now)), "a running run is released")
	c.expect(len(c.must(store.Overdue(ctx, c.now))) == 0, "taken values aren't due")
	c.claimed(id)
	c.expect(c.must(store.Release(ctx, id, workflow.Outcome{Status: workflow.Failed, Error: "the step `charge card` failed"}, c.now)), "a running run fails")
	c.expect(c.must(store.Claim(ctx, id, time.Minute)).State == workflow.Ended, "a failed run can't be claimed")

	c.check(store.SetAttributes(ctx, id, map[string]string{"tenant": "acme", "phase": "billing"}))
	filter := workflow.Filter{Status: workflow.Failed, Attributes: map[string]string{"phase": "billing"}, Limit: 10}
	listed := c.must(store.List(ctx, filter))
	c.expect(slices.Equal(c.ids(listed), []workflow.RunID{id}) && len(listed[0].Attributes) == 2, "a filter selects runs by status and attributes, but it selected %+v", listed)
	filter.Attributes = maps.Clone(filter.Attributes)
	filter.Attributes["tenant"] = "other"
	c.expect(len(c.must(store.List(ctx, filter))) == 0, "every attribute must match")

	c.expect(c.must(store.Retry(ctx, id, c.now)), "a failed run is retried")
	found := c.must(findRun(ctx, store, id))
	c.expect(found.Status == workflow.Pending && found.Error == "", "a retried run is pending without its error")
	c.expect(len(c.must(store.Overdue(ctx, c.now))) == 1, "a retried run is due")
	value, ok = c.wait(id, "late", 1)
	c.expect(ok && value == "2", "a retried run reads its values again")

	c.expect(c.must(store.Cancel(ctx, id, "closed", c.now)), "an unfinished run is cancelled")
	c.expect(!c.must(store.Cancel(ctx, id, "", c.now)), "a cancelled run isn't cancelled again")
	found = c.must(findRun(ctx, store, id))
	c.expect(found.Status == workflow.Cancelled && found.Error == "closed", "a cancelled run keeps its reason")

	c.expect(c.must(store.Prune(ctx, c.now)) == 0, "a run that finished at now isn't before it")
	c.expect(len(c.must(store.Resume(ctx, "unclaimed", "3"))) == 0, "no run waits for unclaimed")
	c.expect(c.must(store.Prune(ctx, c.now.Add(time.Second))) == 1, "a finished run is pruned")
	_, exists, err := store.Find(ctx, id)
	c.check(err)
	c.expect(!exists, "a pruned run is gone")
	c.expect(c.must(store.PruneResumes(ctx, time.UnixMilli(0))) == 0, "no value arrived before the epoch")
	c.expect(c.must(store.PruneResumes(ctx, time.Now().Add(time.Second))) == 1, "a cancelled run's values are gone, and prune keeps the others until asked")
}

func findRun(ctx context.Context, store workflow.Store, id workflow.RunID) (workflow.RunRecord, error) {
	run, _, err := store.Find(ctx, id)

	return run, err
}

func (c contract) uniqueKeys() {
	c.t.Helper()
	ctx, store := c.ctx, c.store
	first, second, third := workflow.RunID("0190a000-0000-7000-8000-000000000002"), workflow.RunID("0190a000-0000-7000-8000-000000000003"), workflow.RunID("0190a000-0000-7000-8000-000000000004")
	unique := func(id workflow.RunID) workflow.NewRun {
		run := c.newRun(id)
		run.Unique = "orders.42"
		return run
	}

	c.expect(c.must(store.Create(ctx, unique(first))) == "", "the first run with a key is created")
	c.expect(c.must(store.Create(ctx, unique(second))) == first, "a second run with the key returns the first")
	_, exists, err := store.Find(ctx, second)
	c.check(err)
	c.expect(!exists, "a run whose key was held isn't saved")
	c.expect(c.must(store.Cancel(ctx, first, "", c.now)), "the run holding the key is cancelled")
	c.expect(c.must(store.Create(ctx, unique(third))) == "", "a finished run gives up its key")
}

func (c contract) purging() {
	c.t.Helper()
	ctx, store := c.ctx, c.store
	id := workflow.RunID("0190a000-0000-7000-8000-000000000005")
	run := c.newRun(id)
	run.Purge = true

	c.check(errOf(store.Create(ctx, run)))
	c.claimed(id)
	step := workflow.Entry{Kind: workflow.KindStep, Name: "read bank details", Status: workflow.Completed, Tries: 1, Output: `"DE89"`, StartedAt: c.now, FinishedAt: c.now}
	c.expect(c.must(store.Record(ctx, id, step)), "a running run records an entry")
	c.expect(c.must(store.Release(ctx, id, workflow.Outcome{Status: workflow.Failed, Error: "secret"}, c.now)), "a running run fails")

	record := c.must(findRun(ctx, store, id))
	c.expect(record.Status == workflow.Failed && record.Input == workflow.PurgedInput && record.Error == "" && len(record.Attributes) == 1, "a purged run loses its data but keeps its attributes, but it's %+v", record)
	entries := c.must(store.Entries(ctx, id))
	c.expect(len(entries) == 1 && entries[0].Name == "read bank details" && entries[0].Output == "", "a purged run's entries lose their outputs, but they're %+v", entries)
	c.expect(!c.must(store.Retry(ctx, id, c.now)), "a purged run can't be retried")
}

func errOf[T any](_ T, err error) error {
	return err
}
