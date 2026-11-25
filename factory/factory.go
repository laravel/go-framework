// Package factory makes models with fake values, for tests and seeders.
//
// A factory wraps a definition, a plain function that returns a model with
// a value in each column. A state is a plain function that changes one.
// Both receive the [Faker], whose Now is the application's time. The
// skeleton keeps them in database/factories:
//
//	var User = factory.New(func(fake *factory.Faker) models.User {
//		return models.User{
//			Name:            fake.Name(),
//			Email:           fake.Unique().Email(),
//			EmailVerifiedAt: new(fake.Now()),
//			Password:        fake.Password(),
//		}
//	})
//
//	func Unverified(_ *factory.Faker, user *models.User) {
//		user.EmailVerifiedAt = nil
//	}
//
// Methods such as [Factory.For], [Factory.Has], and [Factory.AfterCreating]
// return a new factory, so a package can name variations of one:
//
//	var Post = factory.New(func(fake *factory.Faker) models.Post {
//		return models.Post{Title: fake.Sentence()}
//	}).For("user", User)
//
// [Factory.Create] inserts each model with model.Create, through ctx, so
// hooks, events, and timestamps work as they do in a handler, and the
// models join the transaction that ctx is in, such as a seeder's:
//
//	users, err := factories.User.State(factories.Unverified).CreateMany(ctx, 50)
//
// The definition's values come from the [Faker] that ctx carries: the
// test's, in a test, and one per run in db:seed. A test creates models
// with laraveltest's client.Create instead, which fails the test on an
// error.
package factory

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	"go.laravel.com/db"
	"go.laravel.com/model"
)

// A Factory makes models of type M: its definition's model, changed by
// its states, with the parents, children, and callbacks its methods add.
// Each method returns a new factory and leaves f as it was, so a factory
// in a package variable is safe to share between tests.
type Factory[M any] struct {
	definition func(fake *Faker) M
	states     []func(fake *Faker, m *M)
	sequences  []func(fake *Faker, m *M, i int)
	parents    []parent
	children   []child[M]
	making     []func(m *M)
	after      []func(ctx context.Context, m *M) error
	recycled   pool
}

// A parent is the model, or the factory of the model, that For gives a
// belongs_to or morph_to relationship.
type parent struct {
	relation string
	// model is the parent with an ID, or invalid when factory makes one.
	model   reflect.Value
	factory creator
}

// A child is the work that Has or Attach does once its model is created.
type child[M any] struct {
	// loads are the relationship paths that the work writes, which the
	// created model is loaded with.
	loads  []string
	create func(ctx context.Context, fake *Faker, recycled pool, m *M) error
}

// A creator is a factory of another model type, which For creates a parent
// with.
type creator interface {
	modelType() reflect.Type
	createAny(ctx context.Context, fake *Faker, recycled pool) (any, error)
}

// New returns a factory of the models that definition builds.
func New[M any](definition func(fake *Faker) M) *Factory[M] {
	return &Factory[M]{definition: definition}
}

// State returns a factory that applies states, in order, after the
// definition and the states it already has. Each state receives the faker
// that the definition does, so a state reads the application's time with
// fake.Now, and moves with a test that travels in time:
//
//	func Published(fake *factory.Faker, post *models.Post) {
//		post.PublishedAt = new(fake.Now().AddDate(0, 0, -1))
//	}
//
//	post := client.Create(factories.Post.State(factories.Published))
func (f *Factory[M]) State(states ...func(fake *Faker, m *M)) *Factory[M] {
	g := f.clone()
	g.states = append(g.states, states...)

	return g
}

// Sequence returns a factory that calls state with the faker, each model,
// and its index in the call that makes it, counting from 0, so the models
// of one CreateMany can differ:
//
//	users, err := factories.User.Sequence(func(_ *factory.Faker, user *models.User, i int) {
//		user.IsAdmin = i%2 == 0
//	}).CreateMany(ctx, 10)
func (f *Factory[M]) Sequence(state func(fake *Faker, m *M, i int)) *Factory[M] {
	g := f.clone()
	g.sequences = append(g.sequences, state)

	return g
}

// For returns a factory that gives each model a parent through its
// belongs_to relationship, such as a post's user. The parent is a model
// that exists, a pointer to one, or a factory, which creates a parent for
// each model. To give several models one parent, create it first and pass
// the model, or use [Factory.Recycle]:
//
//	factories.Post.For("user", user)
//	factories.Post.For("user", factories.User.State(factories.Unverified))
//
// Through a morph_to relationship, the parent is a model, or a factory of
// a model, that implements the relationship's interface, and For sets the
// type column too:
//
//	factories.Comment.For("commentable", factories.Video)
//
// The model holds a copy of its parent in the relationship's field. A For
// replaces an earlier one for the same relationship, and a state that sets
// the foreign key itself skips it, so no parent is created. It panics when
// the relationship isn't belongs_to or morph_to.
func (f *Factory[M]) For(relation string, of any) *Factory[M] {
	model.Associated(new(M), relation)

	p := parent{relation: relation}
	if maker, ok := of.(creator); ok {
		p.factory = maker
	} else {
		p.model = modelValue(of, "For")
	}
	g := f.clone()
	g.parents = append(slices.DeleteFunc(g.parents, func(q parent) bool { return q.relation == relation }), p)

	return g
}

// Has returns a factory that creates count models of children's factory
// for each model, through the model's has_one, has_many, or
// belongs_to_many relationship, or their polymorphic forms, such as a
// user's posts:
//
//	user, err := factories.User.Has("posts", 3, factories.Post).Create(ctx)
//
// A has_one or has_many child's foreign key holds the model's key, so a
// For of the child's factory on that relationship creates no other parent.
// A morph_one or morph_many child's type and key columns name the model,
// so its factory's For on the morph_to relationship creates no other
// parent either. A child through a join table gets a join row. The created model holds its
// children in the relationship's field, and theirs in turn.
func (f *Factory[M]) Has[R any](relation string, count int, children *Factory[R]) *Factory[M] {
	_ = model.Relate(new(M), relation, new(R))

	return f.has(relation, count, children, nil)
}

// HasWith returns a factory that creates count models of children's
// factory for each model, through its belongs_to_many relationship, as
// [Factory.Has] does, and sets the other columns of the ith child's join
// row from values(i):
//
//	factories.Post.HasWith("tags", 2, factories.Tag, func(i int) db.Values {
//		return db.Values{"pinned": i == 0}
//	})
//
// It panics when the relationship isn't belongs_to_many.
func (f *Factory[M]) HasWith[R any](relation string, count int, children *Factory[R], values func(i int) db.Values) *Factory[M] {
	_ = model.Relate(new(M), relation, new(R))
	_ = model.AttachWith(context.Background(), new(M), relation, map[any]db.Values{})

	return f.has(relation, count, children, values)
}

func (f *Factory[M]) has[R any](relation string, count int, children *Factory[R], values func(i int) db.Values) *Factory[M] {
	g := f.clone()
	g.children = append(g.children, child[M]{
		loads: append([]string{relation}, prefixed(relation, children.loads())...),
		create: func(ctx context.Context, fake *Faker, recycled pool, m *M) error {
			recycled = recycled.with(children.recycled)
			relate := func(r *R) error { return model.Relate(m, relation, r) }
			for i := range count {
				r, err := children.build(ctx, fake, recycled, i, nil, relate, creating)
				if err != nil {
					return err
				}
				if values == nil {
					err = model.CreateRelated(ctx, m, relation, &r)
				} else {
					err = createAttached(ctx, m, relation, &r, values(i))
				}
				if err != nil {
					return err
				}
				if err := children.finish(ctx, fake, recycled, &r); err != nil {
					return err
				}
			}

			return nil
		},
	})

	return g
}

// createAttached creates r and links it to m through m's belongs_to_many
// relationship, with values in its join row.
func createAttached[M, R any](ctx context.Context, m *M, relation string, r *R, values db.Values) error {
	if err := model.Create(ctx, r); err != nil {
		return err
	}
	key := reflect.ValueOf(r).Elem().FieldByName("ID").Interface()

	return model.AttachWith(ctx, m, relation, map[any]db.Values{key: values})
}

// Attach returns a factory that links each model to the models that exist
// with these keys, through its belongs_to_many relationship, as
// model.Attach does:
//
//	posts, err := factories.Post.Attach("tags", go.ID, laravel.ID).CreateMany(ctx, 5)
func (f *Factory[M]) Attach[K any](relation string, keys ...K) *Factory[M] {
	return f.child(relation, func(ctx context.Context, m *M) error {
		return model.Attach(ctx, m, relation, keys...)
	})
}

// AttachWith returns a factory that links each model to the models that
// exist with these keys, as [Factory.Attach] does, and sets the other
// columns of each join row from its values, as model.AttachWith does.
func (f *Factory[M]) AttachWith[K comparable](relation string, links map[K]db.Values) *Factory[M] {
	return f.child(relation, func(ctx context.Context, m *M) error {
		return model.AttachWith(ctx, m, relation, links)
	})
}

func (f *Factory[M]) child(relation string, create func(ctx context.Context, m *M) error) *Factory[M] {
	g := f.clone()
	g.children = append(g.children, child[M]{
		loads: []string{relation},
		create: func(ctx context.Context, _ *Faker, _ pool, m *M) error {
			return create(ctx, m)
		},
	})

	return g
}

// Recycle returns a factory that gives each parent that a For would create,
// in this factory and every factory it creates parents and children with,
// one of these models of the parent's type, picked at random. Each is a
// model that exists, a pointer to one, or a slice of them:
//
//	comments, err := factories.Comment.Recycle(user).CreateMany(ctx, 3)
//
// Each comment, and the post each comment belongs to, then belongs to
// user, instead of a new user each.
func (f *Factory[M]) Recycle(models ...any) *Factory[M] {
	g := f.clone()
	for _, m := range models {
		v := reflect.ValueOf(m)
		if v.Kind() != reflect.Slice {
			g.recycled = append(g.recycled, modelValue(m, "Recycle"))
			continue
		}
		for i := range v.Len() {
			g.recycled = append(g.recycled, modelValue(v.Index(i).Interface(), "Recycle"))
		}
	}

	return g
}

// AfterMaking returns a factory that calls callback with each model it
// builds, after its states and parents, before Create inserts it. Make
// calls it too.
func (f *Factory[M]) AfterMaking(callback func(m *M)) *Factory[M] {
	g := f.clone()
	g.making = append(g.making, callback)

	return g
}

// AfterCreating returns a factory that calls callback with each model it
// creates, in the create's transaction, once the model's children are
// created, such as to link a role that other users share. The model holds
// the relationships the factory wrote. An error from callback rolls the
// create back.
func (f *Factory[M]) AfterCreating(callback func(ctx context.Context, m *M) error) *Factory[M] {
	g := f.clone()
	g.after = append(g.after, callback)

	return g
}

// Make returns a model that the factory builds, with each of states
// applied after the factory's own, without inserting it. It creates no
// parents or children, but a For with a model that exists sets its foreign
// key. Its values come from ctx's [Faker].
func (f *Factory[M]) Make(ctx context.Context, states ...func(m *M)) M {
	m, _ := f.build(ctx, FakerOf(ctx), f.recycled, 0, states, nil, making)

	return m
}

// Create inserts a model that the factory builds, with each of states
// applied after the factory's own, and the parents and children it names,
// in one transaction. It returns the model with its ID, timestamps,
// database defaults, and the relationships it wrote.
func (f *Factory[M]) Create(ctx context.Context, states ...func(m *M)) (M, error) {
	models, err := f.CreateMany(ctx, 1, states...)
	if err != nil {
		var zero M

		return zero, err
	}

	return models[0], nil
}

// CreateMany inserts count models, each built as [Factory.Create] builds
// one, in one transaction. When an insert fails, none of them stay.
func (f *Factory[M]) CreateMany(ctx context.Context, count int, states ...func(m *M)) ([]M, error) {
	fake := FakerOf(ctx)
	models := make([]M, count)
	err := db.Transaction(ctx, func(ctx context.Context) error {
		for i := range models {
			m, err := f.build(ctx, fake, f.recycled, i, states, nil, creating)
			if err != nil {
				return err
			}
			if err := model.Create(ctx, &m); err != nil {
				return err
			}
			if err := f.finish(ctx, fake, f.recycled, &m); err != nil {
				return err
			}
			models[i] = m
		}
		if len(f.children) > 0 {
			return model.LoadMany(ctx, models, f.loads()...)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return models, nil
}

// InsertMany inserts count models that the factory builds, with
// model.InsertMany, for seeding thousands of rows fast. It returns nothing,
// runs no hooks, dispatches no events, and calls no AfterCreating
// callbacks.
//
// It can't create related models, so each parent comes from a For with a
// model, from [Factory.Recycle], or from a state that sets the foreign key.
// A For that would create a parent, or a Has or Attach, is an error, and
// nothing is written.
func (f *Factory[M]) InsertMany(ctx context.Context, count int, states ...func(m *M)) error {
	fake := FakerOf(ctx)
	if len(f.children) > 0 {
		return fmt.Errorf("factory: InsertMany doesn't create related models, but the %s factory has a Has or Attach: use CreateMany", reflect.TypeFor[M]())
	}
	models := make([]M, count)
	for i := range models {
		m, err := f.build(ctx, fake, f.recycled, i, states, nil, inserting)
		if err != nil {
			return err
		}
		models[i] = m
	}

	return model.InsertMany(ctx, models)
}

// A mode is what a build is for.
type mode int

const (
	// making builds a model without a database, so it skips the parents
	// that a For would create.
	making mode = iota
	creating
	// inserting can't create parents, so a For that would is an error.
	inserting
)

// build returns the model the factory builds as the ith of a call: the
// definition's, with the factory's states, its sequences, then states,
// then before, such as setting the foreign key of a Has, then the parents
// whose foreign keys aren't set yet, then the AfterMaking callbacks.
func (f *Factory[M]) build(ctx context.Context, fake *Faker, recycled pool, i int, states []func(m *M), before func(m *M) error, how mode) (M, error) {
	m := f.definition(fake)
	for _, state := range f.states {
		state(fake, &m)
	}
	for _, state := range f.sequences {
		state(fake, &m, i)
	}
	for _, state := range states {
		state(&m)
	}
	if before != nil {
		if err := before(&m); err != nil {
			return m, err
		}
	}

	for _, p := range f.parents {
		if model.Associated(&m, p.relation) {
			continue
		}
		parent, err := p.resolve(ctx, fake, recycled, how)
		if err != nil {
			return m, err
		}
		if parent != nil {
			model.Associate(&m, p.relation, parent)
		}
	}
	for _, callback := range f.making {
		callback(&m)
	}

	return m, nil
}

// resolve returns the parent to associate: the model, a recycled one, or
// one that the parent's factory creates. It returns nil when making skips
// the parent.
func (p parent) resolve(ctx context.Context, fake *Faker, recycled pool, how mode) (any, error) {
	if p.factory == nil {
		return p.model.Interface(), nil
	}
	if m, ok := recycled.pick(p.factory.modelType(), fake); ok {
		return m, nil
	}

	switch how {
	case making:
		return nil, nil
	case inserting:
		return nil, fmt.Errorf("factory: InsertMany can't create a %s for the %s relationship: pass For a model that exists, or Recycle one", p.factory.modelType(), p.relation)
	}

	return p.factory.createAny(ctx, fake, recycled)
}

// finish creates the model's children and calls its AfterCreating
// callbacks, which see the relationships the children wrote.
func (f *Factory[M]) finish(ctx context.Context, fake *Faker, recycled pool, m *M) error {
	for _, child := range f.children {
		if err := child.create(ctx, fake, recycled, m); err != nil {
			return err
		}
	}
	if len(f.after) == 0 {
		return nil
	}
	if len(f.children) > 0 {
		if err := model.Load(ctx, m, f.loads()...); err != nil {
			return err
		}
	}
	for _, callback := range f.after {
		if err := callback(ctx, m); err != nil {
			return err
		}
	}

	return nil
}

func (f *Factory[M]) modelType() reflect.Type {
	return reflect.TypeFor[M]()
}

// createAny creates a model as the parent of another factory's model, with
// that factory's recycled models.
func (f *Factory[M]) createAny(ctx context.Context, fake *Faker, recycled pool) (any, error) {
	recycled = recycled.with(f.recycled)
	m, err := f.build(ctx, fake, recycled, 0, nil, nil, creating)
	if err != nil {
		return nil, err
	}
	if err := model.Create(ctx, &m); err != nil {
		return nil, err
	}
	if err := f.finish(ctx, fake, recycled, &m); err != nil {
		return nil, err
	}

	return m, nil
}

// loads returns the relationship paths that the factory writes: its
// parents' and its children's, and theirs in turn.
func (f *Factory[M]) loads() []string {
	var loads []string
	for _, p := range f.parents {
		loads = append(loads, p.relation)
	}
	for _, child := range f.children {
		for _, load := range child.loads {
			if !slices.Contains(loads, load) {
				loads = append(loads, load)
			}
		}
	}

	return loads
}

func prefixed(relation string, loads []string) []string {
	paths := make([]string, len(loads))
	for i, load := range loads {
		paths[i] = relation + "." + load
	}

	return paths
}

func (f *Factory[M]) clone() *Factory[M] {
	return &Factory[M]{
		definition: f.definition,
		states:     slices.Clone(f.states),
		sequences:  slices.Clone(f.sequences),
		parents:    slices.Clone(f.parents),
		children:   slices.Clone(f.children),
		making:     slices.Clone(f.making),
		after:      slices.Clone(f.after),
		recycled:   slices.Clone(f.recycled),
	}
}

// A pool is the models to recycle that one create shares with the
// factories it creates parents and children with.
type pool []reflect.Value

func (p pool) with(more pool) pool {
	if len(more) == 0 {
		return p
	}

	return slices.Concat(p, more)
}

// pick returns one of the models of type t, at random.
func (p pool) pick(t reflect.Type, fake *Faker) (any, bool) {
	var models []reflect.Value
	for _, v := range p {
		if v.Type() == t {
			models = append(models, v)
		}
	}
	if len(models) == 0 {
		return nil, false
	}

	return models[fake.Number(0, len(models)-1)].Interface(), true
}

// modelValue returns the model that m holds, or that it points to. It
// panics when m isn't a struct, or its ID is zero, since a model that
// doesn't exist yet can't be a parent.
func modelValue(m any, method string) reflect.Value {
	v := reflect.ValueOf(m)
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		panic(fmt.Sprintf("factory: %s takes a model or a factory, but was given a %T", method, m))
	}
	if id := v.FieldByName("ID"); id.IsValid() && id.IsZero() {
		panic(fmt.Sprintf("factory: %s takes a %s that exists, but its ID is zero: create it first", method, v.Type()))
	}

	return v
}
