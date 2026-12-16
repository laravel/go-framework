package passkeys_test

import (
	"context"
	"encoding/json/v2"
	"strconv"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"

	"go.laravel.com/auth/passkeys"
	"go.laravel.com/auth/passkeys/passkeystest"
)

const origin = "http://localhost"

type User struct {
	ID            int64     `json:"id"`
	Name          string    `json:"name"`
	Email         string    `json:"email"`
	Password      string    `json:"-"`
	RememberToken *string   `json:"-"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func (u User) AuthIdentifier() string { return strconv.FormatInt(u.ID, 10) }
func (u User) AuthPassword() string   { return u.Password }

func (u User) AuthRememberToken() string {
	if u.RememberToken == nil {
		return ""
	}

	return *u.RememberToken
}

func (u User) PasskeyUserHandle() string  { return "user-" + u.AuthIdentifier() }
func (u User) PasskeyDisplayName() string { return u.Name }
func (u User) PasskeyUsername() string    { return u.Email }

func createUsersTable(ctx context.Context) error {
	return db.From(ctx).Schema().Create(ctx, "users", func(table *db.Blueprint) {
		table.ID()
		table.String("name")
		table.String("email").Unique()
		table.String("password")
		table.RememberToken()
		table.Timestamps()
	})
}

// routes wires the package the way the documentation does, on web routes
// with a session and on API routes without one.
func routes(route *routing.Router, _ *config.Config) {
	route.Get("/passkeys/login/options", passkeys.LoginOptions)
	route.Post("/passkeys/login", func(r *web.Request) *web.Response {
		user, err := passkeys.Login[User](r)
		if err != nil {
			return web.Fail(err)
		}
		if err := auth.Login(r, user, false); err != nil {
			return web.Fail(err)
		}

		return web.JSON(user)
	})

	route.Middleware(auth.Authenticate{}).Group(func(route *routing.Router) {
		route.Get("/me", func(r *web.Request) *web.Response {
			return web.JSON(r.User[User]())
		})
		route.Get("/user/passkeys", func(r *web.Request) *web.Response {
			list, err := passkeys.For(r, r.User[User]())
			if err != nil {
				return web.Fail(err)
			}

			return web.JSON(list)
		})
		route.Get("/user/passkeys/options", func(r *web.Request) *web.Response {
			return passkeys.RegistrationOptions(r, r.User[User]())
		})
		route.Post("/user/passkeys", func(r *web.Request) *web.Response {
			form, err := r.JSON[struct {
				Name string `json:"name"`
			}]()
			if err != nil {
				return web.Fail(err)
			}
			passkey, err := passkeys.Register(r, r.User[User](), form.Name)
			if err != nil {
				return web.Fail(err)
			}

			return web.Created(passkey)
		})
		route.Get("/passkeys/confirm", func(r *web.Request) *web.Response {
			return web.Text("Confirm with your passkey.")
		}).Name("passkeys.confirm")
		route.Get("/passkeys/confirm/options", func(r *web.Request) *web.Response {
			return passkeys.ConfirmOptions(r, r.User[User]())
		})
		route.Post("/passkeys/confirm", func(r *web.Request) *web.Response {
			if err := passkeys.Confirm(r, r.User[User]()); err != nil {
				return web.Fail(err)
			}

			return web.NoContent()
		})
		route.Middleware(passkeys.RequireConfirmation{}).Group(func(route *routing.Router) {
			route.Get("/settings/security", func(r *web.Request) *web.Response {
				return web.Text("Security settings")
			})
			route.Delete("/user/passkeys/{passkey}", func(r *web.Request) *web.Response {
				id, err := r.PathInt("passkey")
				if err != nil {
					return web.Fail(err)
				}
				if err := passkeys.Delete(r, r.User[User](), id); err != nil {
					return web.Fail(err)
				}

				return web.NoContent()
			})
		})
	})
}

func apiRoutes(route *routing.Router, _ *config.Config) {
	route.Get("/passkeys/login/options", passkeys.LoginOptions)
	route.Post("/passkeys/login", func(r *web.Request) *web.Response {
		user, err := passkeys.Login[User](r)
		if err != nil {
			return web.Fail(err)
		}

		return web.JSON(user)
	})
}

func newApp(t testing.TB, with ...laraveltest.Option) *laraveltest.Client {
	t.Helper()

	with = append([]laraveltest.Option{
		laraveltest.Env(map[string]string{"DATABASE_URL": "sqlite::memory:", "SESSION_DRIVER": "memory", "CACHE_STORE": "memory", "APP_URL": origin, "APP_NAME": "Laravel"}),
		laraveltest.RefreshDatabase,
	}, with...)

	return laraveltest.New(t, laravel.Options{
		Drivers:  []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{passkeys.New()},
		Migrations: []db.Migration{
			{Name: "0001_01_01_000000_create_users_table", Run: createUsersTable},
			{Name: "2026_12_16_000000_create_passkeys_table", Run: passkeys.CreateTable},
		},
		Middleware: func(m *laravel.Middleware, _ *config.Config) {
			m.Web.Append(auth.Session[User]{})
		},
		Routes: laravel.Routes{Web: routes, API: apiRoutes},
	}, with...)
}

func createUser(t testing.TB, client *laraveltest.Client, email string) *User {
	t.Helper()
	user := User{Name: "Taylor Otwell", Email: email, Password: "unused"}
	if err := model.Create(client.Context(), &user); err != nil {
		t.Fatal(err)
	}

	return &user
}

// register runs a full registration for user with authenticator.
func register(t testing.TB, client *laraveltest.Client, user *User, authenticator *passkeystest.Authenticator, name string) *webtest.Response {
	t.Helper()
	acting := client.ActingAs(user)
	options := acting.GetJSON("/user/passkeys/options").AssertOK()
	credential, err := authenticator.Register(options.Body)
	if err != nil {
		t.Fatal(err)
	}

	return acting.PostJSON("/user/passkeys", map[string]any{"name": name, "credential": credential})
}

// loginResponse fetches login options and returns the authenticator's answer.
func loginResponse(t testing.TB, client *laraveltest.Client, authenticator *passkeystest.Authenticator) *passkeystest.Response {
	t.Helper()
	options := client.GetJSON("/passkeys/login/options").AssertOK()
	credential, err := authenticator.Login(options.Body)
	if err != nil {
		t.Fatal(err)
	}

	return credential
}

// mutate re-encodes v as JSON and passes the decoded object to change.
func mutate(t testing.TB, v any, change func(body map[string]any)) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	change(body)

	return body
}
