package passkeys_test

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/postgres"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"

	"go.laravel.com/auth/passkeys"
	"go.laravel.com/auth/passkeys/passkeystest"
)

// newPostgresApp returns a client for an application on a new PostgreSQL
// database of its own, beside the one in LARAVEL_TEST_POSTGRES_URL, which it
// drops after the test. Its requests commit as they would in production,
// rather than in a test transaction, so concurrent requests contend for the
// passkey's row lock.
func newPostgresApp(t *testing.T) *laraveltest.Client {
	raw := os.Getenv("LARAVEL_TEST_POSTGRES_URL")
	if raw == "" {
		t.Skip("LARAVEL_TEST_POSTGRES_URL is not set")
	}
	admin, err := db.Open(db.Config{URL: raw}, postgres.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	name := "passkeys_" + strings.ToLower(rand.Text())
	if _, err := admin.Exec(t.Context(), "create database "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "drop database "+name+" with (force)") })
	dsn, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	dsn.Path = "/" + name

	client := laraveltest.New(t, laravel.Options{
		Drivers:  []db.Driver{postgres.Driver},
		Packages: []laravel.Package{passkeys.New()},
		Middleware: func(m *laravel.Middleware, _ *config.Config) {
			m.Web.Append(auth.Session[User]{})
		},
		Routes: laravel.Routes{Web: routes, API: apiRoutes},
	}, laraveltest.Env(map[string]string{"DATABASE_URL": dsn.String(), "SESSION_DRIVER": "memory", "CACHE_STORE": "memory", "APP_URL": origin, "APP_NAME": "Laravel"}))
	for _, migrate := range []func(context.Context) error{createUsersTable, passkeys.CreateTable} {
		if err := migrate(client.Context()); err != nil {
			t.Fatal(err)
		}
	}

	return client
}

// TestOnPostgres runs a whole flow where users.id and passkeys.user_id are
// bigints, which Passkey.UserID holds as a string.
func TestOnPostgres(t *testing.T) {
	client := newPostgresApp(t)
	taylor := createUser(t, client, "taylor@laravel.com")
	abigail := createUser(t, client, "abigail@laravel.com")
	mine, theirs := passkeystest.New(origin), passkeystest.New(origin)
	register(t, client, taylor, mine, "Laptop").AssertCreated()
	register(t, client, abigail, theirs, "Phone").AssertCreated()

	browser := client.NewBrowser()
	browser.PostJSON("/passkeys/login", map[string]any{"credential": loginResponse(t, browser, mine)}).AssertOK().AssertJSONPath("email", "taylor@laravel.com")
	options := browser.GetJSON("/passkeys/confirm/options").AssertOK().AssertJSONCount("options.allowCredentials", 1)
	res, _ := theirs.LoginWith(theirs.Credentials[0], options.Body)
	browser.PostJSON("/passkeys/confirm", map[string]any{"credential": res}).AssertUnprocessable().AssertError(passkeys.ErrUnknown)
	options = browser.GetJSON("/passkeys/confirm/options").AssertOK()
	res, _ = mine.Login(options.Body)
	browser.PostJSON("/passkeys/confirm", map[string]any{"credential": res}).AssertNoContent()
	browser.Get("/settings/security").AssertOK()
}

// TestConcurrentLoginsOnPostgres sends logins at once that only one may win.
func TestConcurrentLoginsOnPostgres(t *testing.T) {
	client := newPostgresApp(t)
	user := createUser(t, client, "taylor@laravel.com")
	authenticator := passkeystest.New(origin)
	authenticator.Counter, authenticator.BackupEligible, authenticator.BackedUp = true, false, false
	register(t, client, user, authenticator, "Security key").AssertCreated()
	const n = 8

	t.Run("the same challenge", func(t *testing.T) {
		options := client.GetJSON("/api/passkeys/login/options").AssertOK()
		res, _ := authenticator.Login(options.Body)
		body := map[string]any{"credential": res, "challenge_id": options.JSON[map[string]any]()["challenge_id"]}
		statuses := race(n, func(int) int { return client.NewBrowser().PostJSON("/api/passkeys/login", body).Status })
		if statuses[http.StatusOK] != 1 || statuses[http.StatusUnprocessableEntity] != n-1 {
			t.Fatalf("got statuses %v, want one 200", statuses)
		}
	})

	// A clone answers n challenges with the same counter. The row lock makes
	// each login see the counter the one before it stored, so one wins.
	t.Run("the same counter", func(t *testing.T) {
		before := authenticator.Credentials[0].SignCount
		bodies := make([]map[string]any, n)
		for i := range n {
			options := client.GetJSON("/api/passkeys/login/options").AssertOK()
			authenticator.Credentials[0].SignCount = before
			res, _ := authenticator.Login(options.Body)
			bodies[i] = map[string]any{"credential": res, "challenge_id": options.JSON[map[string]any]()["challenge_id"]}
		}
		statuses := race(n, func(i int) int { return client.NewBrowser().PostJSON("/api/passkeys/login", bodies[i]).Status })
		if statuses[http.StatusOK] != 1 || statuses[http.StatusUnprocessableEntity] != n-1 {
			t.Fatalf("got statuses %v, want one 200", statuses)
		}
		stored, err := model.Query[passkeys.Passkey]().First(client.Context())
		if err != nil || stored.SignCount != int64(before)+1 {
			t.Fatalf("the stored counter is %d, %v, want %d", stored.SignCount, err, before+1)
		}
	})
}

// race calls f with 0 to n-1 at once and counts the statuses it returns.
func race(n int, f func(i int) int) map[int]int {
	var mu sync.Mutex
	var wg sync.WaitGroup
	statuses := map[int]int{}
	start := make(chan struct{})
	for i := range n {
		wg.Go(func() {
			<-start
			status := f(i)
			mu.Lock()
			statuses[status]++
			mu.Unlock()
		})
	}
	close(start)
	wg.Wait()

	return statuses
}
