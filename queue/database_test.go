package queue

import (
	"testing"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
)

// queueDatabase opens an SQLite database with an empty jobs table.
func queueDatabase(t *testing.T) *db.DB {
	t.Helper()
	conn, err := db.Open(db.Config{URL: "sqlite:queue.sqlite", BasePath: t.TempDir()}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	err = conn.Schema().Create(t.Context(), "jobs", func(table *db.Blueprint) {
		table.ID()
		table.String("queue").Index()
		table.LongText("payload")
		table.Integer("attempts").Default(0)
		table.Timestamp("reserved_at").Nullable()
		table.Timestamp("available_at")
		table.Timestamp("created_at")
	})
	if err != nil {
		t.Fatal(err)
	}

	return conn
}

// TestALapsedReservationOnOneQueueStaysOnItsQueue locks in that available
// applies its queue filter to both the available and the lapsed reservation
// conditions. A worker or Sizes looking at another queue must not see or take
// a job whose reservation lapsed on this one.
func TestALapsedReservationOnOneQueueStaysOnItsQueue(t *testing.T) {
	conn := queueDatabase(t)
	ctx := conn.Context(t.Context())
	driver := NewDatabaseDriver(conn, "jobs")
	q, err := New(Config{
		Default:     "database",
		Connections: map[string]Connection{"database": {Driver: driver}},
	})
	if err != nil {
		t.Fatal(err)
	}
	w, err := q.Worker("database")
	if err != nil {
		t.Fatal(err)
	}
	if err := driver.Push(ctx, "listeners", []byte("listeners"), 0); err != nil {
		t.Fatal(err)
	}
	if err := driver.Push(ctx, "emails", []byte("emails"), 0); err != nil {
		t.Fatal(err)
	}
	// Lapse the listeners job's reservation, leaving it available to its own
	// queue again.
	lapsed := time.Now().Add(-Lease - time.Minute)
	updated, err := db.Table("jobs").On(conn).Where("queue", "=", "listeners").
		Update(ctx, db.Values{"attempts": 1, "reserved_at": lapsed})
	if err != nil || updated != 1 {
		t.Fatalf("lapsing the listeners reservation updated %d rows, %v", updated, err)
	}

	// Sizes for emails counts only the emails job, not the lapsed listeners
	// reservation.
	sizes, ok, err := q.Sizes(ctx, "database", "emails")
	if err != nil || !ok {
		t.Fatalf("Sizes returned %+v, %t, %v", sizes, ok, err)
	}
	if sizes.Pending != 1 || sizes.Delayed != 0 || sizes.Reserved != 0 {
		t.Errorf("Sizes(emails) returned %+v, want 1 pending and nothing else", sizes)
	}
	sizes, _, err = q.Sizes(ctx, "database", "listeners")
	if err != nil {
		t.Fatal(err)
	}
	if sizes.Pending != 1 || sizes.Reserved != 0 {
		t.Errorf("Sizes(listeners) returned %+v, want its lapsed reservation pending", sizes)
	}

	// A worker on emails takes the email job, not the lapsed listeners job.
	job, err := w.Reserve(ctx, []string{"emails"})
	if err != nil {
		t.Fatal(err)
	}
	if job == nil || string(job.Payload()) != "emails" || job.Queue() != "emails" {
		t.Fatalf("Reserve(emails) returned %v, want the emails job", job)
	}

	// The lapsed reservation is still available to its own queue.
	job, err = w.Reserve(ctx, []string{"listeners"})
	if err != nil {
		t.Fatal(err)
	}
	if job == nil || string(job.Payload()) != "listeners" || job.Attempts() != 2 {
		t.Fatalf("Reserve(listeners) returned %v, want the lapsed listeners job on its second attempt", job)
	}

	sizes, _, err = q.Sizes(ctx, "database", "emails")
	if err != nil {
		t.Fatal(err)
	}
	if sizes.Pending != 0 || sizes.Reserved != 1 || sizes.Delayed != 0 {
		t.Errorf("Sizes(emails) returned %+v after reserving it, want 1 reserved", sizes)
	}
}
