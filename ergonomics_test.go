package laravel_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth/social"
	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/httpclient"
	"go.laravel.com/laraveltest"
	"go.laravel.com/mail"
	"go.laravel.com/mailtest"
	"go.laravel.com/middleware"
	"go.laravel.com/queue"
	"go.laravel.com/queuetest"
	"go.laravel.com/redis"
	"go.laravel.com/routing"
	"go.laravel.com/storage"
	"go.laravel.com/tracing"
	"go.laravel.com/web"
)

func TestBatchCErgonomicsClientRouteHelpers(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/posts/{post}", func(r *web.Request) *web.Response {
					return web.Text("post:" + r.PathValue("post"))
				}).Name("posts.show")
				route.Middleware(middleware.ValidateSignature{}).
					Get("/unsubscribe/{user}", func(r *web.Request) *web.Response {
						return web.Text("unsubscribed:" + r.PathValue("user"))
					}).Name("unsubscribe")
				route.Middleware(middleware.ValidateSignature{}).
					Get("/invite/{code}", func(r *web.Request) *web.Response {
						return web.Text("invited:" + r.PathValue("code"))
					}).Name("invite")
			},
		},
	})

	client.Get(client.Route("posts.show", "post", 42)).AssertOK().AssertSee("post:42")
	client.Get(client.SignedRoute("unsubscribe", "user", 7)).AssertOK().AssertSee("unsubscribed:7")
	client.Get(client.TemporarySignedRoute("invite", time.Hour, "code", "abc")).AssertOK().AssertSee("invited:abc")
}

func TestBatchCErgonomicsTracingKeyValueArgs(t *testing.T) {
	options := laravel.Options{
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/work", func(r *web.Request) *web.Response {
					_, span := tracing.Start(r, "CustomWork",
						"post.id", int64(42),
						"cached", true,
						"tags", []string{"go", "laravel"},
						slog.String("env", "test"),
					)
					span.End()
					return web.Text("ok")
				})
			},
		},
	}
	exporter := traced(&options)
	client := laraveltest.New(t, options)

	client.Get("/work").AssertOK()

	span := spanNamed(t, exporter.GetSpans(), "CustomWork")
	got := map[string]any{}
	for _, attr := range span.Attributes {
		got[string(attr.Key)] = attr.Value.AsInterface()
	}
	if got["post.id"] != int64(42) || got["cached"] != true || got["env"] != "test" {
		t.Errorf("span attributes = %#v, want post.id=42 cached=true env=test", got)
	}
	tags, _ := got["tags"].([]string)
	if !slices.Equal(tags, []string{"go", "laravel"}) {
		t.Errorf("span tags = %#v, want [go laravel]", got["tags"])
	}
}

func TestBatchCErgonomicsRedisTypeAliases(t *testing.T) {
	var script *redis.Script = redis.NewScript("return 1")
	if script == nil {
		t.Fatal("redis.NewScript returned nil")
	}
	var _ func(pipe redis.Pipeliner) *redis.StringCmd
	var _ *redis.IntCmd
	var _ *redis.MapStringStringCmd
	var _ redis.Z
}

func TestBatchCErgonomicsMailAddr(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{})
	fake := mailtest.New(client)

	err := mail.To(mail.Addr("ops@example.com")).
		CC(mail.Addr("taylor@laravel.com", "Taylor Otwell")).
		Send(client.Context(), mail.Message{
			Subject: "Deployed",
			Text:    "Release live.",
		})
	if err != nil {
		t.Fatal(err)
	}

	sent := fake.Sent[mail.Message]()
	if len(sent) != 1 {
		t.Fatalf("sent %d emails, want 1", len(sent))
	}
	email := sent[0]
	if len(email.To) != 1 || email.To[0].Email != "ops@example.com" || email.To[0].Name != "" {
		t.Errorf("To = %+v", email.To)
	}
	if len(email.CC) != 1 || email.CC[0].Email != "taylor@laravel.com" || email.CC[0].Name != "Taylor Otwell" {
		t.Errorf("CC = %+v", email.CC)
	}
}

func TestBatchCErgonomicsConsoleShutdownSignals(t *testing.T) {
	signals := console.ShutdownSignals()
	if !slices.Contains(signals, os.Interrupt) {
		t.Errorf("ShutdownSignals() = %v, want os.Interrupt included", signals)
	}
}

func TestBatchCErgonomicsCacheLockRunAndBlockRun(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{})
	ctx := client.Context()

	// Run acquires, executes fn, and releases.
	var called bool
	ran, err := cache.Lock(ctx, "job:1", time.Minute).Run(ctx, func(ctx context.Context) error {
		called = true
		return nil
	})
	if err != nil || !ran || !called {
		t.Fatalf("Run = (%v, %v), called=%v; want (true, nil), called=true", ran, err, called)
	}
	if locked, _ := cache.Lock(ctx, "job:1", time.Minute).IsLocked(ctx); locked {
		t.Fatal("lock was still held after Run returned")
	}

	// Run returns (false, nil) without running fn when held by another owner.
	holder := cache.Lock(ctx, "job:2", time.Minute)
	if ok, err := holder.Acquire(ctx); err != nil || !ok {
		t.Fatalf("Acquire = (%v, %v)", ok, err)
	}
	called = false
	ran, err = cache.Lock(ctx, "job:2", time.Minute).Run(ctx, func(ctx context.Context) error {
		called = true
		return nil
	})
	if err != nil || ran || called {
		t.Fatalf("Run while locked = (%v, %v), called=%v; want (false, nil), called=false", ran, err, called)
	}
	_, _ = holder.Release(ctx)

	// Run releases the lock even if fn panics.
	func() {
		defer func() { _ = recover() }()
		_, _ = cache.Lock(ctx, "job:panic", time.Minute).Run(ctx, func(ctx context.Context) error {
			panic("boom")
		})
	}()
	if locked, _ := cache.Lock(ctx, "job:panic", time.Minute).IsLocked(ctx); locked {
		t.Fatal("lock was still held after panicking Run")
	}

	// BlockRun waits for release, runs fn, and releases again.
	holder = cache.Lock(ctx, "job:3", time.Minute)
	if ok, err := holder.Acquire(ctx); err != nil || !ok {
		t.Fatalf("Acquire = (%v, %v)", ok, err)
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		_, _ = holder.Release(ctx)
	}()
	called = false
	if err := cache.Lock(ctx, "job:3", time.Minute).BlockRun(ctx, time.Second, func(ctx context.Context) error {
		called = true
		return nil
	}); err != nil || !called {
		t.Fatalf("BlockRun = %v, called=%v; want nil, true", err, called)
	}
	if locked, _ := cache.Lock(ctx, "job:3", time.Minute).IsLocked(ctx); locked {
		t.Fatal("lock was still held after BlockRun returned")
	}

	// BlockRun returns LockTimeoutError when lock stays held.
	holder = cache.Lock(ctx, "job:4", time.Minute)
	_, _ = holder.Acquire(ctx)
	defer holder.Release(ctx)
	err = cache.Lock(ctx, "job:4", time.Minute).BlockRun(ctx, 20*time.Millisecond, func(ctx context.Context) error {
		return nil
	})
	if _, ok := errors.AsType[*cache.LockTimeoutError](err); !ok {
		t.Fatalf("BlockRun timeout = %v, want *cache.LockTimeoutError", err)
	}
}

type batchErgoJob struct {
	Item int
}

var (
	batchErgoMu   sync.Mutex
	batchErgoSeen []int
)

func (j batchErgoJob) Handle(context.Context) error {
	batchErgoMu.Lock()
	batchErgoSeen = append(batchErgoSeen, j.Item)
	batchErgoMu.Unlock()
	return nil
}

func TestBatchCErgonomicsQueueTypedSlices(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Drivers:    []db.Driver{sqlite.Driver},
		Jobs:       []any{batchErgoJob{}},
		Migrations: []db.Migration{{Name: "2026_11_27_000001_queue", Run: queue.CreateTables}},
	}, laraveltest.Env(map[string]string{"DATABASE_URL": "sqlite::memory:"}), laraveltest.RefreshDatabase)

	fake := queuetest.New(client)
	items := []batchErgoJob{{Item: 1}, {Item: 2}, {Item: 3}}

	if ids, err := queue.Bulk(client.Context(), items); err != nil || len(ids) != 3 {
		t.Fatalf("queue.Bulk(items) = (%d ids, %v), want 3 ids", len(ids), err)
	}
	fake.AssertPushedTimes[batchErgoJob](3)

	if _, err := queue.NewBatch(items).Name("TypedSlice").Dispatch(client.Context()); err != nil {
		t.Fatalf("queue.NewBatch(items): %v", err)
	}
	fake.AssertBatched(func(b queue.Batched) bool {
		return b.Name == "TypedSlice" && len(b.Jobs) == 3
	})

	if _, err := queue.NewChain(items).Dispatch(client.Context()); err != nil {
		t.Fatalf("queue.NewChain(items): %v", err)
	}
}

func TestBatchCErgonomicsEventAndStorageJSON(t *testing.T) {
	stream := strings.NewReader("data: {\"delta\":\"hi\"}\n\n")
	type chunk struct {
		Delta string `json:"delta"`
	}
	for ev, err := range httpclient.Events(stream) {
		if err != nil {
			t.Fatal(err)
		}
		got, err := ev.JSON[chunk]()
		if err != nil || got.Delta != "hi" {
			t.Fatalf("ev.JSON = (%+v, %v), want {Delta:hi}", got, err)
		}
	}

	client := laraveltest.New(t, laravel.Options{}, laraveltest.FakeDisk("local"))
	if err := storage.Put(client.Context(), "prefs.json", []byte(`{"theme":"dark"}`)); err != nil {
		t.Fatal(err)
	}
	type prefs struct {
		Theme string `json:"theme"`
	}
	got, err := storage.JSON[prefs](client.Context(), "prefs.json")
	if err != nil || got.Theme != "dark" {
		t.Fatalf("storage.JSON = (%+v, %v), want {Theme:dark}", got, err)
	}
}

type recordingTransport struct {
	key  string
	sent *[]string
}

func (r recordingTransport) Send(_ context.Context, email *mail.Email) error {
	*r.sent = append(*r.sent, r.key+":"+email.Subject)
	return nil
}

type registerTestPackage struct {
	sent *[]string
}

func (p registerTestPackage) Register(app *laravel.Registrar) error {
	app.Mailer("marketing", recordingTransport{key: "pkg", sent: p.sent})
	return nil
}

type registerTestMail struct{}

func (registerTestMail) Build() mail.Message {
	return mail.Message{Subject: "Hello", Text: "World"}
}

func TestOptionsRegisterUsesTestEnv(t *testing.T) {
	var sent []string
	client := laraveltest.New(t, laravel.Options{
		Packages: []laravel.Package{registerTestPackage{sent: &sent}},
		Register: func(app *laravel.Registrar) error {
			env := app.Env()
			app.Mailer("marketing", recordingTransport{
				key:  env.String("MARKETING_KEY", ""),
				sent: &sent,
			})
			app.SocialProvider("gitlab", social.OAuth2{
				AuthorizeURL: "https://gitlab.example.com/oauth/authorize",
				TokenURL:     "https://gitlab.example.com/oauth/token",
				Scopes:       []string{"openid"},
				ClientID:     env.String("GITLAB_CLIENT_ID", ""),
				ClientSecret: env.String("GITLAB_CLIENT_SECRET", ""),
				User:         social.UserInfo("https://gitlab.example.com/oauth/userinfo"),
			})
			return nil
		},
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/auth/gitlab", func(r *web.Request) *web.Response {
					return social.Redirect(r, "gitlab")
				})
			},
		},
	}, laraveltest.Env(map[string]string{
		"MARKETING_KEY":        "test-secret-key",
		"GITLAB_CLIENT_ID":     "gitlab-client-123",
		"GITLAB_CLIENT_SECRET": "gitlab-secret-456",
	}))

	if err := mail.Use("marketing").To(mail.Addr("taylor@laravel.com")).Send(client.Context(), registerTestMail{}); err != nil {
		t.Fatalf("mail.Use(marketing).Send: %v", err)
	}
	if !slices.Equal(sent, []string{"test-secret-key:Hello"}) {
		t.Fatalf("sent = %v, want [test-secret-key:Hello]", sent)
	}

	res := client.Get("/auth/gitlab").AssertStatus(302)
	loc := res.Header.Get("Location")
	if !strings.Contains(loc, "client_id=gitlab-client-123") {
		t.Fatalf("Location = %q, want client_id=gitlab-client-123", loc)
	}
}
