package auth_test

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"hash/crc32"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/mysql"
	"go.laravel.com/db/postgres"
	"go.laravel.com/eventtest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/schema"
	"go.laravel.com/str"
	"go.laravel.com/web"
)

func tokenOptions() laravel.Options {
	o := options()
	o.Migrations = append(o.Migrations, db.Migration{Name: "0002_create_personal_access_tokens_table", Run: auth.CreateTokensTable})
	o.Middleware = func(m *laravel.Middleware, cfg *config.Config) {
		m.Web.Append(auth.Session[User]{})
		m.Tokens = true
		m.TokenPrefix = "acme_"
	}
	o.Routes.APIPrefix = "v1"
	o.Routes.API = func(route *routing.Router, cfg *config.Config) {
		route.Get("/me", identity).Middleware(auth.Authenticate{})
		route.Get("/public", identity)
		route.Get("/orders", identity).Middleware(auth.RequireScopes("read", "export"))
		route.Post("/orders", identity).Middleware(auth.RequireAnyScope("write", "admin"))
		route.Delete("/current", func(r *web.Request) *web.Response {
			token := auth.CurrentToken(r)
			if token == nil {
				return web.Abort(401)
			}
			if err := token.Revoke(r); err != nil {
				return web.Fail(err)
			}
			return web.NoContent()
		})
	}
	return o
}

func identity(r *web.Request) *web.Response {
	return web.JSON(map[string]any{
		"user": r.User[User](), "id": auth.ID(r), "token": auth.CurrentToken(r),
		"write": auth.TokenCan(r, "write"), "session": r.HasSession(), "remember": auth.ViaRemember(r),
	})
}

func issue(t *testing.T, ctx context.Context, user *User, opts ...auth.TokenOption) *auth.NewAccessToken {
	t.Helper()
	token, err := auth.CreateToken(ctx, user, "Phone", opts...)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestPersonalAccessTokens(t *testing.T) {
	for driver, url := range map[string]string{
		"sqlite":   "sqlite::memory:",
		"postgres": os.Getenv("LARAVEL_TEST_POSTGRES_URL"),
		"mysql":    os.Getenv("LARAVEL_TEST_MYSQL_URL"),
	} {
		t.Run(driver, func(t *testing.T) {
			if url == "" {
				t.Skip("no database URL is set")
			}
			o := tokenOptions()
			o.Config.Database.URL = ""
			o.Drivers = append(o.Drivers, postgres.Driver, mysql.Driver)
			client := laraveltest.New(t, o, laraveltest.Env(map[string]string{"DATABASE_URL": url}), laraveltest.RefreshDatabase).FreezeSecond()
			ctx := client.Context()
			first := createUser(t, client, "Taylor", "taylor@example.com", "secret")
			other := createUser(t, client, "Jo", "jo@example.com", "secret")
			phone := issue(t, ctx, &first, auth.WithScopes("read", "export", "read"), auth.ExpiresIn(time.Hour))
			second := issue(t, ctx, &first)
			third := issue(t, ctx, &other)

			plain := phone.PlainText()
			if len(plain) != 64 || !strings.HasPrefix(plain, "acme_") || plain[56:] != fmt.Sprintf("%08x", crc32.ChecksumIEEE([]byte(plain[5:56]))) {
				t.Fatal("expected the prefix, 51 letters and digits, and a checksum")
			}
			digest := fmt.Sprintf("%x", sha256.Sum256([]byte("acme_"+plain[16:56])))
			client.AssertDatabaseHas("personal_access_tokens", db.Values{"id": phone.Token.ID, "token": digest, "scopes": `["export","read"]`})
			encoded, err := json.Marshal(phone)
			if err != nil {
				t.Fatal(err)
			}
			var logs strings.Builder
			slog.New(slog.NewJSONHandler(&logs, nil)).Info("issued", "token", phone)
			output := fmt.Sprintf("%s %s %v %+v %#v", logs.String(), encoded, phone, *phone, phone)
			if strings.Contains(output, plain) || strings.Contains(output, digest) || !strings.Contains(string(encoded), `"last_used_at":null`) {
				t.Fatal("unsafe or incomplete token serialization")
			}

			events := eventtest.New(client)
			device := client.WithToken(plain)
			device.Get("/v1/orders").AssertOK().AssertJSONPath("user.name", first.Name).AssertJSONPath("id", first.AuthIdentifier()).
				AssertJSONPath("token.name", "Phone").AssertJSONPath("write", false).AssertHeaderMissing("Set-Cookie")
			events.AssertDispatchedTimes[auth.UserAuthenticated[User]](1)
			events.AssertNotDispatched[auth.LoggedIn[User]]()
			device.PostJSON("/v1/orders", nil).AssertForbidden().AssertJSONPath("message", "Invalid scope provided.").
				AssertHeader("WWW-Authenticate", `Bearer error="insufficient_scope", scope="write admin"`)
			device.Get("/dashboard").AssertRedirect("/login").AssertHeaderMissing("WWW-Authenticate")
			client.WithToken(second.PlainText()).PostJSON("/v1/orders", nil).AssertOK()

			now := client.Now()
			for _, seconds := range []int{59, 60} {
				device.TravelTo(now.Add(time.Duration(seconds) * time.Second)).Get("/v1/me").AssertOK()
				loaded, err := auth.FindToken(ctx, &first, phone.Token.ID)
				want := now.Add(time.Duration(seconds/60) * time.Minute)
				if err != nil || loaded == nil || loaded.LastUsedAt == nil || !loaded.LastUsedAt.Equal(want) || !loaded.CreatedAt.Equal(now) || !loaded.ExpiresAt.Equal(now.Add(time.Hour)) {
					t.Fatalf("at %d seconds: %+v, %v", seconds, loaded, err)
				}
			}
			if found, err := auth.FindToken(ctx, &other, phone.Token.ID); found != nil || err != nil {
				t.Fatalf("another owner's token: %+v, %v", found, err)
			}
			list, err := auth.Tokens(ctx, &first)
			if err != nil || len(list) != 2 || list[0].ID != phone.Token.ID || list[1].ID != second.Token.ID || !slices.Equal(list[0].Scopes, []string{"export", "read"}) {
				t.Fatalf("tokens: %+v, %v", list, err)
			}
			list[0].ID = second.Token.ID
			for range 2 {
				if err := list[0].Revoke(ctx); err != nil {
					t.Fatal(err)
				}
			}
			device.Get("/v1/me").AssertUnauthorized().AssertHeader("WWW-Authenticate", `Bearer error="invalid_token"`)
			client.WithToken(second.PlainText()).Get("/v1/me").AssertOK()
			if n, err := auth.RevokeAllTokens(ctx, &first); n != 1 || err != nil {
				t.Fatalf("revoked %d, %v", n, err)
			}
			client.WithToken(third.PlainText()).DeleteJSON("/v1/current").AssertNoContent()
			client.AssertDatabaseCount("personal_access_tokens", 0)

			rollback := errors.New("cancel issuance")
			err = db.Transaction(ctx, func(tx context.Context) error {
				if _, err := auth.CreateToken(tx, &first, "Temporary"); err != nil {
					return err
				}
				return rollback
			})
			if !errors.Is(err, rollback) {
				t.Fatal(err)
			}
			client.AssertDatabaseCount("personal_access_tokens", 0)
		})
	}
}

func TestTokensExpireAndArePrunedOnlyAfterTheRetentionPeriod(t *testing.T) {
	client := laraveltest.New(t, tokenOptions(), laraveltest.RefreshDatabase).FreezeSecond().Travel(900 * time.Nanosecond)
	user := createUser(t, client, "Taylor", "taylor@example.com", "secret")
	ctx := client.Context()
	permanent := issue(t, ctx, &user)
	expired := issue(t, ctx, &user, auth.ExpiresIn(0))
	temporary := issue(t, ctx, &user, auth.ExpiresIn(time.Hour+200*time.Nanosecond))
	deadline := client.Now().Truncate(time.Second).Add(time.Hour + time.Microsecond)
	if !temporary.Token.ExpiresAt.Equal(deadline) {
		t.Fatal(temporary.Token.ExpiresAt)
	}
	client.WithToken(expired.PlainText()).Get("/v1/me").AssertUnauthorized()
	device := client.WithToken(temporary.PlainText())
	device.TravelTo(deadline.Add(-time.Microsecond)).Get("/v1/me").AssertOK()
	device.Travel(time.Microsecond).Get("/v1/me").AssertUnauthorized().AssertHeader("WWW-Authenticate", `Bearer error="invalid_token"`)
	client.Command("auth:prune-tokens --hours=-1").AssertExitCode(2)
	client.Command("auth:prune-tokens --hours=0").AssertSuccessful().AssertErrorOutputContains("1 expired personal access token deleted.")
	client.Travel(24 * time.Hour).Command("auth:prune-tokens").AssertSuccessful().AssertErrorOutputContains("No expired personal access tokens found.")
	client.Travel(time.Microsecond).Command("auth:prune-tokens").AssertSuccessful().AssertErrorOutputContains("1 expired personal access token deleted.")
	client.AssertDatabaseCount("personal_access_tokens", 1)
	client.WithToken(permanent.PlainText()).Get("/v1/me").AssertOK()
}

type account struct{ ID string }

func (u account) AuthIdentifier() string  { return u.ID }
func (account) AuthPassword() string      { return "" }
func (account) AuthRememberToken() string { return "" }

func TestTokensBelongToTheConfiguredUserTypeWithUUIDKeys(t *testing.T) {
	o := options()
	o.Migrations = []db.Migration{{Name: "0001_create_accounts", Run: func(ctx context.Context) error {
		if err := schema.Create(ctx, "accounts", func(table *schema.Blueprint) {
			table.UUID("id").Primary()
		}); err != nil {
			return err
		}
		return schema.Create(ctx, "personal_access_tokens", func(table *schema.Blueprint) {
			table.ID()
			table.ForeignUUID("user_id").Index().References("accounts", "id").CascadeOnDelete()
			table.String("name")
			table.Char("token").Length(64)
			table.Text("scopes")
			table.Timestamp("created_at")
			table.Timestamp("last_used_at").Nullable()
			table.Timestamp("expires_at").Nullable().Index()
		})
	}}}
	o.Middleware = func(m *laravel.Middleware, cfg *config.Config) {
		m.Web.Append(auth.Session[account]{})
		m.Tokens = true
	}
	o.Routes.API = func(route *routing.Router, cfg *config.Config) {
		route.Middleware(auth.Authenticate{}).Get("/account", func(r *web.Request) *web.Response {
			return web.Text(auth.User[account](r).ID)
		})
	}
	client := laraveltest.New(t, o, laraveltest.RefreshDatabase)
	ctx := client.Context()
	owner := account{ID: str.UUID()}
	if err := db.Table("accounts").Insert(ctx, db.Values{"id": owner.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.Tokens(ctx, &User{}); err == nil || !strings.Contains(err.Error(), "account") {
		t.Fatalf("wrong owner type: %v", err)
	}
	token, err := auth.CreateToken(ctx, &owner, "Phone")
	if err != nil {
		t.Fatal(err)
	}
	client.WithToken(token.PlainText()).Get("/api/account").AssertOK().AssertSee(owner.ID)
	if _, err := db.Table("accounts").WhereEq("id", owner.ID).Delete(ctx); err != nil {
		t.Fatal(err)
	}
	client.AssertDatabaseCount("personal_access_tokens", 0)
}

func TestAUsageWriteFailureIsReportedWithoutRejectingTheToken(t *testing.T) {
	o := tokenOptions()
	var reported error
	o.Errors.Report = func(_ context.Context, err error) { reported = err }
	client := laraveltest.New(t, o, laraveltest.RefreshDatabase)
	user := createUser(t, client, "Taylor", "taylor@example.com", "secret")
	token := issue(t, client.Context(), &user)
	_, err := db.Exec(client.Context(), `CREATE TRIGGER reject_touch BEFORE UPDATE OF last_used_at ON personal_access_tokens
		BEGIN SELECT RAISE(FAIL, 'cannot record usage'); END`)
	if err != nil {
		t.Fatal(err)
	}
	client.WithToken(token.PlainText()).Get("/v1/me").AssertOK().AssertJSONPath("token.last_used_at", nil)
	if reported == nil || !strings.Contains(reported.Error(), "cannot record usage") {
		t.Fatalf("reported %v", reported)
	}
}
