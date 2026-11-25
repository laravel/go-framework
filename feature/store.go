package feature

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"go.laravel.com/db"
	appscope "go.laravel.com/internal/scope"
)

// A Pair names one stored value: a feature, for a scope.
type Pair struct {
	Feature string
	Scope   string
}

// A Store keeps feature values. Each value is a feature's JSON, for one
// scope, which the store keeps and returns unchanged. The framework's
// stores are [MemoryStore] and [DatabaseStore], and laravel.Options takes a
// store of your own, such as one that keeps values in Redis.
type Store interface {
	// Get returns the stored values of these features for these scopes,
	// in one read, leaving out the pairs without a value. A single check
	// reads one feature for one scope. [Scoped.All] reads every feature of
	// a scope type, and [Load] one feature for many scopes.
	Get(ctx context.Context, features, scopes []string) (map[Pair][]byte, error)
	// Add stores the value unless the scope has one, and returns the value
	// it had, or nil when it stored this one. When two requests check a
	// feature for the same scope for the first time at once, both call
	// Add, and both use the value the first one stored, so the check and
	// the write must be one atomic step, such as an insert that ignores a
	// conflict on a unique key.
	Add(ctx context.Context, feature, scope string, value []byte) ([]byte, error)
	// Set stores the value, replacing any value the scope had.
	Set(ctx context.Context, feature, scope string, value []byte) error
	// UpdateAll replaces the value of every scope that has one, and leaves
	// scopes without one as they are.
	UpdateAll(ctx context.Context, feature string, value []byte) error
	// Forget deletes the scope's value, if it has one.
	Forget(ctx context.Context, feature, scope string) error
	// Purge deletes every value of these features, for every scope. With
	// no features, it deletes nothing.
	Purge(ctx context.Context, features ...string) error
	// Names returns the names of the features with a stored value, in any
	// order.
	Names(ctx context.Context) ([]string, error)
}

// MemoryStore keeps values in the process's memory, and loses them when the
// process stops. Each application gets a store of its own, so tests share
// no values. Its methods are safe for concurrent use.
type MemoryStore struct {
	mu     sync.Mutex
	values map[Pair][]byte
}

// NewMemoryStore returns an empty memory store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{values: map[Pair][]byte{}}
}

func (m *MemoryStore) Get(_ context.Context, features, scopes []string) (map[Pair][]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	found := map[Pair][]byte{}
	for _, feature := range features {
		for _, scope := range scopes {
			if value, ok := m.values[Pair{feature, scope}]; ok {
				found[Pair{feature, scope}] = slices.Clone(value)
			}
		}
	}

	return found, nil
}

func (m *MemoryStore) Add(_ context.Context, feature, scope string, value []byte) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if earlier, ok := m.values[Pair{feature, scope}]; ok {
		return slices.Clone(earlier), nil
	}
	m.values[Pair{feature, scope}] = slices.Clone(value)

	return nil, nil
}

func (m *MemoryStore) Set(_ context.Context, feature, scope string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.values[Pair{feature, scope}] = slices.Clone(value)

	return nil
}

func (m *MemoryStore) UpdateAll(_ context.Context, feature string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for pair := range m.values {
		if pair.Feature == feature {
			m.values[pair] = slices.Clone(value)
		}
	}

	return nil
}

func (m *MemoryStore) Forget(_ context.Context, feature, scope string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values, Pair{feature, scope})

	return nil
}

func (m *MemoryStore) Purge(_ context.Context, features ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	maps.DeleteFunc(m.values, func(pair Pair, _ []byte) bool {
		return slices.Contains(features, pair.Feature)
	})

	return nil
}

func (m *MemoryStore) Names(context.Context) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var names []string
	for pair := range m.values {
		if !slices.Contains(names, pair.Feature) {
			names = append(names, pair.Feature)
		}
	}

	return names, nil
}

// DatabaseStore keeps values in a database table that every server shares,
// with Laravel's columns: name, scope, value, created_at, and updated_at,
// and a unique index on name and scope. Inside a transaction on the
// store's connection, its writes join the transaction, and roll back with
// it.
type DatabaseStore struct {
	conn  *db.DB
	table string
}

// NewDatabaseStore returns a store that keeps values in table, such as
// features.
func NewDatabaseStore(conn *db.DB, table string) *DatabaseStore {
	return &DatabaseStore{conn: conn, table: table}
}

func (d *DatabaseStore) Get(ctx context.Context, features, scopes []string) (map[Pair][]byte, error) {
	var rows []struct {
		Name  string
		Scope string
		Value string
	}
	err := db.Table(d.table).On(d.conn.Within(ctx)).Select("name", "scope", "value").WhereIn("name", features).WhereIn("scope", scopes).Get(ctx, &rows)
	if err != nil {
		return nil, err
	}
	found := make(map[Pair][]byte, len(rows))
	for _, row := range rows {
		found[Pair{row.Name, row.Scope}] = []byte(row.Value)
	}

	return found, nil
}

// Add tries the insert again when the row that won is deleted before it's
// read, a few times.
func (d *DatabaseStore) Add(ctx context.Context, feature, scope string, value []byte) ([]byte, error) {
	for range 3 {
		now := appscope.Now(ctx)
		row := db.Values{"name": feature, "scope": scope, "value": string(value), "created_at": now, "updated_at": now}
		inserted, err := db.Table(d.table).On(d.conn.Within(ctx)).InsertOrIgnore(ctx, row)
		if err != nil || inserted > 0 {
			return nil, err
		}

		// A locking read sees the row that won even when it's newer than
		// the snapshot of the transaction it runs in.
		earlier, err := d.pair(ctx, feature, scope).SharedLock().Pluck[string](ctx, "value")
		if err != nil {
			return nil, err
		}
		if len(earlier) > 0 {
			return []byte(earlier[0]), nil
		}
	}

	return nil, fmt.Errorf("feature: can't store the value of %s for %s: another process keeps deleting it", feature, scope)
}

func (d *DatabaseStore) Set(ctx context.Context, feature, scope string, value []byte) error {
	now := appscope.Now(ctx)
	row := db.Values{"name": feature, "scope": scope, "value": string(value), "created_at": now, "updated_at": now}
	_, err := db.Table(d.table).On(d.conn.Within(ctx)).Upsert(ctx, []db.Values{row}, []string{"name", "scope"}, []string{"value", "updated_at"})

	return err
}

func (d *DatabaseStore) UpdateAll(ctx context.Context, feature string, value []byte) error {
	_, err := db.Table(d.table).On(d.conn.Within(ctx)).Where("name", "=", feature).Update(ctx, db.Values{"value": string(value), "updated_at": appscope.Now(ctx)})

	return err
}

func (d *DatabaseStore) Forget(ctx context.Context, feature, scope string) error {
	_, err := d.pair(ctx, feature, scope).Delete(ctx)

	return err
}

func (d *DatabaseStore) Purge(ctx context.Context, features ...string) error {
	if len(features) == 0 {
		return nil
	}
	_, err := db.Table(d.table).On(d.conn.Within(ctx)).WhereIn("name", features).Delete(ctx)

	return err
}

func (d *DatabaseStore) Names(ctx context.Context) ([]string, error) {
	return db.Table(d.table).On(d.conn.Within(ctx)).Distinct().Pluck[string](ctx, "name")
}

func (d *DatabaseStore) pair(ctx context.Context, feature, scope string) *db.Query {
	return db.Table(d.table).On(d.conn.Within(ctx)).Where("name", "=", feature).Where("scope", "=", scope)
}
