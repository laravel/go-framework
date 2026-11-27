package workflow

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"go.laravel.com/internal/scope"
)

// MemoryStore is an in-memory [Store] intended for tests and local
// development. All runs are lost when the process exits, so use
// [DatabaseStore] in production. Its methods are safe for concurrent use.
type MemoryStore struct {
	mu sync.Mutex
	// runs are by ID, and order lists them oldest first, since IDs sort by
	// time.
	runs  map[RunID]*kept
	order []RunID
	// values are each token's values, in the order they arrived.
	values map[string][]arrived
	// waits are the runs that remember each token, with the number of the
	// value each waits for now, or 0 when it doesn't wait.
	waits map[string]map[RunID]int
	// unique are the keys that unfinished runs hold.
	unique map[string]RunID
}

type kept struct {
	run          RunRecord
	entries      []Entry
	leasedUntil  time.Time
	uniqueHolder string
}

type arrived struct {
	value string
	at    time.Time
}

// NewMemoryStore constructs an empty [MemoryStore].
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		runs:   map[RunID]*kept{},
		values: map[string][]arrived{},
		waits:  map[string]map[RunID]int{},
		unique: map[string]RunID{},
	}
}

func (k *kept) leased() bool {
	return k.leasedUntil.After(time.Now())
}

func (s *MemoryStore) running(id RunID) *kept {
	if k := s.runs[id]; k != nil && k.run.Status == Running {
		return k
	}

	return nil
}

// forget forgets the tokens the run waited for, with the values of those no
// other run remembers.
func (s *MemoryStore) forget(id RunID) {
	for token, runs := range s.waits {
		delete(runs, id)
		if len(runs) == 0 {
			delete(s.waits, token)
			delete(s.values, token)
		}
	}
}

// finish gives up the run's unique key, and forgets its data and tokens as
// the way it finished requires.
func (s *MemoryStore) finish(id RunID) {
	k := s.runs[id]
	if k.uniqueHolder != "" {
		delete(s.unique, k.uniqueHolder)
		k.uniqueHolder = ""
	}
	if k.run.Purge {
		for i := range k.entries {
			k.entries[i].Output, k.entries[i].Error = "", ""
		}
	}
	if k.run.Status == Failed && !k.run.Purge {
		for _, runs := range s.waits {
			if _, ok := runs[id]; ok {
				runs[id] = 0
			}
		}
		return
	}
	s.forget(id)
}

func clone(record RunRecord) RunRecord {
	record.Attributes = maps.Clone(record.Attributes)
	if record.Attributes == nil {
		record.Attributes = map[string]string{}
	}

	return record
}

// Create implements [Store.Create].
func (s *MemoryStore) Create(_ context.Context, run NewRun) (RunID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if run.Unique != "" {
		if existing, ok := s.unique[run.Unique]; ok {
			return existing, nil
		}
		s.unique[run.Unique] = run.ID
	}
	s.runs[run.ID] = &kept{run: clone(NewRecord(run)), uniqueHolder: run.Unique}
	s.order = append(s.order, run.ID)
	slices.Sort(s.order)

	return "", nil
}

// Claim implements [Store.Claim].
func (s *MemoryStore) Claim(_ context.Context, id RunID, lease time.Duration) (Claim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	k := s.runs[id]
	if k == nil || k.run.Status.Ended() {
		return Claim{State: Ended}, nil
	}
	if k.leased() {
		return Claim{State: Held}, nil
	}
	k.run.Status = Running
	k.leasedUntil = time.Now().Add(lease)

	return Claim{State: Claimed, Run: clone(k.run), Entries: slices.Clone(k.entries)}, nil
}

// Record implements [Store.Record].
func (s *MemoryStore) Record(_ context.Context, id RunID, entry Entry) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	k := s.running(id)
	if k == nil {
		return false, nil
	}
	i := slices.IndexFunc(k.entries, func(e Entry) bool { return e.Kind == entry.Kind && e.Name == entry.Name })
	if i >= 0 {
		k.entries[i] = entry
	} else {
		k.entries = append(k.entries, entry)
	}

	return true, nil
}

// Wait implements [Store.Wait].
func (s *MemoryStore) Wait(_ context.Context, id RunID, token string, number int) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	values := s.values[token]
	if s.waits[token] == nil {
		s.waits[token] = map[RunID]int{}
	}
	if number >= 1 && number <= len(values) {
		s.waits[token][id] = 0
		return values[number-1].value, true, nil
	}
	s.waits[token][id] = number

	return "", false, nil
}

// StopWaiting implements [Store.StopWaiting].
func (s *MemoryStore) StopWaiting(_ context.Context, id RunID, token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if runs := s.waits[token]; runs != nil {
		if _, ok := runs[id]; ok {
			runs[id] = 0
		}
	}

	return nil
}

// Resume implements [Store.Resume].
func (s *MemoryStore) Resume(ctx context.Context, token, value string) ([]RunID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.values[token] = append(s.values[token], arrived{value, scope.Now(ctx)})
	// A wait's number is always past the values that had arrived when it
	// began, so this value answers only the waits for its own number.
	count := len(s.values[token])
	var resumed []RunID
	for id, number := range s.waits[token] {
		if number == count {
			resumed = append(resumed, id)
		}
	}
	slices.Sort(resumed)

	return resumed, nil
}

// Waiting implements [Store.Waiting].
func (s *MemoryStore) Waiting(_ context.Context, token string) ([]RunID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var waiting []RunID
	for id, number := range s.waits[token] {
		if number > 0 {
			waiting = append(waiting, id)
		}
	}
	slices.Sort(waiting)

	return waiting, nil
}

// SetAttributes implements [Store.SetAttributes].
func (s *MemoryStore) SetAttributes(_ context.Context, id RunID, attributes map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if k := s.runs[id]; k != nil {
		k.run.Attributes = maps.Clone(attributes)
	}

	return nil
}

// Renew implements [Store.Renew].
func (s *MemoryStore) Renew(_ context.Context, id RunID, lease time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	k := s.running(id)
	if k == nil {
		return false, nil
	}
	k.leasedUntil = time.Now().Add(lease)

	return true, nil
}

// Release implements [Store.Release].
func (s *MemoryStore) Release(_ context.Context, id RunID, outcome Outcome, now time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	k := s.running(id)
	if k == nil {
		return false, nil
	}
	k.run.End(outcome, now)
	k.leasedUntil = time.Time{}
	if k.run.Status.Ended() {
		s.finish(id)
	}

	return true, nil
}

// Find implements [Store.Find].
func (s *MemoryStore) Find(_ context.Context, id RunID) (RunRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	k := s.runs[id]
	if k == nil {
		return RunRecord{}, false, nil
	}

	return clone(k.run), true, nil
}

// Entries implements [Store.Entries].
func (s *MemoryStore) Entries(_ context.Context, id RunID) ([]Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if k := s.runs[id]; k != nil {
		return slices.Clone(k.entries), nil
	}

	return nil, nil
}

// List implements [Store.List].
func (s *MemoryStore) List(_ context.Context, filter Filter) ([]RunRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var runs []RunRecord
	for _, id := range slices.Backward(s.order) {
		if filter.Limit > 0 && len(runs) >= filter.Limit {
			break
		}
		if run := s.runs[id].run; filter.Matches(run) {
			runs = append(runs, clone(run))
		}
	}

	return runs, nil
}

// Cancel implements [Store.Cancel].
func (s *MemoryStore) Cancel(_ context.Context, id RunID, reason string, now time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	k := s.runs[id]
	if k == nil || k.run.Status.Ended() {
		return false, nil
	}
	k.run.Cancel(reason, now)
	k.leasedUntil = time.Time{}
	s.finish(id)

	return true, nil
}

// Retry implements [Store.Retry].
func (s *MemoryStore) Retry(_ context.Context, id RunID, now time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	k := s.runs[id]
	if k == nil || k.run.Status != Failed || k.run.Purge {
		return false, nil
	}
	k.run.Status, k.run.Error, k.run.WakeAt, k.run.FinishedAt = Pending, "", now, time.Time{}
	k.entries = slices.DeleteFunc(k.entries, func(e Entry) bool { return e.Status == Failed })

	return true, nil
}

// Overdue implements [Store.Overdue].
func (s *MemoryStore) Overdue(_ context.Context, now time.Time) ([]RunRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	resumed := map[RunID]bool{}
	for token, runs := range s.waits {
		for id, number := range runs {
			if number > 0 && number <= len(s.values[token]) {
				resumed[id] = true
			}
		}
	}

	var overdue []RunRecord
	for _, id := range s.order {
		k := s.runs[id]
		due := !k.run.WakeAt.IsZero() && !k.run.WakeAt.After(now)
		switch k.run.Status {
		case Pending:
		case Waiting:
			due = due || resumed[id]
		case Running:
			due = !k.leased()
		default:
			due = false
		}
		if due {
			overdue = append(overdue, clone(k.run))
		}
	}

	return overdue, nil
}

// Prune implements [Store.Prune].
func (s *MemoryStore) Prune(_ context.Context, before time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var deleted int64
	s.order = slices.DeleteFunc(s.order, func(id RunID) bool {
		run := s.runs[id].run
		if !run.Status.Ended() || run.FinishedAt.IsZero() || !run.FinishedAt.Before(before) {
			return false
		}
		delete(s.runs, id)
		s.forget(id)
		deleted++

		return true
	})

	return deleted, nil
}

// PruneResumes implements [Store.PruneResumes].
func (s *MemoryStore) PruneResumes(_ context.Context, before time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var deleted int64
	for token, values := range s.values {
		if _, remembered := s.waits[token]; remembered {
			continue
		}
		kept := slices.DeleteFunc(values, func(v arrived) bool { return v.at.Before(before) })
		deleted += int64(len(values) - len(kept))
		if len(kept) == 0 {
			delete(s.values, token)
		} else {
			s.values[token] = kept
		}
	}

	return deleted, nil
}
