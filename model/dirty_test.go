package model_test

import (
	"context"
	"database/sql/driver"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/event"
	"go.laravel.com/model"
)

type TrackedPost struct {
	model.Model
	ID          int64
	Title       string
	Slug        string
	Body        *string
	Votes       int64
	Status      string `db:",default"`
	PublishedAt *time.Time
	CreatedAt   time.Time
	UpdatedAt   *time.Time
}

func (TrackedPost) TableName() string { return "modeltest_posts" }

func findTracked(t *testing.T, conn *db.DB, slug string) TrackedPost {
	t.Helper()

	post, err := model.Query[TrackedPost]().Where("slug", "=", slug).First(conn.Context(t.Context()))
	if err != nil {
		t.Fatal(err)
	}

	return post
}

func TestUpdateWritesAfterMutatingTheModelFieldFirst(t *testing.T) {
	eachWithListener(t, func(t *testing.T, conn *db.DB, capture func(func() error) ([]string, error)) {
		var updates []model.Updated[TrackedPost]
		ctx := withEvents(conn.Context(t.Context()), []event.Listener{
			event.Listen(func(_ context.Context, e model.Updated[TrackedPost]) error {
				updates = append(updates, e)
				return nil
			}),
		})

		// Passing the mutated field itself writes the new value and reports
		// the original value in Updated.Changes.
		post := findTracked(t, conn, "hello")
		post.Title = "Assigned First"
		if err := model.Update(ctx, &post, db.Values{"title": post.Title}); err != nil {
			t.Fatal(err)
		}
		if stored := findTracked(t, conn, "hello"); stored.Title != "Assigned First" {
			t.Errorf("stored title = %q, want Assigned First", stored.Title)
		}
		if len(updates) != 1 {
			t.Fatalf("got %d Updated events, want 1", len(updates))
		}
		if c, ok := updates[0].Changed("title"); !ok || c.Old != "Hello" || c.New != "Assigned First" {
			t.Errorf("title change = %+v (%v), want Hello -> Assigned First", c, ok)
		}

		// Passing a separate variable after mutating the field writes too.
		next := "Second Title"
		post.Title = next
		if err := model.Update(ctx, &post, db.Values{"title": next}); err != nil {
			t.Fatal(err)
		}
		if stored := findTracked(t, conn, "hello"); stored.Title != "Second Title" {
			t.Errorf("stored title = %q, want Second Title", stored.Title)
		}
		if len(updates) != 2 {
			t.Fatalf("got %d Updated events, want 2", len(updates))
		}
		if c, ok := updates[1].Changed("title"); !ok || c.Old != "Assigned First" || c.New != "Second Title" {
			t.Errorf("second title change = %+v (%v), want Assigned First -> Second Title", c, ok)
		}

		// Repeating the same Update or calling Save afterward runs no query.
		queries, err := capture(func() error {
			if err := model.Update(ctx, &post, db.Values{"title": "Second Title"}); err != nil {
				return err
			}
			return model.Save(ctx, &post)
		})
		if err != nil || len(queries) != 0 {
			t.Errorf("clean Update and Save ran %v (%v), want no queries", queries, err)
		}

		// Plain structs without model.Model always write passed columns, so
		// mutating the field before Update works for them too.
		plain := find(t, conn, "popular")
		plain.Title = "Plain Mutated"
		if err := model.Update(conn.Context(t.Context()), &plain, db.Values{"title": plain.Title}); err != nil {
			t.Fatal(err)
		}
		if stored := find(t, conn, "popular"); stored.Title != "Plain Mutated" {
			t.Errorf("plain stored title = %q, want Plain Mutated", stored.Title)
		}
	})
}

func TestUpdateSyncsCleanFieldsAndPreservesOtherUnsavedEdits(t *testing.T) {
	eachWithListener(t, func(t *testing.T, conn *db.DB, capture func(func() error) ([]string, error)) {
		var updates []model.Updated[TrackedPost]
		ctx := withEvents(conn.Context(t.Context()), []event.Listener{
			event.Listen(func(_ context.Context, e model.Updated[TrackedPost]) error {
				updates = append(updates, e)
				return nil
			}),
		})

		post := findTracked(t, conn, "hello")

		// Passing the original value after mutating Title skips SQL and
		// resets Title back to the original value.
		post.Title = "Temporary"
		queries, err := capture(func() error {
			return model.Update(ctx, &post, db.Values{"title": "Hello"})
		})
		if err != nil || len(queries) != 0 {
			t.Fatalf("unchanged Update ran %v (%v), want no queries", queries, err)
		}
		if post.Title != "Hello" {
			t.Errorf("post.Title = %q, want Hello", post.Title)
		}

		// When one named column is clean and another is dirty, only the dirty
		// column is written and the clean column is synced before Updated.
		post.Title = "Temporary Again"
		queries, err = capture(func() error {
			return model.Update(ctx, &post, db.Values{"title": "Hello", "votes": 42})
		})
		if err != nil {
			t.Fatal(err)
		}
		if post.Title != "Hello" || post.Votes != 42 {
			t.Errorf("after mixed Update, title=%q votes=%d, want Hello and 42", post.Title, post.Votes)
		}
		if len(updates) != 1 || updates[0].Model.Title != "Hello" {
			t.Errorf("Updated event model title = %+v, want Hello", updates)
		}
		if _, hasTitle := updates[0].Changed("title"); hasTitle {
			t.Errorf("title should not be in Updated.Changes: %+v", updates[0].Changes)
		}
		for _, sql := range queries {
			if strings.Contains(sql, "update") && strings.Contains(sql, `"title"`) {
				t.Errorf("clean title was included in UPDATE SQL: %s", sql)
			}
		}

		// Unsaved mutations on other fields survive Update and are written by
		// a subsequent Save.
		body := "unsaved draft"
		post.Body = &body
		if err := model.Update(ctx, &post, db.Values{"title": "Renamed"}); err != nil {
			t.Fatal(err)
		}
		if post.Body == nil || *post.Body != "unsaved draft" {
			t.Fatalf("Update clobbered unsaved Body: %v", post.Body)
		}
		if stored := findTracked(t, conn, "hello"); stored.Body != nil {
			t.Fatalf("Update unexpectedly wrote unsaved Body: %v", *stored.Body)
		}

		queries, err = capture(func() error {
			return model.Save(ctx, &post)
		})
		if err != nil {
			t.Fatal(err)
		}
		if stored := findTracked(t, conn, "hello"); stored.Body == nil || *stored.Body != "unsaved draft" {
			t.Errorf("Save did not persist previously unsaved Body: %+v", stored.Body)
		}
		for _, sql := range queries {
			if strings.Contains(sql, "update") && strings.Contains(sql, `"title"`) {
				t.Errorf("Save rewrote unchanged title: %s", sql)
			}
		}
	})
}

func TestSaveWritesOnlyChangedColumns(t *testing.T) {
	eachWithListener(t, func(t *testing.T, conn *db.DB, capture func(func() error) ([]string, error)) {
		var updates []model.Updated[TrackedPost]
		ctx := withEvents(conn.Context(t.Context()), []event.Listener{
			event.Listen(func(_ context.Context, e model.Updated[TrackedPost]) error {
				updates = append(updates, e)
				return nil
			}),
		})

		// Draft has nil Body and nil PublishedAt (*time.Time) to verify
		// matching nil pointers are clean.
		post := findTracked(t, conn, "draft")

		// No edits -> no query, no event.
		queries, err := capture(func() error {
			return model.Save(ctx, &post)
		})
		if err != nil || len(queries) != 0 || len(updates) != 0 {
			t.Fatalf("clean Save ran %v (%v) with %d events, want none", queries, err, len(updates))
		}

		// Mutate and revert -> still clean.
		post.Title = "Temporary"
		post.Title = "Draft"
		post.CreatedAt = time.Time{} // Save ignores created_at.
		queries, err = capture(func() error {
			return model.Save(ctx, &post)
		})
		if err != nil || len(queries) != 0 {
			t.Fatalf("reverted Save ran %v (%v), want no queries", queries, err)
		}

		// Another request updates title concurrently; Save writes only votes
		// and preserves the other request's title.
		if _, err := model.Query[TrackedPost]().Where("id", "=", post.ID).Update(ctx, db.Values{"title": "Concurrent Title"}); err != nil {
			t.Fatal(err)
		}
		post.Votes = 501
		queries, err = capture(func() error {
			return model.Save(ctx, &post)
		})
		if err != nil {
			t.Fatal(err)
		}
		if stored := findTracked(t, conn, "draft"); stored.Title != "Concurrent Title" || stored.Votes != 501 {
			t.Errorf("concurrent Save left title=%q votes=%d, want Concurrent Title and 501", stored.Title, stored.Votes)
		}
		if len(updates) != 1 {
			t.Fatalf("got %d Updated events, want 1", len(updates))
		}
		if c, ok := updates[0].Changed("votes"); !ok || c.Old != int64(500) || c.New != int64(501) {
			t.Errorf("votes change = %+v (%v), want 500 -> 501", c, ok)
		}
		// Tracked Save uses recorded originals for Updated.Changes without
		// locking and reading the row first.
		for _, sql := range queries {
			if strings.Contains(sql, "for update") {
				t.Errorf("tracked Save ran unexpected SELECT FOR UPDATE: %s", sql)
			}
		}

		// Explicit UpdatedAt on Save is kept rather than overwritten with now.
		imported := time.Date(2021, 6, 1, 12, 0, 0, 0, time.UTC)
		post.UpdatedAt = &imported
		if err := model.Save(ctx, &post); err != nil {
			t.Fatal(err)
		}
		if stored := findTracked(t, conn, "draft"); stored.UpdatedAt == nil || !stored.UpdatedAt.Equal(imported) {
			t.Errorf("explicit UpdatedAt = %v, want %v", stored.UpdatedAt, imported)
		}

		// Mutating through a pointer field in place is detected by Save.
		body := "initial"
		post.Body = &body
		if err := model.Save(ctx, &post); err != nil {
			t.Fatal(err)
		}
		*post.Body = "mutated in place"
		if err := model.Save(ctx, &post); err != nil {
			t.Fatal(err)
		}
		if stored := findTracked(t, conn, "draft"); stored.Body == nil || *stored.Body != "mutated in place" {
			t.Errorf("in-place pointer mutation stored %v, want mutated in place", stored.Body)
		}
		last := updates[len(updates)-1]
		if c, ok := last.Changed("body"); !ok || *(c.Old.(*string)) != "initial" || *(c.New.(*string)) != "mutated in place" {
			t.Errorf("body change = %+v (%v), want initial -> mutated in place", c, ok)
		}

		// Replacing the pointer with a distinct pointer to the same string is clean.
		same := "mutated in place"
		post.Body = &same
		queries, err = capture(func() error {
			return model.Save(ctx, &post)
		})
		if err != nil || len(queries) != 0 {
			t.Errorf("equal replacement pointer ran %v (%v), want no queries", queries, err)
		}
	})
}

func TestSaveHookReceivesOnlyDirtyColumns(t *testing.T) {
	eachWithListener(t, func(t *testing.T, conn *db.DB, capture func(func() error) ([]string, error)) {
		ctx := conn.Context(t.Context())
		story := Story{Title: "Original Title"}
		if err := model.Create(ctx, &story); err != nil {
			t.Fatal(err)
		}
		// Give the story a custom hand-set slug.
		if err := model.Update(ctx, &story, db.Values{"slug": "custom-slug"}); err != nil {
			t.Fatal(err)
		}

		// Saving a status change must NOT pass title to UpdatingHook, so the
		// custom slug stays intact.
		story.Status = "published"
		if err := model.Save(ctx, &story); err != nil {
			t.Fatal(err)
		}
		if story.Slug != "custom-slug" {
			t.Errorf("Save without changing Title overwrote custom slug to %q", story.Slug)
		}

		// Locking the story and calling Save with no changes skips the hook.
		if err := model.Update(ctx, &story, db.Values{"status": "locked"}); err != nil {
			t.Fatal(err)
		}
		queries, err := capture(func() error {
			return model.Save(ctx, &story)
		})
		if err != nil || len(queries) != 0 {
			t.Errorf("clean Save on locked Story ran %v (%v), want no queries", queries, err)
		}

		// Changing Title on a locked story runs the hook, fails, and keeps
		// originals intact so unlocking and saving afterward works.
		story.Title = "Blocked"
		if err := model.Save(ctx, &story); !errors.Is(err, errLocked) {
			t.Fatalf("Save on locked Story returned %v, want errLocked", err)
		}
		story.Status = "draft"
		if err := model.Save(ctx, &story); err != nil {
			t.Fatal(err)
		}
		if story.Slug != "blocked" {
			t.Errorf("after unlocking and saving, slug = %q, want blocked", story.Slug)
		}
	})
}

func TestPartialSelectPreservesUnselectedColumnsOnSaveAndUpdate(t *testing.T) {
	eachWithListener(t, func(t *testing.T, conn *db.DB, capture func(func() error) ([]string, error)) {
		var updates []model.Updated[TrackedPost]
		ctx := withEvents(conn.Context(t.Context()), []event.Listener{
			event.Listen(func(_ context.Context, e model.Updated[TrackedPost]) error {
				updates = append(updates, e)
				return nil
			}),
		})

		full := findTracked(t, conn, "hello")
		var partial TrackedPost
		if err := model.Query[TrackedPost]().Select("id", "title").Where("id", "=", full.ID).FirstInto(ctx, &partial); err != nil {
			t.Fatal(err)
		}

		// Clean Save after partial select runs no query.
		queries, err := capture(func() error {
			return model.Save(ctx, &partial)
		})
		if err != nil || len(queries) != 0 {
			t.Fatalf("clean Save after partial select ran %v (%v), want no queries", queries, err)
		}

		// Changing a selected column does NOT zero out unselected columns.
		partial.Title = "Partial Edit"
		if err := model.Save(ctx, &partial); err != nil {
			t.Fatal(err)
		}
		stored := findTracked(t, conn, "hello")
		if stored.Title != "Partial Edit" || stored.Votes != 12 || stored.Status != full.Status {
			t.Errorf("partial Save clobbered row: %+v", stored)
		}

		// Setting an unselected column to a non-zero value writes it without
		// touching other unselected columns, and Updated.Changes reads the old
		// value from the database.
		partial.Votes = 77
		if err := model.Save(ctx, &partial); err != nil {
			t.Fatal(err)
		}
		stored = findTracked(t, conn, "hello")
		if stored.Votes != 77 || stored.Status != full.Status {
			t.Errorf("partial Save of unselected column left row %+v", stored)
		}
		last := updates[len(updates)-1]
		if c, ok := last.Changed("votes"); !ok || c.Old != int64(12) || c.New != int64(77) {
			t.Errorf("partial Save votes change = %+v (%v), want 12 -> 77", c, ok)
		}

		// Update on an unloaded column writes even a zero value.
		var partial2 TrackedPost
		if err := model.Query[TrackedPost]().Select("id", "title").Where("id", "=", full.ID).FirstInto(ctx, &partial2); err != nil {
			t.Fatal(err)
		}
		if err := model.Update(ctx, &partial2, db.Values{"votes": 0}); err != nil {
			t.Fatal(err)
		}
		if stored := findTracked(t, conn, "hello"); stored.Votes != 0 {
			t.Errorf("Update of unloaded column to 0 left votes = %d, want 0", stored.Votes)
		}
	})
}

func TestSaveDetectsInPlaceJSONAndEncryptedMutations(t *testing.T) {
	eachWithListener(t, func(t *testing.T, conn *db.DB, capture func(func() error) ([]string, error)) {
		ctx := conn.Context(t.Context())
		if err := conn.Schema().DropIfExists(ctx, "modeltest_workspaces"); err != nil {
			t.Fatal(err)
		}
		err := conn.Schema().Create(ctx, "modeltest_workspaces", func(table *db.Blueprint) {
			table.ID()
			table.JSON("settings")
			table.JSON("roles")
			table.String("plan").Nullable()
			table.String("last_ip")
			table.Timestamp("seen_at")
		})
		if err != nil {
			t.Fatal(err)
		}
		ws := Workspace{
			Settings: db.NewJSON(map[string]any{"mail": map[string]any{"digest": "daily"}}),
			Roles:    db.NewJSON([]string{"owner", "billing"}),
			Plan:     new("free"),
			SeenAt:   time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
		}
		if err := model.Create(ctx, &ws); err != nil {
			t.Fatal(err)
		}

		// Clean Save skips query even with map, slice, and pointer fields.
		queries, err := capture(func() error { return model.Save(ctx, &ws) })
		if err != nil || len(queries) != 0 {
			t.Fatalf("clean Workspace Save ran %v (%v), want no queries", queries, err)
		}

		// Passing ws.Plan back to Update without mutating it skips query too.
		queries, err = capture(func() error {
			return model.Update(ctx, &ws, db.Values{"settings": ws.Settings.V, "roles": ws.Roles.V, "plan": ws.Plan})
		})
		if err != nil || len(queries) != 0 {
			t.Fatalf("unmodified shared values in Update ran %v (%v), want no queries", queries, err)
		}

		// Mutating nested map, slice, and pointer in place is detected by Save.
		var updates []model.Updated[Workspace]
		evCtx := withEvents(ctx, []event.Listener{
			event.Listen(func(_ context.Context, e model.Updated[Workspace]) error {
				updates = append(updates, e)
				return nil
			}),
		})
		ws.Settings.V["mail"].(map[string]any)["digest"] = "weekly"
		slices.Sort(ws.Roles.V)
		*ws.Plan = "pro"
		if err := model.Save(evCtx, &ws); err != nil {
			t.Fatal(err)
		}
		stored, err := model.Fresh(ctx, &ws)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(map[string]any{"mail": map[string]any{"digest": "weekly"}}, stored.Settings.V); diff != "" {
			t.Errorf("settings differ (-want +got):\n%s", diff)
		}
		if !slices.Equal(stored.Roles.V, []string{"billing", "owner"}) || *stored.Plan != "pro" {
			t.Errorf("stored roles=%v plan=%v", stored.Roles.V, stored.Plan)
		}
		if len(updates) != 1 {
			t.Fatalf("got %d Updated events, want 1", len(updates))
		}
		if c, ok := updates[0].Changed("roles"); !ok || !slices.Equal(c.Old.(db.JSON[[]string]).V, []string{"owner", "billing"}) {
			t.Errorf("roles change = %+v (%v), want old [owner billing]", c, ok)
		}
		if c, ok := updates[0].Changed("plan"); !ok || *(c.Old.(*string)) != "free" {
			t.Errorf("plan change = %+v (%v), want old free", c, ok)
		}

		// A second in-place mutation after Save is also detected (new snapshot
		// was deep-cloned).
		ws.Settings.V["mail"].(map[string]any)["digest"] = "monthly"
		if err := model.Save(evCtx, &ws); err != nil {
			t.Fatal(err)
		}
		if fresh, err := model.Fresh(ctx, &ws); err != nil || fresh.Settings.V["mail"].(map[string]any)["digest"] != "monthly" {
			t.Errorf("second in-place mutation stored %+v (%v)", fresh.Settings.V, err)
		}
	})
}

type TrackedVault struct {
	model.Model
	ID        int64
	Token     crypt.Encrypted[string]
	Codes     *crypt.Encrypted[[]string]
	Hook      *crypt.Encrypted[DeployHook]
	UpdatedAt time.Time
}

func (TrackedVault) TableName() string { return "modeltest_vaults" }

func TestSaveTracksEncryptedColumnsAndKeyRotation(t *testing.T) {
	eachWithListener(t, func(t *testing.T, conn *db.DB, capture func(func() error) ([]string, error)) {
		oldConn, _ := encrypting(t, conn, previousKey)
		ctx := conn.Context(t.Context())
		vault := TrackedVault{
			Token: crypt.NewEncrypted("ghp_secret"),
			Codes: new(crypt.NewEncrypted([]string{"a1", "b2"})),
		}
		if err := model.Create(oldConn.Context(ctx), &vault); err != nil {
			t.Fatal(err)
		}

		// Clean Save under the same key runs no query.
		queries, err := capture(func() error { return model.Save(oldConn.Context(ctx), &vault) })
		if err != nil || len(queries) != 0 {
			t.Fatalf("clean encrypted Save ran %v (%v), want no queries", queries, err)
		}

		// In-place slice mutation inside Encrypted is detected by Save.
		vault.Codes.Value[0] = "z9"
		if err := model.Save(oldConn.Context(ctx), &vault); err != nil {
			t.Fatal(err)
		}
		if fresh, err := model.Find[TrackedVault](oldConn.Context(ctx), vault.ID); err != nil || !slices.Equal(fresh.Codes.Value, []string{"z9", "b2"}) {
			t.Errorf("in-place encrypted slice save stored %+v (%v)", fresh.Codes, err)
		}

		// Loading with a rotated key marks UsesPreviousKey, so Save re-encrypts
		// it to the current key and a subsequent Save skips.
		rotated := conn.WithEncrypter(newEncrypter(t, currentKey, previousKey))
		loaded, err := model.Find[TrackedVault](rotated.Context(ctx), vault.ID)
		if err != nil || !loaded.Token.UsesPreviousKey() {
			t.Fatalf("loaded = %+v (%v), want UsesPreviousKey", loaded, err)
		}
		if err := model.Save(rotated.Context(ctx), &loaded); err != nil {
			t.Fatal(err)
		}
		if loaded.Token.UsesPreviousKey() {
			t.Error("Token still uses previous key after Save")
		}
		queries, err = capture(func() error { return model.Save(rotated.Context(ctx), &loaded) })
		if err != nil || len(queries) != 0 {
			t.Errorf("second Save after rotation ran %v (%v), want no queries", queries, err)
		}
	})
}

func TestOriginalStateLifecycleAcrossOperationsAndRollbacks(t *testing.T) {
	eachWithListener(t, func(t *testing.T, conn *db.DB, capture func(func() error) ([]string, error)) {
		ctx := conn.Context(t.Context())

		// 1. Create records originals: immediate Save is a no-op.
		post := TrackedPost{Title: "Created", Slug: "created"}
		if err := model.Create(ctx, &post); err != nil {
			t.Fatal(err)
		}
		queries, err := capture(func() error { return model.Save(ctx, &post) })
		if err != nil || len(queries) != 0 {
			t.Fatalf("Save right after Create ran %v (%v), want no queries", queries, err)
		}

		// 2. Increment updates only votes + updated_at in original, leaving
		// unsaved Title dirty for a later Save.
		post.Title = "Unsaved After Increment"
		if err := model.Increment(ctx, &post, "votes", 3); err != nil {
			t.Fatal(err)
		}
		if post.Votes != 3 || post.Title != "Unsaved After Increment" {
			t.Fatalf("after Increment: votes=%d title=%q", post.Votes, post.Title)
		}
		queries, err = capture(func() error { return model.Save(ctx, &post) })
		if err != nil || len(queries) == 0 {
			t.Fatalf("Save after Increment + unsaved edit ran %v (%v), want UPDATE", queries, err)
		}
		if stored := findTracked(t, conn, "created"); stored.Title != "Unsaved After Increment" || stored.Votes != 3 {
			t.Errorf("stored = %+v, want title Unsaved After Increment and votes 3", stored)
		}

		// 3. Refresh discards unsaved edits and resets originals.
		post.Title = "Will Discard"
		if err := model.Refresh(ctx, &post); err != nil {
			t.Fatal(err)
		}
		queries, err = capture(func() error { return model.Save(ctx, &post) })
		if err != nil || len(queries) != 0 {
			t.Errorf("Save after Refresh ran %v (%v), want no queries", queries, err)
		}

		// 4. Value copy isolation & concurrent safety.
		copyA, copyB := post, post
		copyA.Title = "Copy A"
		if err := model.Save(ctx, &copyA); err != nil {
			t.Fatal(err)
		}
		// copyB still has original "Unsaved After Increment", so setting Title
		// to "Copy B" writes it without racing with copyA.
		var wg sync.WaitGroup
		wg.Go(func() {
			local := copyB
			local.Votes = 9
			_ = model.Save(ctx, &local)
		})
		wg.Go(func() {
			local := copyA
			local.Status = "published"
			_ = model.Save(ctx, &local)
		})
		wg.Wait()

		// 5. Replicate clears originals and leaves source intact.
		if err := model.Refresh(ctx, &post); err != nil {
			t.Fatal(err)
		}
		rep := model.Replicate(post)
		rep.Slug = "replicated"
		if err := model.Create(ctx, &rep); err != nil {
			t.Fatal(err)
		}
		queries, err = capture(func() error { return model.Save(ctx, &rep) })
		if err != nil || len(queries) != 0 {
			t.Errorf("Save after creating Replicate ran %v (%v), want no queries", queries, err)
		}

		// 6. Save rollback (deadlock retry) restores originals so retry writes.
		retryPost := findTracked(t, conn, "hello")
		retryPost.Title = "Retried Save"
		attempts := 0
		err = db.TransactionWithAttempts(ctx, 2, func(ctx context.Context) error {
			attempts++
			if err := model.Save(ctx, &retryPost); err != nil {
				return err
			}
			if attempts == 1 {
				return &db.QueryError{SQL: "update", Err: errors.New("deadlock"), Failure: db.Deadlock}
			}
			return nil
		})
		if stored := findTracked(t, conn, "hello"); err != nil || attempts != 2 || stored.Title != "Retried Save" {
			t.Errorf("retried Save: attempts=%d err=%v stored=%q, want Retried Save after 2", attempts, err, stored.Title)
		}

		// 7. Rolled-back Create restores the struct (including zero ID, timestamps,
		// defaults, and original state) so deadlock retries re-insert cleanly.
		var rolledBack TrackedPost
		rollbackErr := errors.New("rollback")
		_ = db.Transaction(ctx, func(ctx context.Context) error {
			rolledBack = TrackedPost{Title: "Transient", Slug: "transient"}
			if err := model.Create(ctx, &rolledBack); err != nil {
				return err
			}
			return rollbackErr
		})
		if rolledBack.ID != 0 || !rolledBack.CreatedAt.IsZero() || rolledBack.Status != "" {
			t.Errorf("rolled-back Create left populated fields: %+v", rolledBack)
		}
		if err := model.Save(ctx, &rolledBack); err == nil || !strings.Contains(err.Error(), "model.Create") {
			t.Errorf("Save after rolled-back Create returned %v, want zero-ID error", err)
		}
		retriedCreate := TrackedPost{Title: "Retried Create", Slug: "retried-create"}
		createAttempts := 0
		err = db.TransactionWithAttempts(ctx, 2, func(ctx context.Context) error {
			createAttempts++
			if err := model.Create(ctx, &retriedCreate); err != nil {
				return err
			}
			if createAttempts == 1 {
				return &db.QueryError{SQL: "insert", Err: errors.New("deadlock"), Failure: db.Deadlock}
			}
			return nil
		})
		if err != nil || createAttempts != 2 || retriedCreate.ID == 0 {
			t.Fatalf("retried Create: attempts=%d id=%d err=%v", createAttempts, retriedCreate.ID, err)
		}
		queries, err = capture(func() error { return model.Save(ctx, &retriedCreate) })
		if err != nil || len(queries) != 0 {
			t.Errorf("Save after retried Create ran %v (%v), want no queries", queries, err)
		}

		// 8. Delete inside a rolled-back transaction restores originals;
		// committed Delete clears originals so Save returns NotFoundError.
		delPost := findTracked(t, conn, "replicated")
		_ = db.Transaction(ctx, func(ctx context.Context) error {
			if err := model.Delete(ctx, &delPost); err != nil {
				return err
			}
			return rollbackErr
		})
		queries, err = capture(func() error { return model.Save(ctx, &delPost) })
		if err != nil || len(queries) != 0 {
			t.Errorf("Save after rolled-back Delete ran %v (%v), want no queries", queries, err)
		}
		if err := model.Delete(ctx, &delPost); err != nil {
			t.Fatal(err)
		}
		if err := model.Save(ctx, &delPost); !errors.As(err, new(*db.NotFoundError)) {
			t.Errorf("Save after committed Delete returned %v, want NotFoundError", err)
		}

		// 9. Untracked struct embedding model.Model (in-memory or JSON-decoded)
		// writes on Update/Save and becomes tracked afterward.
		data, err := json.Marshal(post)
		if err != nil {
			t.Fatal(err)
		}
		var decoded TrackedPost
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatal(err)
		}
		decoded.Title = "From JSON"
		if err := model.Update(ctx, &decoded, db.Values{"title": decoded.Title}); err != nil {
			t.Fatal(err)
		}
		if stored := findTracked(t, conn, "created"); stored.Title != "From JSON" {
			t.Errorf("Update on JSON-decoded model stored %q, want From JSON", stored.Title)
		}

		// 10. Changing ID on a copied model doesn't compare against row 1's originals.
		other := findTracked(t, conn, "popular")
		copied := findTracked(t, conn, "hello")
		copied.ID = other.ID
		if err := model.Update(ctx, &copied, db.Values{"title": copied.Title}); err != nil {
			t.Fatal(err)
		}
		if stored := findTracked(t, conn, "popular"); stored.Title != copied.Title {
			t.Errorf("Update with changed ID stored %q, want %q", stored.Title, copied.Title)
		}
	})
}

func TestSaveWithRelationsAndAggregatesKeepsLoadedState(t *testing.T) {
	eachWithListener(t, func(t *testing.T, conn *db.DB, capture func(func() error) ([]string, error)) {
		ctx := conn.Context(t.Context())
		b := related(t, conn)

		// Article embeds model.Model; WithCount scans via rowType.
		article, err := model.Query[Article]().With("editor", "comments").WithCount("comments").Find(ctx, b.second.ID)
		if err != nil {
			t.Fatal(err)
		}

		// Clean Save runs no query and keeps loaded state.
		queries, err := capture(func() error { return model.Save(ctx, &article) })
		if err != nil || len(queries) != 0 {
			t.Fatalf("clean Save on Article with relations ran %v (%v), want none", queries, err)
		}

		// Dirty Save writes only title, merges rowType -> Article layout, and
		// keeps loaded relationships and counts.
		article.Title = "Updated Second"
		if err := model.Save(ctx, &article); err != nil {
			t.Fatal(err)
		}
		if !article.RelationLoaded("editor") || article.Comments == nil || article.CommentsCount == nil {
			t.Errorf("dirty Save dropped loaded state: %+v", article)
		}
		queries, err = capture(func() error { return model.Save(ctx, &article) })
		if err != nil || len(queries) != 0 {
			t.Errorf("second Save after dirty Save ran %v (%v), want no queries", queries, err)
		}

		// Associate marks foreign key dirty so Save writes only editor_id.
		model.Associate(&article, &b.abigail, "editor")
		queries, err = capture(func() error { return model.Save(ctx, &article) })
		if err != nil {
			t.Fatal(err)
		}
		if fresh, err := model.Fresh(ctx, &article); err != nil || fresh.EditorID == nil || *fresh.EditorID != b.abigail.ID {
			t.Errorf("Save after Associate stored EditorID = %v (%v), want %d", fresh.EditorID, err, b.abigail.ID)
		}
		for _, sql := range queries {
			if strings.Contains(sql, "update") && strings.Contains(sql, `"title"`) {
				t.Errorf("Save after Associate rewrote title: %s", sql)
			}
		}

		// Scanning a different row into the same variable replaces originals
		// rather than merging with the first row's columns.
		if err := db.SelectOneInto(ctx, &article, "select id, title from modeltest_articles where id = ?", b.hello.ID); err != nil {
			t.Fatal(err)
		}
		article.Title = "Hello Edited"
		if err := model.Save(ctx, &article); err != nil {
			t.Fatal(err)
		}
		if fresh, err := model.Find[Article](ctx, b.hello.ID); err != nil || fresh.Title != "Hello Edited" || fresh.Votes != b.hello.Votes {
			t.Errorf("partial rescan into reused variable left %+v (%v)", fresh, err)
		}
	})
}

func TestWideModelTracksMoreThan64Columns(t *testing.T) {
	conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	var cols []string
	cols = append(cols, "id integer primary key autoincrement")
	for i := 1; i <= 66; i++ {
		cols = append(cols, "c"+strings.TrimSpace(string(rune('0'+i/10))+string(rune('0'+i%10)))+" integer not null default 0")
	}
	type Wide struct {
		model.Model
		ID  int64
		C01 int
		C02 int
		C03 int
		C04 int
		C05 int
		C06 int
		C07 int
		C08 int
		C09 int
		C10 int
		C11 int
		C12 int
		C13 int
		C14 int
		C15 int
		C16 int
		C17 int
		C18 int
		C19 int
		C20 int
		C21 int
		C22 int
		C23 int
		C24 int
		C25 int
		C26 int
		C27 int
		C28 int
		C29 int
		C30 int
		C31 int
		C32 int
		C33 int
		C34 int
		C35 int
		C36 int
		C37 int
		C38 int
		C39 int
		C40 int
		C41 int
		C42 int
		C43 int
		C44 int
		C45 int
		C46 int
		C47 int
		C48 int
		C49 int
		C50 int
		C51 int
		C52 int
		C53 int
		C54 int
		C55 int
		C56 int
		C57 int
		C58 int
		C59 int
		C60 int
		C61 int
		C62 int
		C63 int
		C64 int
		C65 int
		C66 int
	}

	ctx := conn.Context(t.Context())
	if _, err := conn.Exec(ctx, "create table wides ("+strings.Join(cols, ", ")+")"); err != nil {
		t.Fatal(err)
	}

	var recorded []string
	conn2, err := db.Open(db.Config{
		URL: "sqlite::memory:",
		Listener: func(_ context.Context, q db.ExecutedQuery) {
			recorded = append(recorded, strings.ToLower(q.SQL))
		},
	}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn2.Close() })
	ctx = conn2.Context(t.Context())
	if _, err := conn2.Exec(ctx, "create table wides ("+strings.Join(cols, ", ")+")"); err != nil {
		t.Fatal(err)
	}

	row := Wide{C01: 1, C66: 66}
	if err := model.Create(ctx, &row); err != nil {
		t.Fatal(err)
	}

	recorded = nil
	if err := model.Save(ctx, &row); err != nil {
		t.Fatal(err)
	}
	if len(recorded) != 0 {
		t.Fatalf("clean Save on 67-column model ran %v, want none", recorded)
	}

	row.C66 = 99
	if err := model.Save(ctx, &row); err != nil {
		t.Fatal(err)
	}
	if len(recorded) != 1 || !strings.Contains(recorded[0], `"c66"`) || strings.Contains(recorded[0], `"c01"`) {
		t.Errorf("dirty Save on column 66 ran %v, want only c66", recorded)
	}

	// Ensure unused maps import is used (verify Update on wide model too).
	if err := model.Update(ctx, &row, maps.Clone(db.Values{"c66": 99})); err != nil {
		t.Fatal(err)
	}
	if len(recorded) != 1 {
		t.Errorf("clean Update on column 66 ran %v, want no extra query", recorded)
	}
}

type privateBag struct {
	items []string
}

func (b privateBag) Value() (driver.Value, error) {
	return strings.Join(b.items, ","), nil
}

func (b *privateBag) Scan(src any) error {
	var raw string
	switch v := src.(type) {
	case nil:
		b.items = nil
		return nil
	case string:
		raw = v
	case []byte:
		raw = string(v)
	default:
		return fmt.Errorf("unexpected type %T", src)
	}
	if raw == "" {
		b.items = nil
		return nil
	}
	b.items = strings.Split(raw, ",")
	return nil
}

type textAmount struct {
	n *big.Int
}

func (a textAmount) MarshalText() ([]byte, error) {
	if a.n == nil {
		return []byte("0"), nil
	}
	return a.n.MarshalText()
}

func (a *textAmount) UnmarshalText(text []byte) error {
	var n big.Int
	if err := n.UnmarshalText(text); err != nil {
		return err
	}
	a.n = &n
	return nil
}

func TestCustomUnexportedMutableAndTextUnmarshalerAndJSONEdgeCases(t *testing.T) {
	var recorded []string
	conn, err := db.Open(db.Config{
		URL: "sqlite::memory:",
		Listener: func(_ context.Context, q db.ExecutedQuery) {
			recorded = append(recorded, strings.ToLower(q.SQL))
		},
	}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx := conn.Context(t.Context())
	if _, err := conn.Exec(ctx, `create table custom_tracked (
	id integer primary key autoincrement,
	bag text not null default '',
	amount text not null default '0',
	ip text not null default '127.0.0.1',
	tags text not null default '[]',
	meta text not null default '{}',
	opt_tags text
	)`); err != nil {
		t.Fatal(err)
	}

	row := CustomTrackedRow{
		Bag:     privateBag{items: []string{"alpha", "beta"}},
		Amount:  textAmount{n: big.NewInt(12345)},
		IP:      netip.MustParseAddr("10.0.0.1"),
		Tags:    db.NewJSON([]string(nil)),
		Meta:    db.NewJSON(map[string]int(nil)),
		OptTags: nil,
	}
	if err := model.Create(ctx, &row); err != nil {
		t.Fatal(err)
	}

	// 1. Clean Save with unexported mutable fields (privateBag, big.Int) and
	// nil-vs-empty JSON slices/maps runs zero queries.
	recorded = nil
	if err := model.Save(ctx, &row); err != nil {
		t.Fatal(err)
	}
	if len(recorded) != 0 {
		t.Fatalf("clean Save ran %v, want no queries", recorded)
	}

	// Also verify resetting Tags/Meta back to nil (which marshals identically to []/{})
	// does not cause a spurious Save or Update.
	row.Tags = db.NewJSON([]string(nil))
	row.Meta = db.NewJSON(map[string]int(nil))
	recorded = nil
	if err := model.Save(ctx, &row); err != nil {
		t.Fatal(err)
	}
	if len(recorded) != 0 {
		t.Fatalf("Save with nil-vs-empty JSON ran %v, want no queries", recorded)
	}

	// 2. Mutating unexported slice inside privateBag and big.Int is detected by Save.
	row.Bag.items[0] = "gamma"
	recorded = nil
	if err := model.Save(ctx, &row); err != nil {
		t.Fatal(err)
	}
	if len(recorded) != 1 || !strings.Contains(recorded[0], `"bag"`) || strings.Contains(recorded[0], `"amount"`) {
		t.Fatalf("Save after mutating privateBag ran %v, want update of bag only", recorded)
	}

	row.Amount.n.SetInt64(99999)
	recorded = nil
	if err := model.Save(ctx, &row); err != nil {
		t.Fatal(err)
	}
	if len(recorded) != 1 || !strings.Contains(recorded[0], `"amount"`) || strings.Contains(recorded[0], `"bag"`) {
		t.Fatalf("Save after mutating textAmount ran %v, want update of amount only", recorded)
	}

	// 3. *db.JSON[T] nil vs non-nil empty slice remains distinct (NULL vs []).
	emptyTags := db.NewJSON([]string{})
	row.OptTags = &emptyTags
	recorded = nil
	if err := model.Save(ctx, &row); err != nil {
		t.Fatal(err)
	}
	if len(recorded) != 1 || !strings.Contains(recorded[0], `"opt_tags"`) {
		t.Fatalf("Save changing OptTags nil -> [] ran %v, want update of opt_tags", recorded)
	}

	// 4. model.Update passing string or []byte for an encoding.TextUnmarshaler column
	// (netip.Addr) skips no-op updates and writes genuine changes.
	recorded = nil
	if err := model.Update(ctx, &row, db.Values{"ip": "10.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	if len(recorded) != 0 {
		t.Fatalf("no-op Update with string for TextUnmarshaler ran %v, want no queries", recorded)
	}
	if err := model.Update(ctx, &row, db.Values{"ip": []byte("10.0.0.1")}); err != nil {
		t.Fatal(err)
	}
	if len(recorded) != 0 {
		t.Fatalf("no-op Update with []byte for TextUnmarshaler ran %v, want no queries", recorded)
	}
	if err := model.Update(ctx, &row, db.Values{"ip": "10.0.0.2"}); err != nil {
		t.Fatal(err)
	}
	if len(recorded) != 1 || row.IP != netip.MustParseAddr("10.0.0.2") {
		t.Fatalf("dirty Update for TextUnmarshaler: queries=%v ip=%v", recorded, row.IP)
	}
}

type CustomTrackedRow struct {
	model.Model
	ID      int64
	Bag     privateBag
	Amount  textAmount
	IP      netip.Addr
	Tags    db.JSON[[]string]
	Meta    db.JSON[map[string]int]
	OptTags *db.JSON[[]string]
}

func (CustomTrackedRow) TableName() string { return "custom_tracked" }

type PtrTrackedBase struct {
	model.Model
	ID int64
}

type PtrTrackedPost struct {
	*PtrTrackedBase
	Title string
	Slug  string
}

func (PtrTrackedPost) TableName() string { return "modeltest_posts" }

func TestSelectOneIntoWithoutIDAndPointerEmbeddedModelIsolation(t *testing.T) {
	eachWithListener(t, func(t *testing.T, conn *db.DB, capture func(func() error) ([]string, error)) {
		ctx := conn.Context(t.Context())
		first := findTracked(t, conn, "hello")
		second := findTracked(t, conn, "popular")

		// 1. Reusing a destination without selecting id must not treat it as the
		// same row or merge into the previous row's originals.
		reused := first
		if err := db.SelectOneInto(ctx, &reused, "select title from modeltest_posts where id = ?", second.ID); err != nil {
			t.Fatal(err)
		}
		if reused.ID != 0 {
			t.Fatalf("SelectOneInto without id kept old ID = %d, want 0", reused.ID)
		}
		if reused.Title != second.Title {
			t.Fatalf("SelectOneInto without id Title = %q, want %q", reused.Title, second.Title)
		}
		if err := model.Save(ctx, &reused); err == nil || !strings.Contains(err.Error(), "model.Create") {
			t.Fatalf("Save on ID-less rescanned model returned %v, want zero-ID error", err)
		}
		if stored := findTracked(t, conn, "hello"); stored.Title != first.Title {
			t.Errorf("row 1 was modified: %q, want %q", stored.Title, first.Title)
		}

		// 2. Pointer-embedded model.Model: saving or deleting a value copy must not
		// mutate the original copy's recorded original state.
		p1, err := model.Query[PtrTrackedPost]().Where("slug", "=", "hello").First(ctx)
		if err != nil {
			t.Fatal(err)
		}
		p2 := p1
		p2.Title = "Pointer Copy Edit"
		if err := model.Save(ctx, &p2); err != nil {
			t.Fatal(err)
		}
		// p1 is still holding its original Title ("Hello") and its own original
		// snapshot, so saving p1 must detect no change against its own loaded state.
		queries, err := capture(func() error { return model.Save(ctx, &p1) })
		if err != nil || len(queries) != 0 {
			t.Errorf("Save on untouched original copy after saving value copy ran %v (%v), want no queries", queries, err)
		}

		// Deleting p2 must not clear p1's original snapshot either.
		p3 := p2
		_ = db.Transaction(ctx, func(ctx context.Context) error {
			if err := model.Delete(ctx, &p3); err != nil {
				return err
			}
			// Inside the transaction, p2's original state must remain intact.
			q, err := capture(func() error { return model.Save(ctx, &p2) })
			if err != nil || len(q) != 0 {
				t.Errorf("Save on p2 after deleting value copy p3 ran %v (%v), want no queries", q, err)
			}
			return errors.New("rollback")
		})
	})
}
