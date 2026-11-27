package model_test

import (
	"slices"
	"testing"

	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/model"
	"go.laravel.com/validation"
)

func TestModelWhereComparisonShorthands(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		ctx := conn.Context(t.Context())
		names := func(b *model.Builder[Post]) []string {
			t.Helper()
			rows, err := b.OrderBy("votes").Get(ctx)
			if err != nil {
				t.Fatal(err)
			}
			out := make([]string, len(rows))
			for i, p := range rows {
				out[i] = p.Title
			}
			return out
		}

		if got := names(model.Query[Post]().WhereEq("votes", 12)); !slices.Equal(got, []string{"Hello"}) {
			t.Errorf("WhereEq = %v", got)
		}
		if got := names(model.Query[Post]().WhereNe("votes", 12)); !slices.Equal(got, []string{"Popular", "Draft"}) {
			t.Errorf("WhereNe = %v", got)
		}
		if got := names(model.Query[Post]().WhereGt("votes", 99)); !slices.Equal(got, []string{"Draft"}) {
			t.Errorf("WhereGt = %v", got)
		}
		if got := names(model.Query[Post]().WhereGe("votes", 99)); !slices.Equal(got, []string{"Popular", "Draft"}) {
			t.Errorf("WhereGe = %v", got)
		}
		if got := names(model.Query[Post]().WhereLt("votes", 99)); !slices.Equal(got, []string{"Hello"}) {
			t.Errorf("WhereLt = %v", got)
		}
		if got := names(model.Query[Post]().WhereLe("votes", 99)); !slices.Equal(got, []string{"Hello", "Popular"}) {
			t.Errorf("WhereLe = %v", got)
		}
		if got := names(model.Query[Post]().WhereEq("votes", 12).OrWhereEq("votes", 500)); !slices.Equal(got, []string{"Hello", "Draft"}) {
			t.Errorf("OrWhereEq = %v", got)
		}
		if got := names(model.Query[Post]().WhereLt("votes", 20).OrWhereGt("votes", 200)); !slices.Equal(got, []string{"Hello", "Draft"}) {
			t.Errorf("OrWhereGt = %v", got)
		}
	})
}

type joinRole struct {
	Role   string
	Pinned bool
}

type ErgoTag struct {
	ID   int64
	Name string
}

func (ErgoTag) TableName() string { return "ergo_tags" }

type ergoPostTag struct {
	ErgoTag
	Join joinRole `model:"join"`
}

type ergoPost struct {
	ID    int64
	Title string
	Body  *string
	Votes int64
	Tags  []ergoPostTag `model:"belongs_to_many,table=ergo_post_tag,parent_column=post_id,related_column=tag_id"`
}

func (ergoPost) TableName() string { return "ergo_posts" }

func TestSometimesAndAttachModelsEndToEnd(t *testing.T) {
	conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx := conn.Context(t.Context())

	for _, stmt := range []string{
		`create table ergo_posts (id integer primary key autoincrement, title text not null, body text, votes integer not null default 0)`,
		`create table ergo_tags (id integer primary key autoincrement, name text not null)`,
		`create table ergo_post_tag (post_id integer not null, tag_id integer not null, role text not null default 'tag', pinned integer not null default 0)`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	bio := "Original"
	post := ergoPost{Title: "First", Body: &bio, Votes: 5}
	if err := model.Create(ctx, &post); err != nil {
		t.Fatal(err)
	}

	// model.Update with absent Sometimes skips body; present Sometimes updates title.
	if err := model.Update(ctx, &post, db.Values{
		"title": validation.Sometimes[string]{Value: "Renamed", Present: true},
		"body":  validation.Sometimes[*string]{Present: false},
	}); err != nil {
		t.Fatal(err)
	}
	if post.Title != "Renamed" || post.Body == nil || *post.Body != "Original" {
		t.Fatalf("after partial Update: %+v", post)
	}

	// Present nil *string clears nullable column.
	if err := model.Update(ctx, &post, db.Values{
		"body": validation.Sometimes[*string]{Value: nil, Present: true},
	}); err != nil {
		t.Fatal(err)
	}
	if post.Body != nil {
		t.Fatalf("expected body to be cleared, got %q", *post.Body)
	}

	// Query.Update with all absent Sometimes is a clean no-op.
	if n, err := model.Query[ergoPost]().WhereEq("id", post.ID).Update(ctx, db.Values{
		"votes": validation.Sometimes[int64]{Present: false},
	}); err != nil || n != 0 {
		t.Fatalf("no-op Query.Update returned %d, %v", n, err)
	}

	// Attach, UpdateJoinRow, and Detach accept models directly, and UpdateJoinRow/SyncWith handle Sometimes.
	goTag := ErgoTag{Name: "go"}
	webTag := ErgoTag{Name: "web"}
	if err := model.Create(ctx, &goTag); err != nil {
		t.Fatal(err)
	}
	if err := model.Create(ctx, &webTag); err != nil {
		t.Fatal(err)
	}

	if err := model.Attach(ctx, &post, "tags", goTag, webTag); err != nil {
		t.Fatal(err)
	}
	if err := model.UpdateJoinRow(ctx, &post, "tags", &goTag, db.Values{
		"role":   validation.Sometimes[string]{Value: "primary", Present: true},
		"pinned": validation.Sometimes[bool]{Value: true, Present: false},
	}); err != nil {
		t.Fatal(err)
	}

	if err := model.Load(ctx, &post, "tags"); err != nil {
		t.Fatal(err)
	}
	if len(post.Tags) != 2 {
		t.Fatalf("expected 2 tags, got %d", len(post.Tags))
	}
	for _, tag := range post.Tags {
		if tag.ID == goTag.ID && (tag.Join.Role != "primary" || tag.Join.Pinned) {
			t.Errorf("unexpected goTag join row: %+v", tag.Join)
		}
	}

	// SyncWith skips updating a kept row when all Sometimes values are absent.
	changes, err := model.SyncWith(ctx, &post, "tags", map[int64]db.Values{
		goTag.ID:  {"role": validation.Sometimes[string]{Present: false}},
		webTag.ID: {"pinned": validation.Sometimes[bool]{Value: true, Present: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(changes.Updated, []int64{webTag.ID}) {
		t.Errorf("SyncWith Updated = %v, want [%d]", changes.Updated, webTag.ID)
	}

	removed, err := model.Detach(ctx, &post, "tags", webTag)
	if err != nil || removed != 1 {
		t.Fatalf("Detach(model) = %d, %v", removed, err)
	}
}

func TestNewEncryptedInfersType(t *testing.T) {
	enc := crypt.NewEncrypted("secret-token")
	if enc.Value != "secret-token" {
		t.Fatalf("NewEncrypted Value = %q", enc.Value)
	}
}
