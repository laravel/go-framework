package auth_test

import (
	"context"
	"net/url"
	"strconv"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/hash"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// Member keeps its key, password hash, remember token, and email
// verification time in columns that differ from the defaults.
type Member struct {
	ID         int64 `db:"member_id"`
	Name       string
	Email      string
	PassHash   string  `json:"-"`
	Token      *string `json:"-"`
	VerifiedAt *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

func (m Member) AuthIdentifier() string { return strconv.FormatInt(m.ID, 10) }

func (m Member) AuthPassword() string { return m.PassHash }

func (m Member) AuthRememberToken() string {
	if m.Token == nil {
		return ""
	}

	return *m.Token
}

func (Member) AuthPasswordName() string { return "pass_hash" }

func (Member) AuthRememberTokenName() string { return "token" }

func (Member) EmailVerifiedAtName() string { return "verified_at" }

func createMembers(ctx context.Context) error {
	return db.From(ctx).Schema().Create(ctx, "members", func(table *db.Blueprint) {
		table.BigIncrements("member_id")
		table.String("name")
		table.String("email").Unique()
		table.String("pass_hash")
		table.String("token").Nullable()
		table.Timestamp("verified_at").Nullable()
		table.Timestamps()
	})
}

func memberClient(t *testing.T) *laraveltest.Client {
	t.Helper()

	app := options()
	app.Migrations = []db.Migration{{Name: "0001_create_members_table", Run: createMembers}}
	app.Routes = laravel.Routes{Web: func(route *routing.Router, cfg *config.Config) {
		route.Post("/login", func(r *web.Request) *web.Response {
			if err := auth.Attempt(r, r.FormValue("email"), r.FormValue("password"), r.FormValue("remember") != ""); err != nil {
				return web.Fail(err)
			}

			return web.Text("in")
		})
		route.Get("/whoami", func(r *web.Request) *web.Response {
			if member := r.User[Member](); member != nil {
				return web.Text(member.Name)
			}

			return web.Text("guest")
		})
	}}
	app.Middleware = func(m *laravel.Middleware, cfg *config.Config) {
		m.Web.Append(auth.Session[Member]{})
	}

	return laraveltest.New(t, app, laraveltest.RefreshDatabase)
}

func createMember(t *testing.T, client *laraveltest.Client, password string) Member {
	t.Helper()

	hashed, err := hash.Hasher{Rounds: hash.MinRounds}.Make(password)
	if err != nil {
		t.Fatal(err)
	}
	member := Member{Name: "Taylor", Email: "taylor@laravel.com", PassHash: hashed}
	if err := model.Create(client.Context(), &member); err != nil {
		t.Fatal(err)
	}

	return member
}

func findMember(t *testing.T, client *laraveltest.Client, id int64) Member {
	t.Helper()

	member, err := model.Find[Member](client.Context(), id)
	if err != nil {
		t.Fatal(err)
	}

	return member
}

func TestUsersWithTheirOwnColumnsAreRemembered(t *testing.T) {
	client := memberClient(t)
	member := createMember(t, client, "secret")

	client.Post("/login", url.Values{"email": {"taylor@laravel.com"}, "password": {"secret"}, "remember": {"1"}}).AssertOK()
	if stored := findMember(t, client, member.ID); stored.Token == nil || *stored.Token == "" {
		t.Fatal("logging in with remember saved no token in the token column")
	}
	if stored := findMember(t, client, member.ID); !stored.UpdatedAt.Equal(member.UpdatedAt) {
		t.Errorf("saving the remember token changed updated_at from %v to %v", member.UpdatedAt, stored.UpdatedAt)
	}

	client.SetCookie(laraveltest.Config().Session.Cookie, "")
	client.Get("/whoami").AssertSee("Taylor")
}

func TestModelUsersWriteTheColumnsAUserTypeNames(t *testing.T) {
	client := memberClient(t)
	member := createMember(t, client, "secret")
	users := auth.ModelUsers[Member]{}

	if err := users.UpdatePassword(client.Context(), &member, "new-hash"); err != nil {
		t.Fatal(err)
	}
	if err := users.MarkEmailAsVerified(client.Context(), &member); err != nil {
		t.Fatal(err)
	}
	if err := users.UpdateRememberToken(client.Context(), &member, "remember-me"); err != nil {
		t.Fatal(err)
	}

	stored := findMember(t, client, member.ID)
	if stored.PassHash != "new-hash" || member.PassHash != "new-hash" {
		t.Errorf("pass_hash = %q, and the field = %q, want both new-hash", stored.PassHash, member.PassHash)
	}
	if stored.VerifiedAt == nil {
		t.Error("verified_at is still null")
	}
	if stored.Token == nil || *stored.Token != "remember-me" {
		t.Errorf("token = %v, want remember-me", stored.Token)
	}
}

// MemberKey holds a key in a column of its own, for types that embed it.
type MemberKey struct {
	ID int64 `db:"member_id"`
}

// PlainMember embeds its key, has no timestamps, and names its columns with
// methods on its pointer.
type PlainMember struct {
	MemberKey
	Name       string
	Email      string
	PassHash   string  `json:"-"`
	Token      *string `json:"-"`
	VerifiedAt *time.Time
}

func (m PlainMember) AuthIdentifier() string { return strconv.FormatInt(m.ID, 10) }

func (m PlainMember) AuthPassword() string { return m.PassHash }

func (m PlainMember) AuthRememberToken() string {
	if m.Token == nil {
		return ""
	}

	return *m.Token
}

func (*PlainMember) AuthPasswordName() string { return "pass_hash" }

func (*PlainMember) AuthRememberTokenName() string { return "token" }

func (*PlainMember) EmailVerifiedAtName() string { return "verified_at" }

func createPlainMembers(ctx context.Context) error {
	return db.From(ctx).Schema().Create(ctx, "plain_members", func(table *db.Blueprint) {
		table.BigIncrements("member_id")
		table.String("name")
		table.String("email").Unique()
		table.String("pass_hash")
		table.String("token").Nullable()
		table.Timestamp("verified_at").Nullable()
	})
}

func TestModelUsersReadPointerMethodsAnEmbeddedKeyAndNoTimestamps(t *testing.T) {
	app := options()
	app.Migrations = []db.Migration{{Name: "0001_create_plain_members_table", Run: createPlainMembers}}
	client := laraveltest.New(t, app, laraveltest.RefreshDatabase)
	member := PlainMember{Name: "Taylor", Email: "taylor@laravel.com", PassHash: "old-hash"}
	if err := model.Create(client.Context(), &member); err != nil {
		t.Fatal(err)
	}
	users := auth.ModelUsers[PlainMember]{}

	if err := users.UpdatePassword(client.Context(), &member, "new-hash"); err != nil {
		t.Fatal(err)
	}
	if err := users.MarkEmailAsVerified(client.Context(), &member); err != nil {
		t.Fatal(err)
	}
	if err := users.UpdateRememberToken(client.Context(), &member, "remember-me"); err != nil {
		t.Fatal(err)
	}

	stored, err := model.Find[PlainMember](client.Context(), member.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.PassHash != "new-hash" || stored.VerifiedAt == nil {
		t.Errorf("pass_hash = %q and verified_at = %v, want new-hash and a time", stored.PassHash, stored.VerifiedAt)
	}
	if stored.Token == nil || *stored.Token != "remember-me" {
		t.Errorf("token = %v, want remember-me", stored.Token)
	}
}
