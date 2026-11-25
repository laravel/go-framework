package queue

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"time"

	"github.com/laravel/go-framework/db"
	"github.com/laravel/go-framework/internal/scope"
)

// FailedJobs keeps the jobs that failed for good in a database table with
// Laravel's columns: id, job_id, connection, queue, payload, error, and
// failed_at, a date-time. queue:failed lists them, and queue:retry runs
// them again.
type FailedJobs struct {
	conn  *db.DB
	table string
}

// NewFailedJobs returns the failed jobs kept in table, such as failed_jobs,
// on conn.
func NewFailedJobs(conn *db.DB, table string) *FailedJobs {
	return &FailedJobs{conn: conn, table: table}
}

// A FailedJob is a job that failed for good.
type FailedJob struct {
	ID         JobID
	Connection string
	Queue      string
	// Payload is the job as it was queued.
	Payload []byte
	// Error is the message of the error it failed with.
	Error    string
	FailedAt time.Time
}

// Name is the job's name, read from its payload, or "" when the payload
// can't be read.
func (j FailedJob) Name() string {
	var p struct {
		Job string `json:"job"`
	}
	_ = json.Unmarshal(j.Payload, &p)

	return p.Job
}

type failedRow struct {
	JobID      string
	Connection string
	Queue      string
	Payload    string
	Error      string
	FailedAt   time.Time
}

func (r failedRow) job() FailedJob {
	return FailedJob{ID: JobID(r.JobID), Connection: r.Connection, Queue: r.Queue, Payload: []byte(r.Payload), Error: r.Error, FailedAt: r.FailedAt}
}

var failedColumns = []string{"job_id", "connection", "queue", "payload", "error", "failed_at"}

func (f *FailedJobs) record(ctx context.Context, job FailedJob) error {
	if _, err := f.Forget(ctx, job.ID); err != nil {
		return err
	}

	return db.Table(f.table).On(f.conn).Insert(ctx, db.Values{
		"job_id":     string(job.ID),
		"connection": job.Connection,
		"queue":      job.Queue,
		"payload":    string(job.Payload),
		"error":      job.Error,
		"failed_at":  job.FailedAt,
	})
}

// All returns the failed jobs, the most recent first.
func (f *FailedJobs) All(ctx context.Context) ([]FailedJob, error) {
	var rows []failedRow
	if err := db.Table(f.table).On(f.conn).Select(failedColumns...).OrderByDesc("id").Get(ctx, &rows); err != nil {
		return nil, err
	}
	jobs := make([]FailedJob, len(rows))
	for i, row := range rows {
		jobs[i] = row.job()
	}

	return jobs, nil
}

// Find returns the failed job with the ID, and reports false when there is
// none.
func (f *FailedJobs) Find(ctx context.Context, id JobID) (FailedJob, bool, error) {
	var rows []failedRow
	if err := db.Table(f.table).On(f.conn).Select(failedColumns...).Where("job_id", "=", string(id)).Get(ctx, &rows); err != nil || len(rows) == 0 {
		return FailedJob{}, false, err
	}

	return rows[0].job(), true, nil
}

// Forget deletes the failed job with the ID, and reports whether there was
// one.
func (f *FailedJobs) Forget(ctx context.Context, id JobID) (bool, error) {
	deleted, err := db.Table(f.table).On(f.conn).Where("job_id", "=", string(id)).Delete(ctx)

	return deleted > 0, err
}

// Flush deletes the jobs that failed before the time, or every failed job
// when before is the zero time, and returns how many it deleted.
func (f *FailedJobs) Flush(ctx context.Context, before time.Time) (int64, error) {
	q := db.Table(f.table).On(f.conn)
	if !before.IsZero() {
		q = q.Where("failed_at", "<", before)

	}

	return q.Delete(ctx)
}

// Retry puts the failed job back on its connection and queue with all its
// tries, and deletes it from the failed jobs.
func (q *Queue) Retry(ctx context.Context, job FailedJob) error {
	conn, ok := q.shared.cfg.Connections[job.Connection]
	if !ok {
		return fmt.Errorf("queue: the job's connection %s isn't a queue connection anymore", job.Connection)
	}
	p, err := decodePayload(job.Payload)
	if err != nil {
		return err
	}
	p.DispatchedAt = scope.Now(ctx).Unix()
	data, err := p.encode()
	if err != nil {
		return err
	}
	if conn.Driver == SyncDriver {
		err = q.runOnce(ctx, routed{p: p, options: q.options(p.Job, p.Data), connection: job.Connection, queue: job.Queue})
	} else {
		err = conn.Driver.Push(ctx, job.Queue, data, 0)
	}
	if err != nil {
		return err
	}
	if failed := q.shared.cfg.Failed; failed != nil {
		_, err = failed.Forget(ctx, job.ID)
	}

	return err
}
