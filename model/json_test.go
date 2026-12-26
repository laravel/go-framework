package model_test

import (
	"context"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/model"
	"go.laravel.com/validation"
)

type Kit struct {
	model.Model
	ID        int64
	Slug      string
	Tags      db.JSON[[]string]
	Specs     db.JSON[map[string]string]
	Notes     *db.JSON[[]string]
	UpdatedAt *time.Time
}

func (Kit) TableName() string { return "modeltest_kits" }

func (k *Kit) Creating(context.Context) error {
	if len(k.Tags.V) == 0 {
		k.Tags.V = []string{"default"}
	}

	return nil
}

func TestWritesTakeThePlainValueOfAJSONColumn(t *testing.T) {
	eachWithListener(t, func(t *testing.T, conn *db.DB, capture func(func() error) ([]string, error)) {
		ctx := conn.Context(t.Context())
		if err := conn.Schema().DropIfExists(ctx, "modeltest_kits"); err != nil {
			t.Fatal(err)
		}
		err := conn.Schema().Create(ctx, "modeltest_kits", func(table *db.Blueprint) {
			table.ID()
			table.String("slug").Unique()
			table.JSON("tags")
			table.JSON("specs")
			table.JSON("notes").Nullable()
			table.Timestamp("updated_at").Nullable()
		})
		if err != nil {
			t.Fatal(err)
		}

		kit := Kit{
			Slug:  "alpine",
			Tags:  db.NewJSON([]string{"rope", "knot"}),
			Specs: db.NewJSON(map[string]string{"colour": "red"}),
			Notes: new(db.NewJSON([]string{"dry"})),
		}
		if err := model.Create(ctx, &kit); err != nil {
			t.Fatal(err)
		}

		// Plain values and pointers fill both required and nullable JSON columns.
		borrowedNotes := []string{"checked"}
		err = model.Update(ctx, &kit, db.Values{
			"tags":  []string{"chain"},
			"specs": map[string]string{"colour": "blue"},
			"notes": &borrowedNotes,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(kit.Tags.V, []string{"chain"}) ||
			!maps.Equal(kit.Specs.V, map[string]string{"colour": "blue"}) ||
			kit.Notes == nil || !slices.Equal(kit.Notes.V, []string{"checked"}) {
			t.Errorf("after Update, kit holds tags=%v specs=%v notes=%v", kit.Tags.V, kit.Specs.V, kit.Notes)
		}

		// Setting the same plain values skips the UPDATE.
		queries, err := capture(func() error {
			return model.Update(ctx, &kit, db.Values{
				"tags":  []string{"chain"},
				"notes": []string{"checked"},
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(queries) != 0 {
			t.Errorf("unchanged plain JSON values ran %v, want no queries", queries)
		}

		// Present and absent Sometimes values, including a typed nil pointer, work directly.
		err = model.Update(ctx, &kit, db.Values{
			"tags":  validation.Sometimes[[]string]{Value: []string{"belay"}, Present: true},
			"specs": validation.Sometimes[map[string]string]{Present: false},
			"notes": validation.Sometimes[*[]string]{Value: nil, Present: true},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(kit.Tags.V, []string{"belay"}) ||
			!maps.Equal(kit.Specs.V, map[string]string{"colour": "blue"}) ||
			kit.Notes != nil {
			t.Errorf("after Sometimes update, kit holds tags=%v specs=%v notes=%v", kit.Tags.V, kit.Specs.V, kit.Notes)
		}

		// Values already wrapped in db.JSON still work by value or by pointer.
		wrapped := db.NewJSON([]string{"anchor"})
		if err := model.Update(ctx, &kit, db.Values{"tags": &wrapped, "notes": wrapped}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(kit.Tags.V, []string{"anchor"}) || kit.Notes == nil || !slices.Equal(kit.Notes.V, []string{"anchor"}) {
			t.Errorf("after wrapped update, kit holds tags=%v notes=%v", kit.Tags.V, kit.Notes)
		}

		// Query updates accept plain values too.
		if _, err := model.Query[Kit]().WhereEq("id", kit.ID).Update(ctx, db.Values{"tags": []string{"queried"}, "notes": nil}); err != nil {
			t.Fatal(err)
		}
		fresh, err := model.Fresh(ctx, &kit)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(fresh.Tags.V, []string{"queried"}) || fresh.Notes != nil {
			t.Errorf("after query update, fresh holds tags=%v notes=%v", fresh.Tags.V, fresh.Notes)
		}

		// FirstOrCreate fills Creating hooks and inserts plain values into JSON columns.
		created, wasCreated, err := model.FirstOrCreate[Kit](ctx, db.Values{"slug": "coastal"}, db.Values{
			"tags":  []string{"kayak"},
			"specs": map[string]string{"hull": "kevlar"},
			"notes": []string{"packed"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !wasCreated ||
			!slices.Equal(created.Tags.V, []string{"kayak"}) ||
			!maps.Equal(created.Specs.V, map[string]string{"hull": "kevlar"}) ||
			created.Notes == nil || !slices.Equal(created.Notes.V, []string{"packed"}) {
			t.Errorf("FirstOrCreate returned created=%v tags=%v specs=%v notes=%v", wasCreated, created.Tags.V, created.Specs.V, created.Notes)
		}

		// UpdateOrCreate updates an existing row with plain JSON values.
		updated, wasCreated, err := model.UpdateOrCreate[Kit](ctx, db.Values{"slug": "coastal"}, db.Values{
			"tags": []string{"paddle"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if wasCreated || !slices.Equal(updated.Tags.V, []string{"paddle"}) {
			t.Errorf("UpdateOrCreate returned created=%v tags=%v", wasCreated, updated.Tags.V)
		}

		// Passing a mismatched type returns an error naming the column and leaves the row unchanged.
		err = model.Update(ctx, &fresh, db.Values{"tags": 42})
		if err == nil || !strings.Contains(err.Error(), "tags") {
			t.Errorf("Update with an int for tags = %v, want an error naming the column", err)
		}
		stillFresh, err := model.Fresh(ctx, &fresh)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(stillFresh.Tags.V, []string{"queried"}) {
			t.Errorf("failed update left tags=%v", stillFresh.Tags.V)
		}
	})
}

type Workspace struct {
	model.Model
	ID       int64
	Settings db.JSON[map[string]any]
	Roles    db.JSON[[]string]
	Plan     *string
	LastIP   netip.Addr
	SeenAt   time.Time
}

func (Workspace) TableName() string { return "modeltest_workspaces" }

func TestUpdateWritesAValueChangedInPlace(t *testing.T) {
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
		workspace := Workspace{
			Settings: db.NewJSON(map[string]any{"mail": map[string]any{"digest": "daily"}}),
			Roles:    db.NewJSON([]string{"owner", "billing"}),
			Plan:     new("free"),
			LastIP:   netip.MustParseAddr("203.0.113.7"),
			SeenAt:   time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
		}
		if err := model.Create(ctx, &workspace); err != nil {
			t.Fatal(err)
		}
		var updates []model.Updated[Workspace]
		ctx = withEvents(ctx, []event.Listener{
			event.Listen(func(_ context.Context, e model.Updated[Workspace]) error {
				updates = append(updates, e)
				return nil
			}),
		})

		settings := maps.Clone(workspace.Settings.V)
		settings["mail"].(map[string]any)["digest"] = "weekly"
		roles := workspace.Roles.V
		slices.Sort(roles)
		plan := workspace.Plan
		*plan = "pro"
		if err := model.Update(ctx, &workspace, db.Values{"settings": settings, "roles": roles, "plan": plan}); err != nil {
			t.Fatal(err)
		}

		stored, err := model.Fresh(ctx, &workspace)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(map[string]any{"mail": map[string]any{"digest": "weekly"}}, stored.Settings.V); diff != "" {
			t.Errorf("the stored settings differ (-want +got):\n%s", diff)
		}
		if !slices.Equal(stored.Roles.V, []string{"billing", "owner"}) || *stored.Plan != "pro" {
			t.Errorf("the row holds roles %v and plan %q, want [billing owner] and pro", stored.Roles.V, *stored.Plan)
		}
		if len(updates) != 1 {
			t.Fatalf("Update dispatched %d events, want 1", len(updates))
		}
		if change, ok := updates[0].Changed("roles"); !ok || !slices.Equal(change.Old.(db.JSON[[]string]).V, []string{"owner", "billing"}) {
			t.Errorf("the event's roles change is %+v (%v), want the stored roles as Old", change, ok)
		}

		// Equal values built apart from the model still skip the UPDATE.
		queries, err := capture(func() error {
			return model.Update(ctx, &workspace, db.Values{
				"settings": map[string]any{"mail": map[string]any{"digest": "weekly"}},
				"last_ip":  netip.MustParseAddr("203.0.113.7"),
				"seen_at":  workspace.SeenAt,
			})
		})
		if err != nil || len(queries) != 0 {
			t.Errorf("unchanged values ran %v (%v), want no queries", queries, err)
		}
	})
}
