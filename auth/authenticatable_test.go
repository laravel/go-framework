package auth_test

import (
	"context"
	"net/url"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/hash"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// Member names its password hash and remember token itself, in fields and
// columns that differ from the defaults.
type Member struct {
	ID        int64
	Name      string
	Email     string
	PassHash  string  `json:"-"`
	Token     *string `json:"-"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

var _ auth.Authenticatable = (*Member)(nil)

func (m Member) AuthPassword() string { return m.PassHash }

func (Member) AuthPasswordColumn() string { return "pass_hash" }

func (m Member) AuthRememberToken() string {
	if m.Token == nil {
		return ""
	}

	return *m.Token
}

func (m *Member) SetAuthRememberToken(token string) { m.Token = &token }

func (Member) AuthRememberTokenColumn() string { return "token" }

func createMembers(ctx context.Context) error {
	return db.From(ctx).Schema().Create(ctx, "members", func(table *db.Blueprint) {
		table.ID()
		table.String("name")
		table.String("email").Unique()
		table.String("pass_hash")
		table.String("token").Nullable()
		table.Timestamps()
	})
}

func memberOptions() laravel.Options {
	opts := options()
	opts.Drivers = []db.Driver{sqlite.Driver}
	opts.Migrations = []db.Migration{{Name: "0001_create_members_table", Run: createMembers}}
	opts.Routes = laravel.Routes{Web: func(route *routing.Router, cfg *config.Config) {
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
		route.Post("/password", func(r *web.Request) *web.Response {
			if err := auth.UpdatePassword(r, r.FormValue("password")); err != nil {
				return web.Fail(err)
			}

			return web.Text("updated")
		})
	}}
	opts.Middleware = func(m *laravel.Middleware, cfg *config.Config) {
		m.Web.Append(auth.Session[Member]{})
	}

	return opts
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

func TestUsersWhoNameTheirPasswordAndTokenLogInAndAreRemembered(t *testing.T) {
	client := laraveltest.New(t, memberOptions(), laraveltest.RefreshDatabase)
	createMember(t, client, "secret")
	sessionCookie := laraveltest.Config().Session.Cookie

	client.Post("/login", url.Values{"email": {"taylor@laravel.com"}, "password": {"wrong"}}).AssertInvalidMessage("email", "These credentials do not match our records.")
	client.Post("/login", url.Values{"email": {"taylor@laravel.com"}, "password": {"secret"}, "remember": {"1"}}).AssertOK()
	client.Get("/whoami").AssertSee("Taylor")

	// The token is saved in the column the user names, and set on its field.
	stored, err := model.Query[Member]().Where("email", "=", "taylor@laravel.com").First(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	if stored.Token == nil || *stored.Token == "" {
		t.Fatal("the remember token was not saved in the token column")
	}

	client.SetCookie(sessionCookie, "")
	client.Get("/whoami").AssertSee("Taylor")
}

func TestUsersWhoNameTheirPasswordUpdateItsColumn(t *testing.T) {
	client := laraveltest.New(t, memberOptions(), laraveltest.RefreshDatabase)
	before := createMember(t, client, "secret")

	client.Post("/login", url.Values{"email": {"taylor@laravel.com"}, "password": {"secret"}}).AssertOK()
	client.Post("/password", url.Values{"password": {"new-secret"}}).AssertOK()

	stored, err := model.Query[Member]().Where("email", "=", "taylor@laravel.com").First(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	if stored.PassHash == before.PassHash {
		t.Fatal("the pass_hash column still holds the old hash")
	}
	if !hash.Check("new-secret", stored.PassHash) {
		t.Fatal("the pass_hash column does not hold the hash of the new password")
	}
}
