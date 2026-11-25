package cache

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/laravel/go-framework/db"
	"github.com/laravel/go-framework/internal/scope"
)

// DatabaseStore keeps values in a database table that every server shares,
// and locks in a second table. The tables have Laravel's columns: key,
// value, and expiration for values, and key, owner, and expiration for
// locks, where expiration is a date-time. A lifetime rounds up to the
// connection's time precision, so a value lives at least its lifetime.
//
// The store deletes expired rows about once an hour. Inside a transaction
// on the store's connection, its writes join the transaction, and roll
// back with it.
type DatabaseStore struct {
	conn      *db.DB
	table     string
	lockTable string
	// pruned is when expired rows were last deleted, in Unix seconds.
	pruned atomic.Int64
}

// NewDatabaseStore returns a store that keeps values in table and locks in
// lockTable, such as cache and cache_locks.
func NewDatabaseStore(conn *db.DB, table, lockTable string) *DatabaseStore {
	d := &DatabaseStore{conn: conn, table: table, lockTable: lockTable}
	d.pruned.Store(time.Now().Unix())

	return d
}

// expiration returns when a value written now with ttl expires. It rounds
// up to the connection's precision, which would otherwise truncate the
// time and shorten the value's life.
func (d *DatabaseStore) expiration(now time.Time, ttl time.Duration) time.Time {
	expires := now.Add(ttl)
	if truncated := expires.Truncate(d.conn.TimePrecision()); !truncated.Equal(expires) {
		return truncated.Add(d.conn.TimePrecision())
	}

	return expires
}

func (d *DatabaseStore) Get(ctx context.Context, key string) ([]byte, error) {
	var rows []struct {
		Value      string
		Expiration time.Time
	}
	err := db.Table(d.table).On(d.conn.Within(ctx)).Select("value", "expiration").Where("key", "=", key).Get(ctx, &rows)
	if err != nil || len(rows) == 0 || !rows[0].Expiration.After(scope.Now(ctx)) {
		return nil, err
	}

	return []byte(rows[0].Value), nil
}

func (d *DatabaseStore) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	now := scope.Now(ctx)
	row := db.Values{"key": key, "value": string(value), "expiration": d.expiration(now, ttl)}
	if _, err := db.Table(d.table).On(d.conn.Within(ctx)).Upsert(ctx, []db.Values{row}, []string{"key"}, nil); err != nil {
		return err
	}
	d.prune(ctx, now)

	return nil
}

func (d *DatabaseStore) CompareAndSwap(ctx context.Context, key string, old, value []byte, ttl time.Duration) (bool, error) {
	now := scope.Now(ctx)
	expires := d.expiration(now, ttl)
	values := db.Values{"value": string(value), "expiration": expires}

	if old == nil {
		inserted, err := db.Table(d.table).On(d.conn.Within(ctx)).InsertOrIgnore(ctx, db.Values{"key": key, "value": string(value), "expiration": expires})
		if err != nil || inserted > 0 {
			return inserted > 0, err
		}

		// The key has a row, which may have expired and may be replaced.
		replaced, err := db.Table(d.table).On(d.conn.Within(ctx)).Where("key", "=", key).Where("expiration", "<=", now).Update(ctx, values)
		if err != nil || replaced == 0 {
			return false, err
		}
		d.prune(ctx, now)

		return true, nil
	}

	// A MySQL text column compares by its collation, which may ignore case
	// and accents, and the swap must match the exact bytes.
	var current any = string(old)
	if dialect := d.conn.Dialect(); dialect == db.MySQL || dialect == db.MariaDB {
		current = db.Raw("cast(? as binary)", string(old))
	}
	live := db.Table(d.table).On(d.conn.Within(ctx)).Where("key", "=", key).Where("value", "=", current).Where("expiration", ">", now)
	swapped, err := live.Update(ctx, values)

	return swapped > 0, err
}

// Increment runs in a transaction that locks the row, as Laravel's
// database store does, so increments that race add up.
func (d *DatabaseStore) Increment(ctx context.Context, key string, by int64) (int64, bool, error) {
	var total int64
	var found bool
	err := db.Transaction(d.conn.Within(ctx).Context(ctx), func(ctx context.Context) error {
		rows, err := db.Table(d.table).Where("key", "=", key).Where("expiration", ">", scope.Now(ctx)).LockForUpdate().Pluck[string](ctx, "value")
		if err != nil || len(rows) == 0 {
			return err
		}

		value, n, err := incremented([]byte(rows[0]), by)
		if err != nil {
			return err
		}
		total, found = n, true
		_, err = db.Table(d.table).Where("key", "=", key).Update(ctx, db.Values{"value": string(value)})

		return err
	})

	return total, found, err
}

func (d *DatabaseStore) Forget(ctx context.Context, key string) error {
	_, err := db.Table(d.table).On(d.conn.Within(ctx)).Where("key", "=", key).Delete(ctx)

	return err
}

func (d *DatabaseStore) Flush(ctx context.Context) error {
	_, err := db.Table(d.table).On(d.conn.Within(ctx)).Delete(ctx)

	return err
}

// AcquireLock inserts the lock's row, or takes over a row whose lock has
// expired or that owner already holds.
func (d *DatabaseStore) AcquireLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	now := scope.Now(ctx)
	expires := d.expiration(now, ttl)

	inserted, err := db.Table(d.lockTable).On(d.conn.Within(ctx)).InsertOrIgnore(ctx, db.Values{"key": name, "owner": owner, "expiration": expires})
	if err != nil || inserted > 0 {
		return inserted > 0, err
	}

	taken, err := db.Table(d.lockTable).On(d.conn.Within(ctx)).
		Where("key", "=", name).
		WhereGroup(func(q *db.Query) *db.Query {
			return q.Where("owner", "=", owner).OrWhere("expiration", "<=", now)
		}).
		Update(ctx, db.Values{"owner": owner, "expiration": expires})
	if err != nil || taken == 0 {
		return false, err
	}
	d.prune(ctx, now)

	return true, nil
}

func (d *DatabaseStore) ReleaseLock(ctx context.Context, name, owner string) (bool, error) {
	q := db.Table(d.lockTable).On(d.conn.Within(ctx)).Where("key", "=", name).Where("expiration", ">", scope.Now(ctx))
	if owner != "" {
		q = q.Where("owner", "=", owner)
	}
	deleted, err := q.Delete(ctx)

	return deleted > 0, err
}

func (d *DatabaseStore) LockOwner(ctx context.Context, name string) (string, error) {
	owners, err := db.Table(d.lockTable).On(d.conn.Within(ctx)).Where("key", "=", name).Where("expiration", ">", scope.Now(ctx)).Pluck[string](ctx, "owner")
	if err != nil || len(owners) == 0 {
		return "", err
	}

	return owners[0], nil
}

// Prune deletes every expired value and lock now.
func (d *DatabaseStore) Prune(ctx context.Context) error {
	now := scope.Now(ctx)
	d.pruned.Store(now.Unix())

	return d.deleteExpired(ctx, now)
}

// prune deletes expired values and locks when an hour has passed since it
// last did. Of several writes that find the hour has passed, one prunes.
// Pruning is housekeeping that the write it follows doesn't depend on, so
// a failure waits for the next hour's try rather than failing the write.
func (d *DatabaseStore) prune(ctx context.Context, now time.Time) {
	last := d.pruned.Load()
	if now.Unix()-last < 3600 || !d.pruned.CompareAndSwap(last, now.Unix()) {
		return
	}

	_ = d.deleteExpired(ctx, now)
}

func (d *DatabaseStore) deleteExpired(ctx context.Context, now time.Time) error {
	_, valuesErr := db.Table(d.table).On(d.conn.Within(ctx)).Where("expiration", "<=", now).Delete(ctx)
	_, locksErr := db.Table(d.lockTable).On(d.conn.Within(ctx)).Where("expiration", "<=", now).Delete(ctx)

	return errors.Join(valuesErr, locksErr)
}
