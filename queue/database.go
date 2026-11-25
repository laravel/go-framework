package queue

import (
	"context"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/internal/querylog"
	"go.laravel.com/internal/scope"
)

const (
	bulkRows   = 500
	candidates = 5
)

// DatabaseDriver keeps jobs in a database table with Laravel's columns:
// id, queue, payload, attempts, reserved_at, available_at, and created_at,
// where the times are Unix seconds. Several workers may share the table:
// each job goes to one of them.
type DatabaseDriver struct {
	conn  *db.DB
	table string
}

// NewDatabaseDriver returns a driver that keeps jobs in table, such as
// jobs, on conn.
func NewDatabaseDriver(conn *db.DB, table string) *DatabaseDriver {
	return &DatabaseDriver{conn: conn, table: table}
}

// seconds rounds a delay up to whole seconds, so a job never runs early.
func seconds(d time.Duration) int64 {
	return int64((max(d, 0) + time.Second - 1) / time.Second)
}

func (d *DatabaseDriver) row(queue string, payload []byte, available, created int64) db.Values {
	return db.Values{"queue": queue, "payload": string(payload), "attempts": 0, "available_at": available, "created_at": created}
}

func (d *DatabaseDriver) Push(ctx context.Context, queue string, payload []byte, delay time.Duration) error {
	now := scope.Now(ctx).Unix()

	return db.Table(d.table).On(d.conn).Insert(ctx, d.row(queue, payload, now+seconds(delay), now))
}

func (d *DatabaseDriver) PushBulk(ctx context.Context, queue string, payloads [][]byte) error {
	now := scope.Now(ctx).Unix()
	for start := 0; start < len(payloads); start += bulkRows {
		chunk := payloads[start:min(start+bulkRows, len(payloads))]
		rows := make([]db.Values, len(chunk))
		for i, payload := range chunk {
			rows[i] = d.row(queue, payload, now, now)
		}
		if err := db.Table(d.table).On(d.conn).Insert(ctx, rows...); err != nil {
			return err
		}
	}

	return nil
}

// available selects the jobs a worker may take now: those due and not
// reserved, and those whose reservation lapsed.
func available(now int64) func(q *db.Query) *db.Query {
	return func(q *db.Query) *db.Query {
		return q.WhereGroup(func(q *db.Query) *db.Query {
			return q.WhereNull("reserved_at").Where("available_at", "<=", now)
		}).OrWhere("reserved_at", "<=", now-int64(Lease/time.Second))
	}
}

// Reserve takes a candidate by bumping its attempts only when they're still
// what it read, so of several workers that race for one job, one wins.
func (d *DatabaseDriver) Reserve(ctx context.Context, queues []string) (Reserved, error) {
	for _, queue := range queues {
		for {
			now := scope.Now(ctx).Unix()
			var found []struct {
				ID       int64
				Attempts int
			}
			// Workers look every few seconds, so the debug log shows the
			// queries that claim a job, not every look.
			err := db.Table(d.table).On(d.conn).Select("id", "attempts").Where("queue", "=", queue).WhereGroup(available(now)).
				OrderBy("id").Limit(candidates).Get(querylog.Quiet(ctx), &found)
			if err != nil {
				return nil, err
			}
			if len(found) == 0 {
				break
			}
			for _, candidate := range found {
				job, err := d.claim(ctx, candidate.ID, candidate.Attempts, now)
				if job != nil || err != nil {
					return job, err
				}
			}
		}
	}

	return nil, nil
}

func (d *DatabaseDriver) claim(ctx context.Context, id int64, attempts int, now int64) (Reserved, error) {
	claimed, err := d.attempt(id, attempts).WhereGroup(available(now)).
		Update(ctx, db.Values{"attempts": db.Raw("attempts + 1"), "reserved_at": now})
	if err != nil || claimed == 0 {
		return nil, err
	}

	var rows []struct {
		Queue   string
		Payload string
	}
	if err := d.attempt(id, attempts+1).Select("queue", "payload").Get(ctx, &rows); err != nil || len(rows) == 0 {
		return nil, err
	}

	return &databaseJob{driver: d, id: id, queue: rows[0].Queue, payload: []byte(rows[0].Payload), attempts: attempts + 1}, nil
}

// attempt selects the job's row as long as its attempts are attempts, so a
// worker whose reservation lapsed and was taken leaves the row alone.
func (d *DatabaseDriver) attempt(id int64, attempts int) *db.Query {
	return db.Table(d.table).On(d.conn).Where("id", "=", id).Where("attempts", "=", attempts)
}

func (d *DatabaseDriver) Clear(ctx context.Context, queue string) (int64, error) {
	return db.Table(d.table).On(d.conn).Where("queue", "=", queue).Delete(ctx)
}

func (d *DatabaseDriver) Sizes(ctx context.Context, queue string) (Sizes, error) {
	now := scope.Now(ctx).Unix()
	jobs := db.Table(d.table).On(d.conn).Where("queue", "=", queue)
	pending := jobs.WhereGroup(available(now))

	var sizes Sizes
	var err error
	count := func(q *db.Query) int64 {
		if err != nil {
			return 0
		}
		var n int
		n, err = q.Count(ctx)

		return int64(n)
	}
	sizes.Pending = count(pending)
	sizes.Delayed = count(jobs.WhereNull("reserved_at").Where("available_at", ">", now))
	sizes.Reserved = count(jobs.Where("reserved_at", ">", now-int64(Lease/time.Second)))
	if err != nil {
		return Sizes{}, err
	}
	oldest, err := pending.OrderBy("id").Limit(1).Pluck[int64](ctx, "created_at")
	if err != nil {
		return Sizes{}, err
	}
	if len(oldest) > 0 {
		sizes.OldestPending = time.Unix(oldest[0], 0)
	}

	return sizes, nil
}

type databaseJob struct {
	driver   *DatabaseDriver
	id       int64
	queue    string
	payload  []byte
	attempts int
}

func (j *databaseJob) Queue() string   { return j.queue }
func (j *databaseJob) Payload() []byte { return j.payload }
func (j *databaseJob) Attempts() int   { return j.attempts }

func (j *databaseJob) Renew(ctx context.Context) (bool, error) {
	renewed, err := j.driver.attempt(j.id, j.attempts).WhereNotNull("reserved_at").
		Update(ctx, db.Values{"reserved_at": scope.Now(ctx).Unix()})

	return renewed > 0, err
}

func (j *databaseJob) Delete(ctx context.Context) (bool, error) {
	deleted, err := j.driver.attempt(j.id, j.attempts).Delete(ctx)

	return deleted > 0, err
}

func (j *databaseJob) Release(ctx context.Context, delay time.Duration) (bool, error) {
	released, err := j.driver.attempt(j.id, j.attempts).
		Update(ctx, db.Values{"reserved_at": nil, "available_at": scope.Now(ctx).Unix() + seconds(delay)})

	return released > 0, err
}
