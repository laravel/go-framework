package laraveltest

import (
	"errors"
	"hash/fnv"
	"sync"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/factory"
	"go.laravel.com/hash"
	"go.laravel.com/model"
)

// Create inserts a model that the factory builds, with each of states
// applied after the factory's own, with [Client.Context], and
// returns it with its ID. An error fails the test:
//
//	user := client.Create(factories.User)
//	unverified := client.Create(factories.User.State(factories.Unverified))
//	taylor := client.Create(factories.User, func(u *models.User) { u.Name = "Taylor" })
//	post := client.Create(factories.Post.For("user", user))
func (c *Client) Create[M any](f *factory.Factory[M], states ...func(m *M)) M {
	c.t.Helper()

	m, err := f.Create(c.Context(), states...)
	if err != nil {
		c.t.Fatalf("creating a %T with a factory: %v", m, err)
	}

	return m
}

// CreateMany inserts count models that the factory builds, as
// [Client.Create] does, in one transaction.
func (c *Client) CreateMany[M any](count int, f *factory.Factory[M], states ...func(m *M)) []M {
	c.t.Helper()

	models, err := f.CreateMany(c.Context(), count, states...)
	if err != nil {
		var m M
		c.t.Fatalf("creating %d of %T with a factory: %v", count, m, err)
	}

	return models
}

// InsertMany inserts count models that the factory builds, with multi-row
// inserts and without hooks or events, as factory.Factory.InsertMany does.
// An error fails the test.
func (c *Client) InsertMany[M any](count int, f *factory.Factory[M], states ...func(m *M)) {
	c.t.Helper()

	if err := f.InsertMany(c.Context(), count, states...); err != nil {
		var m M
		c.t.Fatalf("inserting %d of %T with a factory: %v", count, m, err)
	}
}

// Make returns a model that the factory builds, with each of states
// applied, without inserting it, for code that takes a model, such as a
// policy.
func (c *Client) Make[M any](f *factory.Factory[M], states ...func(m *M)) M {
	return f.Make(c.Context(), states...)
}

// AssertModelExists asserts that the model's row exists, finding it by its
// ID.
func (c *Client) AssertModelExists[M any](m *M) *Client {
	c.t.Helper()

	if !c.modelExists(m) {
		c.t.Errorf("the row of %T %+v doesn't exist", *m, *m)
	}

	return c
}

// AssertModelMissing asserts that the model's row doesn't exist, such as
// after a request deletes it.
func (c *Client) AssertModelMissing[M any](m *M) *Client {
	c.t.Helper()

	if c.modelExists(m) {
		c.t.Errorf("the row of %T %+v exists, want it missing", *m, *m)
	}

	return c
}

func (c *Client) modelExists[M any](m *M) bool {
	c.t.Helper()

	_, err := model.Fresh(c.Context(), m)
	if notFound := (*db.NotFoundError)(nil); errors.As(err, &notFound) {
		return false
	}
	if err != nil {
		c.t.Fatalf("finding the row of %T: %v", *m, err)
	}

	return true
}

// fakers holds each running test's seeded faker, whose random values and
// Unique set every client of the test draws from.
var fakers sync.Map

// Faker returns the client's faker, which [Client.Context] carries, so
// factories that run with it, such as through [Client.Create], use it. It
// hashes passwords with the application's hasher, its times count from the
// application's clock, which [Client.Travel] moves, and its values are
// seeded from the test's name, so a test that fails gets the same values
// when it runs again.
//
// Every client of a test draws from one seeded faker, so values from Unique
// don't repeat across the test's clients.
func (c *Client) Faker() *factory.Faker {
	return c.faker
}

// fakerFor returns a faker for app that draws from t's seeded faker.
func fakerFor(t testing.TB, app *laravel.App) *factory.Faker {
	base, ok := fakers.Load(t)
	if !ok {
		name := fnv.New64a()
		name.Write([]byte(t.Name()))
		var loaded bool
		if base, loaded = fakers.LoadOrStore(t, &factory.Faker{Seed: name.Sum64()}); !loaded {
			t.Cleanup(func() { fakers.Delete(t) })
		}
	}
	ctx := app.Context(t.Context())

	return base.(*factory.Faker).With(func() time.Time { return date.Now(ctx) }, hash.From(ctx))
}
