package model_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/model"
	"go.laravel.com/pagination"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

type Author struct {
	ID        int64
	Name      string
	DeletedAt *time.Time

	Books         []Book   `model:"has_many"`
	BooksCount    int      `model:"count"`
	HasBooks      bool     `model:"exists=books"`
	BooksMaxTitle string   `model:"max=books.title"`
	Reviews       []Review `model:"has_many_through,through=books.reviews"`
}

func (Author) TableName() string { return "modeltest_soft_authors" }

type Book struct {
	ID        int64
	AuthorID  int64
	Title     string
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt *time.Time

	Author  *Author  `model:"belongs_to"`
	Reviews []Review `model:"has_many"`
}

func (Book) TableName() string { return "modeltest_soft_books" }

type Review struct {
	ID        int64
	BookID    int64
	Body      string
	DeletedAt *time.Time
}

func (Review) TableName() string { return "modeltest_soft_reviews" }

// shelf runs test on each database with soft-deleting authors, books, and
// reviews. Ada wrote Engines and the trashed Notes, Brian wrote only the
// trashed Draft, and the trashed Cleo wrote Poems. Engines has the review
// great, Notes has lost, and Poems has fine and the trashed old.
func shelf(t *testing.T, test func(t *testing.T, ctx context.Context)) {
	t.Helper()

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
			"drop table if exists modeltest_soft_authors",
			"create table modeltest_soft_authors (id " + id + ", name varchar(255) not null unique, deleted_at " + timestamp + " null)",
			"drop table if exists modeltest_soft_books",
			"create table modeltest_soft_books (id " + id + ", author_id integer not null, title varchar(255) not null, created_at " + timestamp + " null, updated_at " + timestamp + " null, deleted_at " + timestamp + " null)",
			"drop table if exists modeltest_soft_reviews",
			"create table modeltest_soft_reviews (id " + id + ", book_id integer not null, body varchar(255) not null, deleted_at " + timestamp + " null)",
		} {
			if _, err := conn.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}

		for _, a := range []struct {
			name  string
			books map[string][]string
		}{
			{"Ada", map[string][]string{"Engines": {"great"}, "Notes": {"lost"}}},
			{"Brian", map[string][]string{"Draft": nil}},
			{"Cleo", map[string][]string{"Poems": {"fine", "old"}}},
		} {
			author := Author{Name: a.name}
			if err := model.Create(ctx, &author); err != nil {
				t.Fatal(err)
			}
			for title, reviews := range a.books {
				book := Book{AuthorID: author.ID, Title: title}
				if err := model.Create(ctx, &book); err != nil {
					t.Fatal(err)
				}
				for _, body := range reviews {
					review := Review{BookID: book.ID, Body: body}
					if err := model.Create(ctx, &review); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		trash[Author](t, ctx, "name", "Cleo")
		trash[Book](t, ctx, "title", "Notes")
		trash[Book](t, ctx, "title", "Draft")
		trash[Review](t, ctx, "body", "old")

		test(t, ctx)
	})
}

// trash soft deletes the T whose column holds value.
func trash[T any](t *testing.T, ctx context.Context, column, value string) {
	t.Helper()

	m, err := model.Query[T]().WhereEq(column, value).First(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := model.Delete(ctx, &m); err != nil {
		t.Fatal(err)
	}
}

func bookTitle(b Book) string    { return b.Title }
func authorName(a Author) string { return a.Name }
func reviewBody(r Review) string { return r.Body }

func TestDeleteTrashesASoftDeletingModel(t *testing.T) {
	shelf(t, func(t *testing.T, ctx context.Context) {
		engines, err := model.Query[Book]().WhereEq("title", "Engines").First(ctx)
		if err != nil {
			t.Fatal(err)
		}

		if err := model.Delete(ctx, &engines); err != nil {
			t.Fatal(err)
		}
		if engines.DeletedAt == nil || !engines.UpdatedAt.Equal(*engines.DeletedAt) {
			t.Fatalf("Delete left DeletedAt %v and UpdatedAt %v, want both the time it trashed the book", engines.DeletedAt, engines.UpdatedAt)
		}
		at := *engines.DeletedAt
		if _, err := model.Find[Book](ctx, engines.ID); !notFound(err) {
			t.Errorf("Find of a trashed book returned %v, want a NotFoundError", err)
		}
		if err := model.Delete(ctx, &engines); !notFound(err) {
			t.Errorf("deleting a trashed book returned %v, want a NotFoundError", err)
		}

		stored, err := model.Query[Book]().WithTrashed().Find(ctx, engines.ID)
		if err != nil || stored.DeletedAt == nil || !stored.DeletedAt.Equal(at) {
			t.Errorf("WithTrashed().Find read DeletedAt %v (%v), want %v", stored.DeletedAt, err, at)
		}
		if err := model.Refresh(ctx, &stored); err != nil {
			t.Errorf("Refresh of a trashed book returned %v", err)
		}
		if fresh, err := model.Fresh(ctx, &stored); err != nil || fresh.ID != engines.ID {
			t.Errorf("Fresh of a trashed book returned %d (%v)", fresh.ID, err)
		}

		if err := model.Restore(ctx, &engines); err != nil {
			t.Fatal(err)
		}
		if engines.DeletedAt != nil {
			t.Errorf("Restore left DeletedAt %v, want nil", engines.DeletedAt)
		}
		if _, err := model.Find[Book](ctx, engines.ID); err != nil {
			t.Errorf("Find of a restored book returned %v", err)
		}
		if err := model.Restore(ctx, &engines); err != nil {
			t.Errorf("restoring a book that isn't trashed returned %v, want nil", err)
		}

		if err := model.ForceDelete(ctx, &engines); err != nil {
			t.Fatal(err)
		}
		if _, err := model.Query[Book]().WithTrashed().Find(ctx, engines.ID); !notFound(err) {
			t.Errorf("WithTrashed().Find of a force-deleted book returned %v, want a NotFoundError", err)
		}
		if err := model.Restore(ctx, &engines); !notFound(err) {
			t.Errorf("restoring a force-deleted book returned %v, want a NotFoundError", err)
		}
	})
}

func TestQueriesLeaveOutTrashedModels(t *testing.T) {
	shelf(t, func(t *testing.T, ctx context.Context) {
		books, err := model.Query[Book]().OrderBy("title").Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"Engines", "Poems"}, names(books, bookTitle)); diff != "" {
			t.Errorf("books differ (-want +got):\n%s", diff)
		}

		// The trashed condition holds across OR, rather than joining its
		// last branch.
		either, err := model.Query[Book]().WhereEq("title", "Engines").OrWhereEq("title", "Notes").Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"Engines"}, names(either, bookTitle)); diff != "" {
			t.Errorf("books matching either title differ (-want +got):\n%s", diff)
		}

		all, err := model.Query[Book]().WithTrashed().OrderBy("title").Pluck[string](ctx, "title")
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"Draft", "Engines", "Notes", "Poems"}, all); diff != "" {
			t.Errorf("titles with trashed differ (-want +got):\n%s", diff)
		}
		trashed, err := model.Query[Book]().OnlyTrashed().Count(ctx)
		if err != nil || trashed != 2 {
			t.Errorf("OnlyTrashed().Count() = %d (%v), want 2", trashed, err)
		}

		page, err := model.Query[Book]().OrderBy("title").Paginate(ctx, pagination.Page{Number: 1, Size: 10})
		if err != nil {
			t.Fatal(err)
		}
		if page.Total() != 2 {
			t.Errorf("Paginate counted %d books, want 2", page.Total())
		}

		// A subquery of a soft-deleting model leaves out its trashed rows.
		live := model.Query[Author]().Select("id")
		count, err := model.Query[Book]().WithTrashed().WhereIn("author_id", live).Count(ctx)
		if err != nil || count != 3 {
			t.Errorf("books by authors that aren't trashed = %d (%v), want 3", count, err)
		}
	})
}

func TestQueryDeleteTrashesAndForceDeleteRemoves(t *testing.T) {
	shelf(t, func(t *testing.T, ctx context.Context) {
		trashed, err := model.Query[Book]().WithTrashed().Delete(ctx)
		if err != nil || trashed != 2 {
			t.Errorf("Delete trashed %d books (%v), want the 2 that weren't trashed", trashed, err)
		}
		if n, err := model.Query[Book]().WithTrashed().Count(ctx); err != nil || n != 4 {
			t.Errorf("Delete left %d rows (%v), want all 4", n, err)
		}

		restored, err := model.Query[Book]().WhereIn("title", []string{"Engines", "Notes"}).Restore(ctx)
		if err != nil || restored != 2 {
			t.Errorf("Restore restored %d books (%v), want 2", restored, err)
		}

		removed, err := model.Query[Book]().OnlyTrashed().ForceDelete(ctx)
		if err != nil || removed != 2 {
			t.Errorf("OnlyTrashed().ForceDelete removed %d books (%v), want 2", removed, err)
		}
		left, err := model.Query[Book]().WithTrashed().OrderBy("title").Pluck[string](ctx, "title")
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"Engines", "Notes"}, left); diff != "" {
			t.Errorf("books left differ (-want +got):\n%s", diff)
		}

		trash[Book](t, ctx, "title", "Notes")
		removed, err = model.Query[Book]().ForceDelete(ctx)
		if err != nil || removed != 2 {
			t.Errorf("ForceDelete removed %d books (%v), want both, trashed or not", removed, err)
		}
	})
}

func TestAggregatesLeaveOutTrashedModels(t *testing.T) {
	shelf(t, func(t *testing.T, ctx context.Context) {
		check := func(t *testing.T, name string, a Author, has bool, max string) {
			t.Helper()
			if a.HasBooks != has || a.BooksMaxTitle != max {
				t.Errorf("%s has books %v with max title %q, want %v and %q", name, a.HasBooks, a.BooksMaxTitle, has, max)
			}
		}
		// Notes, Ada's trashed book, would be her max title, and Draft,
		// Brian's only book, is trashed.
		for name, q := range map[string]*model.Builder[Author]{
			"inlined": model.Query[Author](),
			"grouped": model.Query[Author]().Distinct(),
		} {
			t.Run(name, func(t *testing.T) {
				authors, err := q.WithExists("books").WithMax("books", "title").OrderBy("name").Get(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if len(authors) != 2 {
					t.Fatalf("got %d authors, want 2", len(authors))
				}
				check(t, "Ada", authors[0], true, "Engines")
				check(t, "Brian", authors[1], false, "")
			})
		}

		for name, want := range map[string]struct {
			has bool
			max string
		}{"Ada": {true, "Engines"}, "Brian": {false, ""}} {
			author, err := model.Query[Author]().WhereEq("name", name).First(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := model.LoadExists(ctx, &author, "books"); err != nil {
				t.Fatal(err)
			}
			if err := model.LoadMax(ctx, &author, "books", "title"); err != nil {
				t.Fatal(err)
			}
			check(t, name, author, want.has, want.max)
		}
	})
}

func TestRelationshipsLeaveOutTrashedModels(t *testing.T) {
	shelf(t, func(t *testing.T, ctx context.Context) {
		authors, err := model.Query[Author]().
			With("books.author", "reviews").
			WithCount("books").
			OrderBy("name").
			Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"Ada", "Brian"}, names(authors, authorName)); diff != "" {
			t.Fatalf("authors differ (-want +got):\n%s", diff)
		}
		ada, brian := authors[0], authors[1]
		if diff := cmp.Diff([]string{"Engines"}, names(ada.Books, bookTitle)); diff != "" {
			t.Errorf("Ada's books differ (-want +got):\n%s", diff)
		}
		if ada.BooksCount != 1 || brian.BooksCount != 0 {
			t.Errorf("book counts are %d and %d, want 1 and 0", ada.BooksCount, brian.BooksCount)
		}
		// lost is a review of the trashed Notes.
		if diff := cmp.Diff([]string{"great"}, names(ada.Reviews, reviewBody)); diff != "" {
			t.Errorf("Ada's reviews differ (-want +got):\n%s", diff)
		}

		withTrashed, err := model.Query[Author]().
			WithQuery("books", func(q *model.Builder[Book]) *model.Builder[Book] { return q.WithTrashed().OrderBy("title") }).
			WhereEq("name", "Ada").
			First(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"Engines", "Notes"}, names(withTrashed.Books, bookTitle)); diff != "" {
			t.Errorf("Ada's books with trashed differ (-want +got):\n%s", diff)
		}

		// A book's trashed author loads as nil.
		poems, err := model.Query[Book]().With("author").WhereEq("title", "Poems").First(ctx)
		if err != nil || poems.Author != nil {
			t.Errorf("Poems loaded author %v (%v), want nil for the trashed Cleo", poems.Author, err)
		}

		writers, err := model.Query[Author]().WithTrashed().Has("books").OrderBy("name").Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"Ada", "Cleo"}, names(writers, authorName)); diff != "" {
			t.Errorf("authors with books differ (-want +got):\n%s", diff)
		}
		drafters, err := model.Query[Author]().
			WhereHas("books", func(q *model.Builder[Book]) *model.Builder[Book] { return q.OnlyTrashed() }).
			OrderBy("name").
			Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"Ada", "Brian"}, names(drafters, authorName)); diff != "" {
			t.Errorf("authors with trashed books differ (-want +got):\n%s", diff)
		}

		related, err := model.Related[Book](&ada, "books").WithTrashed().OrderBy("title").Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"Engines", "Notes"}, names(related, bookTitle)); diff != "" {
			t.Errorf("Ada's related books with trashed differ (-want +got):\n%s", diff)
		}
	})
}

func TestSoftDeletesDispatchEvents(t *testing.T) {
	shelf(t, func(t *testing.T, ctx context.Context) {
		var seen []string
		ctx = withEvents(ctx, []event.Listener{
			event.Listen(func(_ context.Context, e model.Deleted[Book]) error {
				seen = append(seen, "deleted "+e.Model.Title+" trashed="+boolString(e.Model.DeletedAt != nil))
				return nil
			}),
			event.Listen(func(_ context.Context, e model.Restored[Book]) error {
				seen = append(seen, "restored "+e.Model.Title+" trashed="+boolString(e.Model.DeletedAt != nil))
				return nil
			}),
			event.Listen(func(_ context.Context, e model.ForceDeleted[Book]) error {
				seen = append(seen, "force deleted "+e.Model.Title)
				return nil
			}),
		})
		engines, err := model.Query[Book]().WhereEq("title", "Engines").First(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, write := range []func(context.Context, *Book) error{model.Delete[Book], model.Restore[Book], model.ForceDelete[Book]} {
			if err := write(ctx, &engines); err != nil {
				t.Fatal(err)
			}
		}

		want := []string{"deleted Engines trashed=true", "restored Engines trashed=false", "deleted Engines trashed=false", "force deleted Engines"}
		if diff := cmp.Diff(want, seen); diff != "" {
			t.Errorf("events differ (-want +got):\n%s", diff)
		}
	})
}

func notFound(err error) bool {
	_, ok := errors.AsType[*db.NotFoundError](err)

	return ok
}

func boolString(b bool) string {
	if b {
		return "true"
	}

	return "false"
}

func TestRulesCountTrashedModelsUnlessAskedNotTo(t *testing.T) {
	shelf(t, func(t *testing.T, ctx context.Context) {
		type form struct {
			Name     string `json:"name"`
			Fresh    string `json:"fresh"`
			AuthorID int64  `json:"author_id"`
			LiveID   int64  `json:"live_id"`
		}
		cleo, err := model.Query[Author]().OnlyTrashed().First(ctx)
		if err != nil {
			t.Fatal(err)
		}
		f := &form{Name: "Cleo", Fresh: "Cleo", AuthorID: cleo.ID, LiveID: cleo.ID}
		rules := validation.For(f,
			rule.Field(&f.Name, model.Unique[Author]("name")),
			rule.Field(&f.Fresh, model.Unique[Author]("name").WithoutTrashed()),
			rule.Field(&f.AuthorID, model.Exists[Author]()),
			rule.Field(&f.LiveID, model.Exists[Author]().WithoutTrashed()),
		)

		errs, err := validation.Validator{Rules: rules}.Validate(ctx, validation.Input{Target: f})
		if err != nil {
			t.Fatal(err)
		}
		for field, fails := range map[string]bool{"name": true, "fresh": false, "author_id": false, "live_id": true} {
			if got := len(errs.Messages(field)) > 0; got != fails {
				t.Errorf("%s failed = %t, want %t: %v", field, got, fails, errs)
			}
		}
	})
}

func TestTrashedReadsPanicForModelsThatDontSoftDelete(t *testing.T) {
	for name, read := range map[string]func(){
		"WithTrashed": func() { model.Query[Post]().WithTrashed() },
		"OnlyTrashed": func() { model.Query[Post]().OnlyTrashed() },
		"Restore":     func() { _ = model.Restore(context.Background(), &Post{}) },
		"Trashed":     func() { model.Trashed(&Post{}) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Errorf("%s didn't panic for a model without DeletedAt", name)
				}
			}()
			read()
		})
	}
}

// GuardedBook is a book whose hooks record their runs in the context's
// hookRuns, and refuse to restore or force delete a book titled Kept.
type GuardedBook struct {
	ID        int64
	AuthorID  int64
	Title     string
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt *time.Time
}

func (GuardedBook) TableName() string { return "modeltest_soft_books" }

var errKept = errors.New("the book is kept")

type hookRunsKey struct{}

func ranHook(ctx context.Context, hook string, b *GuardedBook) error {
	if runs, ok := ctx.Value(hookRunsKey{}).(*[]string); ok {
		*runs = append(*runs, hook+" "+b.Title)
	}
	if b.Title == "Kept" && hook != "Deleting" {
		return errKept
	}

	return nil
}

func (b *GuardedBook) Deleting(ctx context.Context) error {
	return ranHook(ctx, "Deleting", b)
}

func (b *GuardedBook) ForceDeleting(ctx context.Context) error {
	return ranHook(ctx, "ForceDeleting", b)
}

func (b *GuardedBook) Restoring(ctx context.Context) error {
	return ranHook(ctx, "Restoring", b)
}

func TestRestoringAndForceDeletingHooks(t *testing.T) {
	shelf(t, func(t *testing.T, ctx context.Context) {
		var runs, heard []string
		ctx = context.WithValue(ctx, hookRunsKey{}, &runs)
		ctx = withEvents(ctx, []event.Listener{
			event.Listen(func(_ context.Context, e model.Restored[GuardedBook]) error {
				heard = append(heard, "restored "+e.Model.Title)
				return nil
			}),
			event.Listen(func(_ context.Context, e model.ForceDeleted[GuardedBook]) error {
				heard = append(heard, "force deleted "+e.Model.Title)
				return nil
			}),
		})

		notes, err := model.Query[GuardedBook]().OnlyTrashed().WhereEq("title", "Notes").First(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := model.Restore(ctx, &notes); err != nil {
			t.Fatal(err)
		}
		if err := model.ForceDelete(ctx, &notes); err != nil {
			t.Fatal(err)
		}
		// Delete doesn't run ForceDeleting, though it runs Deleting.
		engines, err := model.Query[GuardedBook]().WhereEq("title", "Engines").First(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := model.Delete(ctx, &engines); err != nil {
			t.Fatal(err)
		}

		wantRuns := []string{"Restoring Notes", "ForceDeleting Notes", "Deleting Notes", "Deleting Engines"}
		if diff := cmp.Diff(wantRuns, runs); diff != "" {
			t.Errorf("hook runs differ (-want +got):\n%s", diff)
		}
		if diff := cmp.Diff([]string{"restored Notes", "force deleted Notes"}, heard); diff != "" {
			t.Errorf("events differ (-want +got):\n%s", diff)
		}

		// A hook's error stops the write and rolls back what the hook did.
		draft, err := model.Query[GuardedBook]().OnlyTrashed().WhereEq("title", "Draft").First(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := model.Query[GuardedBook]().WithTrashed().WhereEq("id", draft.ID).Update(ctx, db.Values{"title": "Kept"}); err != nil {
			t.Fatal(err)
		}
		draft.Title = "Kept"
		heard = nil
		if err := model.Restore(ctx, &draft); !errors.Is(err, errKept) {
			t.Errorf("Restore returned %v, want the Restoring hook's error", err)
		}
		if err := model.ForceDelete(ctx, &draft); !errors.Is(err, errKept) {
			t.Errorf("ForceDelete returned %v, want the ForceDeleting hook's error", err)
		}
		stored, err := model.Fresh(ctx, &draft)
		if err != nil || !model.Trashed(&stored) {
			t.Errorf("after the hooks refused, Fresh read %+v (%v), want the book still trashed", stored, err)
		}
		if len(heard) != 0 {
			t.Errorf("refused writes dispatched %q, want no events", heard)
		}
	})
}

func TestTrashedReadsTheModelsDeletedAt(t *testing.T) {
	shelf(t, func(t *testing.T, ctx context.Context) {
		engines, err := model.Query[Book]().WhereEq("title", "Engines").First(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if model.Trashed(&engines) {
			t.Error("Trashed reported a book that isn't trashed")
		}
		if err := model.Delete(ctx, &engines); err != nil {
			t.Fatal(err)
		}
		if !model.Trashed(&engines) {
			t.Error("Trashed didn't report the book that Delete just trashed")
		}
	})
}
