package model_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/model"
)

type Author struct {
	ID        int64
	Name      string
	Notes     []Note `model:"has_many"`
	DeletedAt *time.Time
}

func (Author) TableName() string { return "modeltest_authors" }

type Note struct {
	ID        int64
	AuthorID  int64
	Body      string
	Author    *Author `model:"belongs_to"`
	DeletedAt *time.Time
	UpdatedAt *time.Time
}

func (Note) TableName() string { return "modeltest_notes" }

type lockedNote struct {
	ID        int64
	AuthorID  int64
	Body      string
	DeletedAt *time.Time
}

func (lockedNote) TableName() string { return "modeltest_notes" }

func (n *lockedNote) Deleting(context.Context) error {
	if n.Body == "locked" {
		return errors.New("locked")
	}

	return nil
}

func TestSoftDeleteHidesARowUntilItIsRestoredOrForced(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		ctx := conn.Context(t.Context())
		id, timestamp := "integer primary key autoincrement", "datetime"
		switch conn.Dialect() {
		case db.Postgres:
			id, timestamp = "bigserial primary key", "timestamp(6)"
		case db.MySQL, db.MariaDB:
			id, timestamp = "bigint unsigned auto_increment primary key", "datetime(6)"
		}
		for _, statement := range []string{
			"drop table if exists modeltest_notes",
			"drop table if exists modeltest_authors",
			"create table modeltest_authors (id " + id + ", name varchar(255) not null, deleted_at " + timestamp + " null)",
			"create table modeltest_notes (id " + id + ", author_id bigint not null, body varchar(255) not null, deleted_at " + timestamp + " null, updated_at " + timestamp + " null)",
		} {
			if _, err := conn.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}

		ada := Author{Name: "Ada"}
		if err := model.Create(ctx, &ada); err != nil {
			t.Fatal(err)
		}
		keep := Note{AuthorID: ada.ID, Body: "Keep"}
		drop := Note{AuthorID: ada.ID, Body: "Drop"}
		for _, note := range []*Note{&keep, &drop} {
			if err := model.Create(ctx, note); err != nil {
				t.Fatal(err)
			}
		}

		var heard []string
		ctx = withEvents(ctx, []event.Listener{
			event.Listen(func(_ context.Context, e model.Deleted[Note]) error {
				heard = append(heard, "deleted "+e.Model.Body)
				return nil
			}),
			event.Listen(func(_ context.Context, e model.Restored[Note]) error {
				heard = append(heard, "restored "+e.Model.Body)
				return nil
			}),
		})

		if err := model.Delete(ctx, &drop); err != nil {
			t.Fatal(err)
		}
		if drop.DeletedAt == nil || drop.UpdatedAt == nil {
			t.Fatalf("Delete left deleted_at %v and updated_at %v, want both set", drop.DeletedAt, drop.UpdatedAt)
		}
		if _, err := model.Find[Note](ctx, drop.ID); !db.IsNotFound(err) {
			t.Fatalf("Find of a soft-deleted note returned %v, want not found", err)
		}
		if n, err := model.Query[Note]().Count(ctx); err != nil || n != 1 {
			t.Fatalf("visible notes = %d, %v, want 1", n, err)
		}
		trashed, err := model.Query[Note]().OnlyTrashed().Pluck[string](ctx, "body")
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"Drop"}, trashed); diff != "" {
			t.Errorf("OnlyTrashed differs (-want +got):\n%s", diff)
		}
		all, err := model.Query[Note]().WithTrashed().OrderBy("id").Pluck[string](ctx, "body")
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"Keep", "Drop"}, all); diff != "" {
			t.Errorf("WithTrashed differs (-want +got):\n%s", diff)
		}

		loaded, err := model.Query[Author]().With("notes").First(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"Keep"}, noteBodies(loaded.Notes)); diff != "" {
			t.Errorf("eager notes differ (-want +got):\n%s", diff)
		}
		if err := model.Delete(ctx, &ada); err != nil {
			t.Fatal(err)
		}
		note, err := model.Query[Note]().With("author").WhereEq("body", "Keep").First(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if note.Author != nil {
			t.Errorf("a soft-deleted author loaded as %+v", note.Author)
		}

		if err := model.Restore(ctx, &drop); err != nil {
			t.Fatal(err)
		}
		if drop.DeletedAt != nil {
			t.Errorf("Restore left deleted_at %v", drop.DeletedAt)
		}
		if _, err := model.Find[Note](ctx, drop.ID); err != nil {
			t.Fatalf("Find after Restore: %v", err)
		}
		if diff := cmp.Diff([]string{"deleted Drop", "restored Drop"}, heard); diff != "" {
			t.Errorf("events differ (-want +got):\n%s", diff)
		}

		// A query delete marks rows. ForceDelete removes the deleted ones.
		if n, err := model.Query[Note]().Delete(ctx); err != nil || n != 2 {
			t.Fatalf("query Delete affected %d, %v, want 2", n, err)
		}
		if n, err := db.Table("modeltest_notes").Count(ctx); err != nil || n != 2 {
			t.Fatalf("rows after soft delete = %d, %v, want 2", n, err)
		}
		if n, err := model.Query[Note]().Update(ctx, db.Values{"body": "Changed"}); err != nil || n != 0 {
			t.Fatalf("Update of deleted notes affected %d, %v, want 0", n, err)
		}
		if n, err := model.Query[Note]().ForceDelete(ctx); err != nil || n != 0 {
			t.Fatalf("ForceDelete of visible notes affected %d, %v, want 0", n, err)
		}
		if n, err := model.Query[Note]().OnlyTrashed().ForceDelete(ctx); err != nil || n != 2 {
			t.Fatalf("ForceDelete of trashed notes affected %d, %v, want 2", n, err)
		}
		if n, err := db.Table("modeltest_notes").Count(ctx); err != nil || n != 0 {
			t.Fatalf("rows after ForceDelete = %d, %v, want 0", n, err)
		}

		again := Note{AuthorID: ada.ID, Body: "Again"}
		if err := model.Create(ctx, &again); err != nil {
			t.Fatal(err)
		}
		if err := model.Delete(ctx, &again); err != nil {
			t.Fatal(err)
		}
		copied := model.Replicate(again)
		if copied.ID != 0 || copied.DeletedAt != nil || copied.Body != "Again" {
			t.Errorf("Replicate = %+v, want the body without the id and deleted_at", copied)
		}
		sql, _, err := model.Query[Note]().ToSQL(ctx)
		if err != nil || !strings.Contains(strings.ToLower(sql), "deleted_at") {
			t.Errorf("ToSQL = %q, %v, want the deleted_at condition", sql, err)
		}

		locked := lockedNote{AuthorID: ada.ID, Body: "locked"}
		if err := model.Create(ctx, &locked); err != nil {
			t.Fatal(err)
		}
		if err := model.Delete(ctx, &locked); err == nil || err.Error() != "locked" {
			t.Fatalf("Delete of a locked note returned %v, want locked", err)
		}
		if n, err := model.Query[lockedNote]().Count(ctx); err != nil || n != 1 {
			t.Fatalf("a refused delete left %d notes, %v, want 1", n, err)
		}
	})
}

func noteBodies(notes []Note) []string {
	bodies := make([]string, len(notes))
	for i := range notes {
		bodies[i] = notes[i].Body
	}

	return bodies
}
