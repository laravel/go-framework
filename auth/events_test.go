package auth_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/eventtest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

func TestLoginEventsDistinguishAttemptsSessionsAndRememberCookies(t *testing.T) {
	client, _ := newClient(t)
	client = client.WithoutRedirects()
	user := createUser(t, client, "Taylor", "taylor@laravel.com", "secret")
	dispatched := eventtest.New(client)

	client.Post("/login", url.Values{"email": {user.Email}, "password": {"secret"}, "remember": {"1"}}).AssertRedirect("/dashboard")
	remembered := client.Find[User](user.ID)
	client.Get("/whoami").AssertSee("Taylor")
	client.SetCookie(laraveltest.Config().Session.Cookie, "")
	client.Get("/whoami").AssertSee("Taylor")
	client.Post("/logout-current-device", nil).AssertRedirect("/")
	client.Post("/logout", nil).AssertRedirect("/")

	want := []any{
		auth.AttemptingLogin{Login: user.Email, Remember: true},
		auth.CredentialsValidated[User]{User: user},
		auth.LoggedIn[User]{User: user, Remember: true},
		auth.UserAuthenticated[User]{User: user},
		auth.UserAuthenticated[User]{User: remembered},
		auth.LoggedIn[User]{User: remembered, Remember: true},
		auth.UserAuthenticated[User]{User: remembered},
		auth.CurrentDeviceLoggedOut[User]{User: remembered},
	}
	if diff := cmp.Diff(want, dispatched.Dispatched[any]()); diff != "" {
		t.Fatalf("authentication events (-want +got):\n%s", diff)
	}
}

func TestRejectedAndThrottledLoginEvents(t *testing.T) {
	client, _ := newClient(t)
	client.Freeze()
	user := createUser(t, client, "Taylor", "taylor@laravel.com", "secret")
	dispatched := eventtest.New(client)

	client.Post("/login", url.Values{"email": {"unknown@example.com"}, "password": {"wrong"}}).AssertInvalid("email")
	client.WithIP("2001:db8::1").Post("/login-or-register", url.Values{"email": {user.Email}, "password": {"wrong"}}).
		AssertInvalidIn("login", "email")
	client.Travel(15*time.Second).WithIP("2001:db8::2").Post("/login-or-register", url.Values{"email": {"TAYLOR@laravel.com"}, "password": {"secret"}}).
		AssertInvalidIn("login", "email")

	want := []any{
		auth.AttemptingLogin{Login: "unknown@example.com"},
		auth.LoginFailed[User]{Login: "unknown@example.com"},
		auth.AttemptingLogin{Login: user.Email},
		auth.LoginFailed[User]{User: &user, Login: user.Email},
		auth.LoginThrottled{Login: "TAYLOR@laravel.com", IP: "2001:db8::2", RetryAfter: 45 * time.Second},
	}
	if diff := cmp.Diff(want, dispatched.Dispatched[any]()); diff != "" {
		t.Fatalf("login events (-want +got):\n%s", diff)
	}
}

func TestLoginEventsExposeTheCurrentUserToListeners(t *testing.T) {
	app := options()
	var logins []bool
	app.Listeners = []laravel.Listener{
		laravel.Listen(func(ctx context.Context, e auth.LoggedIn[User]) error {
			if user := auth.User[User](ctx); user == nil || user.ID != e.User.ID {
				t.Error("the listener couldn't read the logged-in user")
			}
			logins = append(logins, auth.ViaRemember(ctx))

			return nil
		}),
	}
	client := laraveltest.New(t, app, laraveltest.RefreshDatabase).WithoutRedirects()
	user := createUser(t, client, "Taylor", "taylor@laravel.com", "secret")
	client.Post("/login", url.Values{"email": {user.Email}, "password": {"secret"}, "remember": {"1"}}).AssertRedirect("/dashboard")
	client.SetCookie(app.Config.Session.Cookie, "")
	client.Get("/whoami").AssertSee("Taylor")
	if diff := cmp.Diff([]bool{false, true}, logins); diff != "" {
		t.Fatalf("ViaRemember in LoggedIn (-want +got):\n%s", diff)
	}
}

func TestRegistrationAndDirectLoginEvents(t *testing.T) {
	app := options()
	app.Routes.Web = func(route *routing.Router, _ *config.Config) {
		route.Post("/register", func(r *web.Request) *web.Response {
			user := User{ID: 42, Name: "Taylor"}
			if err := event.Dispatch(r, auth.Registered[User]{User: user}); err != nil {
				return web.Fail(err)
			}
			if err := auth.Login(r, &user, false); err != nil {
				return web.Fail(err)
			}

			return web.NoContent()
		})
	}
	client := laraveltest.New(t, app)
	dispatched := eventtest.New(client)
	client.Post("/register", nil).AssertNoContent()

	user := User{ID: 42, Name: "Taylor"}
	want := []any{auth.Registered[User]{User: user}, auth.LoggedIn[User]{User: user}, auth.UserAuthenticated[User]{User: user}}
	if diff := cmp.Diff(want, dispatched.Dispatched[any]()); diff != "" {
		t.Fatalf("registration events (-want +got):\n%s", diff)
	}
}

func TestAuthenticationReportsListenerFailuresWithoutInterruptingLoginOrCommit(t *testing.T) {
	app := options()
	failed := errors.New("login audit failed")
	var calls []string
	app.Listeners = []laravel.Listener{
		laravel.ListenAtDispatch(func(ctx context.Context, e auth.LoggedIn[User]) error {
			calls = append(calls, "at dispatch")
			return failed
		}),
		laravel.Listen(func(ctx context.Context, e auth.LoggedIn[User]) error {
			calls = append(calls, "logged in")
			panic("login notification failed")
		}),
		laravel.Listen(func(ctx context.Context, e auth.UserAuthenticated[User]) error {
			calls = append(calls, "authenticated")
			return failed
		}),
	}
	app.Routes.Web = func(route *routing.Router, _ *config.Config) {
		route.Post("/login", func(r *web.Request) *web.Response {
			err := db.Transaction(r, func(ctx context.Context) error {
				if err := auth.Login(r.WithContext(ctx), &User{ID: 42}, false); err != nil {
					return err
				}
				calls = append(calls, "before commit")

				return db.AfterCommit(ctx, func(context.Context) error {
					calls = append(calls, "after commit")
					return nil
				})
			})
			if err != nil {
				return web.Fail(err)
			}

			return web.NoContent()
		})
	}
	client := laraveltest.New(t, app)
	client.Post("/login", nil).AssertNoContent().AssertReported(failed).
		AssertReportedWhere(func(err error) bool { return strings.Contains(err.Error(), "login notification failed") })
	want := []string{"at dispatch", "before commit", "logged in", "authenticated", "after commit"}
	if diff := cmp.Diff(want, calls); diff != "" {
		t.Fatalf("listener order (-want +got):\n%s", diff)
	}

	if err := event.Dispatch(client.Context(), auth.LoggedIn[User]{}); !errors.Is(err, failed) {
		t.Fatalf("explicit dispatch returned %v, want %v", err, failed)
	}
}

func TestProviderErrorsAreNotFailedLogins(t *testing.T) {
	client := laraveltest.New(t, options())
	dispatched := eventtest.New(client)
	client.Post("/login", url.Values{"email": {"taylor@laravel.com"}, "password": {"secret"}}).AssertStatus(http.StatusInternalServerError)
	dispatched.AssertDispatched[auth.AttemptingLogin]()
	dispatched.AssertNotDispatched[auth.LoginFailed[User]]()
}
