package workflowtest

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"go.laravel.com/workflow"
)

// StoreContract verifies that store implements the full [workflow.Store]
// contract: exclusive run leases, token ownership by one unfinished run,
// resumes that reach only the token's owner, ordered inbox numbering, unique
// keys for active runs, filtering, retries, cancellation,
// pruning, and purging sensitive run data. Pass an empty store to test a
// custom implementation:
//
//	func TestDynamoStore(t *testing.T) {
//		workflowtest.StoreContract(t, t.Context(), dynamo.NewStore(testTable(t)))
//	}
//
// Every store method receives ctx, such as a test client context bound to a
// test database.
func StoreContract(t testing.TB, ctx context.Context, store workflow.Store) {
	t.Helper()

	c := contract{t: t, ctx: ctx, store: store, now: time.UnixMilli(1_800_000_000_000)}
	c.leasesAndJournal()
	c.tokenOwnership()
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

// resume resumes token with value, and returns the owner and whether it's
// due.
func (c contract) resume(token, value string) (workflow.RunID, bool) {
	c.t.Helper()
	owner, due, err := c.store.Resume(c.ctx, token, value)
	c.check(err)

	return owner, due
}

// owned checks that err reports token owned by owner.
func (c contract) owned(err error, token string, owner workflow.RunID, what string) {
	c.t.Helper()
	var owned *workflow.TokenOwnedError
	c.expect(errors.As(err, &owned) && owned.Token == token && owned.Owner == owner, "%s fails with the token's owner, but it returned %v", what, err)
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

	// A resume for a token that no run owns keeps nothing, and a wait claims
	// the token.
	owner, _ := c.resume("late", "1")
	c.expect(owner == "", "a resume for a token no run owns finds no run, but it found %q", owner)
	_, ok := c.wait(id, "late", 1)
	c.expect(!ok, "a wait gets none of the values sent before the run owned the token")
	waiting, ok := c.must2(store.Waiting(ctx, "late"))
	c.expect(ok && waiting == id, "the run waits for late")
	owner, due := c.resume("late", "2")
	c.expect(owner == id && due, "a resume returns the owner that waits, due")
	value, ok := c.wait(id, "late", 1)
	c.expect(ok && value == "2", "the wait gets the value")
	_, ok = c.must2(store.Waiting(ctx, "late"))
	c.expect(!ok, "a run that took its value doesn't wait")

	// The run still owns the token, so a value that arrives while it
	// doesn't wait queues on it, and an inbox reads on by number.
	owner, due = c.resume("late", "3")
	c.expect(owner == id && !due, "a value for an owner that doesn't wait is queued")
	value, ok = c.wait(id, "late", 2)
	c.expect(ok && value == "3", "an inbox reads the second value")
	_, ok = c.wait(id, "late", 3)
	c.expect(!ok, "the third value hasn't arrived")
	owner, due = c.resume("late", "4")
	c.expect(owner == id && due, "a resume returns the owner that waits for its number, due")
	_, ok = c.wait(id, "timeout", 1)
	c.expect(!ok, "no value has arrived for timeout")
	c.check(store.StopWaiting(ctx, id, "timeout"))
	owner, due = c.resume("timeout", "5")
	c.expect(owner == id && !due, "a run that stopped waiting still owns the token, but isn't due")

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
	owner, _ = c.resume("late", "6")
	c.expect(owner == "", "a failed run gives up its tokens")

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
	c.expect(ok && value == "2", "a retried run claims its token again and reads its values again")

	c.expect(c.must(store.Cancel(ctx, id, "closed", c.now)), "an unfinished run is cancelled")
	c.expect(!c.must(store.Cancel(ctx, id, "", c.now)), "a cancelled run isn't cancelled again")
	found = c.must(findRun(ctx, store, id))
	c.expect(found.Status == workflow.Cancelled && found.Error == "closed", "a cancelled run keeps its reason")
	owner, _ = c.resume("late", "7")
	c.expect(owner == "", "a cancelled run gives up its tokens")

	c.expect(c.must(store.Prune(ctx, c.now)) == 0, "a run that finished at now isn't before it")
	c.expect(c.must(store.Prune(ctx, c.now.Add(time.Second))) == 1, "a finished run is pruned")
	_, exists, err := store.Find(ctx, id)
	c.check(err)
	c.expect(!exists, "a pruned run is gone")
}

func (c contract) tokenOwnership() {
	c.t.Helper()
	ctx, store := c.ctx, c.store
	const token = "expenses.5.decision"
	owner, rival, later := workflow.RunID("0190a000-0000-7000-8000-000000000006"), workflow.RunID("0190a000-0000-7000-8000-000000000007"), workflow.RunID("0190a000-0000-7000-8000-000000000008")
	claiming := func(id workflow.RunID) workflow.NewRun {
		run := c.newRun(id)
		run.Tokens = []string{token}
		return run
	}

	// One unfinished run owns a token at a time, from its start when it
	// claims the token there.
	c.check(errOf(store.Create(ctx, claiming(owner))))
	got, due := c.resume(token, `"early"`)
	c.expect(got == owner && !due, "a run that claims a token at its start keeps the values sent before it waits")
	_, err := store.Create(ctx, claiming(rival))
	c.owned(err, token, owner, "creating a run that claims an owned token")
	_, exists, err := store.Find(ctx, rival)
	c.check(err)
	c.expect(!exists, "a run whose token was owned isn't saved")
	c.check(errOf(store.Create(ctx, c.newRun(later))))
	_, _, err = store.Wait(ctx, later, token, 1)
	c.owned(err, token, owner, "waiting for an owned token")
	c.claimed(owner)
	value, ok := c.wait(owner, token, 1)
	c.expect(ok && value == `"early"`, "the owner reads the value sent before it waited")
	c.expect(c.must(store.Release(ctx, owner, workflow.Outcome{Status: workflow.Completed, Output: "null"}, c.now)), "a running run completes")

	// A finished run gives the token up, so a stale value reaches no later
	// run.
	got, _ = c.resume(token, `"stale"`)
	c.expect(got == "", "a resume after the owner finished finds no run, but it found %q", got)
	_, ok = c.wait(later, token, 1)
	c.expect(!ok, "a later run claims the token and reads none of the old values")
	waiting, ok := c.must2(store.Waiting(ctx, token))
	c.expect(ok && waiting == later, "the later run waits for the token")
	c.expect(c.must(store.Cancel(ctx, later, "", c.now)), "the later run is cancelled")
}

func (c contract) must2[T any](value T, ok bool, err error) (T, bool) {
	c.t.Helper()
	c.check(err)

	return value, ok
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
