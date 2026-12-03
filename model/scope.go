package model

import (
	"fmt"
	"reflect"
	"slices"
	"sync"

	"go.laravel.com/db"
)

// Scope is a global scope: a constraint that every query of a model carries,
// such as a model that only ever reads its active rows. Apply receives the
// query and an empty model, and returns the query with the scope's clauses:
//
//	type ActiveScope struct{}
//
//	func (ActiveScope) Apply(query *model.Builder[User], _ *User) *model.Builder[User] {
//		return query.Where("active", "=", true)
//	}
//
// A scope type with a type parameter serves every model it's given to:
//
//	type ActiveScope[T any] struct{}
//
//	func (ActiveScope[T]) Apply(query *model.Builder[T], _ *T) *model.Builder[T] {
//		return query.Where("active", "=", true)
//	}
//
// Give a model its scopes with a ScopedBy method, or with [AddGlobalScope]
// in its Booted method:
//
//	func (User) ScopedBy() []model.Scope[User] {
//		return []model.Scope[User]{ActiveScope[User]{}}
//	}
//
//	func (User) Booted() {
//		model.AddGlobalScopeAs("ancient", model.ScopeFunc[User](func(query *model.Builder[User]) *model.Builder[User] {
//			return query.Where("created_at", "<", time.Now().AddDate(-2000, 0, 0))
//		}))
//	}
//
// Every [Builder] of the model applies its scopes when it runs: reads,
// counts and other aggregates, pagination, and [Builder.Update] and
// [Builder.Delete]. So do the queries that read the model through a
// relationship, such as [Builder.With], [Builder.Has], and
// [Builder.WithCount]. The conditions a scope adds are wrapped in
// parentheses, so an OrWhere inside one cannot widen the rest of the query.
//
// [Builder.WithoutGlobalScope], [Builder.WithoutGlobalScopes], and
// [Builder.WithoutGlobalScopesExcept] leave scopes out of one query. Writes
// to a model you already hold ([Update], [Save], [Delete]), [Refresh], and
// [Fresh] find its row by key without the scopes, and so do the [Unique] and
// [Exists] validation rules.
type Scope[T any] interface {
	Apply(query *Builder[T], model *T) *Builder[T]
}

// ScopeFunc is a function that serves as a [Scope], for a scope that needs
// no type of its own.
type ScopeFunc[T any] func(query *Builder[T]) *Builder[T]

// Apply calls f with query.
func (f ScopeFunc[T]) Apply(query *Builder[T], _ *T) *Builder[T] {
	return f(query)
}

// A globalScope is a scope of a model, by the key that names it: a string
// for a scope added by name, the scope's type for one added by its value,
// and a key of its own for a function added without a name.
type globalScope struct {
	key   any
	apply func(q *db.Query) *db.Query
}

// globalScopes holds each model's global scopes in the order they were
// added. Like the schemas, they belong to the model's type, so every
// application in the process shares them.
var globalScopes = struct {
	sync.RWMutex
	of     map[reflect.Type][]globalScope
	booted map[reflect.Type]*sync.Once
}{of: map[reflect.Type][]globalScope{}, booted: map[reflect.Type]*sync.Once{}}

// AddGlobalScope adds scope to every query of model T. Call it in T's Booted
// method, which runs once before the model's first query:
//
//	func (User) Booted() {
//		model.AddGlobalScope(ActiveScope[User]{})
//	}
//
// A scope is known by its type, so adding another scope of the same type
// replaces the first, and [Builder.WithoutGlobalScope] takes a value of the
// type to leave it out. A [ScopeFunc] added here has no name, and only
// [Builder.WithoutGlobalScopes] leaves it out: use [AddGlobalScopeAs] to name
// it.
func AddGlobalScope[T any](scope Scope[T]) {
	if scope == nil {
		panic(fmt.Sprintf("model: AddGlobalScope[%s] was given a nil scope", reflect.TypeFor[T]().Name()))
	}
	var key any = reflect.TypeOf(scope)
	if _, ok := scope.(ScopeFunc[T]); ok {
		key = new(int)
	}
	addGlobalScope(key, scope)
}

// AddGlobalScopeAs adds scope to every query of model T under name, which
// [Builder.WithoutGlobalScope] takes to leave it out:
//
//	model.AddGlobalScopeAs("active", model.ScopeFunc[User](func(query *model.Builder[User]) *model.Builder[User] {
//		return query.Where("active", "=", true)
//	}))
//
// Adding another scope under the same name replaces the first.
func AddGlobalScopeAs[T any](name string, scope Scope[T]) {
	if scope == nil {
		panic(fmt.Sprintf("model: AddGlobalScopeAs[%s] was given a nil scope for %q", reflect.TypeFor[T]().Name(), name))
	}
	addGlobalScope(name, scope)
}

// AddGlobalScopes adds each scope to every query of model T, as
// [AddGlobalScope] does.
func AddGlobalScopes[T any](scopes ...Scope[T]) {
	for _, scope := range scopes {
		AddGlobalScope(scope)
	}
}

func addGlobalScope[T any](key any, scope Scope[T]) {
	t := reflect.TypeFor[T]()
	added := globalScope{key: key, apply: func(q *db.Query) *db.Query {
		s := schemaOf[T]()
		if s.model != t {
			panic(fmt.Sprintf("model: a global scope was added to %s, which holds a %s with its join row: add it to %[2]s", t, s.model.Name()))
		}
		b := scope.Apply(&Builder[T]{schema: s, query: q}, new(T))
		if b == nil {
			panic(fmt.Sprintf("model: %s's global scope %T returned a nil query from Apply: return the query it was given, with its clauses", t.Name(), scope))
		}

		return b.query
	}}

	globalScopes.Lock()
	defer globalScopes.Unlock()
	scopes := globalScopes.of[t]
	if i := slices.IndexFunc(scopes, func(g globalScope) bool { return g.key == key }); i >= 0 {
		scopes = slices.Clone(scopes)
		scopes[i] = added
	} else {
		scopes = append(scopes[:len(scopes):len(scopes)], added)
	}
	globalScopes.of[t] = scopes
}

// HasGlobalScope reports whether model T has the global scope that scope
// names: a name given to [AddGlobalScopeAs], or a value of a scope's type.
func HasGlobalScope[T any](scope any) bool {
	key := scopeKey(scope)

	return slices.ContainsFunc(globalScopesOf(reflect.TypeFor[T]()), func(g globalScope) bool { return g.key == key })
}

// scopeKey returns the key of the global scope that scope names: the name
// itself, or the type of a scope's value.
func scopeKey(scope any) any {
	switch scope := scope.(type) {
	case string:
		return scope
	case reflect.Type:
		return scope
	default:
		return reflect.TypeOf(scope)
	}
}

// globalScopesOf returns the global scopes of the model type t, once its
// ScopedBy and Booted methods have added theirs.
func globalScopesOf(t reflect.Type) []globalScope {
	globalScopes.RLock()
	once := globalScopes.booted[t]
	globalScopes.RUnlock()
	if once == nil {
		globalScopes.Lock()
		if once = globalScopes.booted[t]; once == nil {
			once = new(sync.Once)
			globalScopes.booted[t] = once
		}
		globalScopes.Unlock()
	}
	once.Do(func() { boot(t) })

	globalScopes.RLock()
	defer globalScopes.RUnlock()

	return globalScopes.of[t]
}

// boot adds the scopes that the model type t's ScopedBy method returns, and
// calls its Booted method, as Laravel boots a model class once.
func boot(t reflect.Type) {
	m := reflect.New(t)
	if method := m.MethodByName("ScopedBy"); method.IsValid() {
		mt := method.Type()
		if mt.NumIn() != 0 || mt.NumOut() != 1 || mt.Out(0).Kind() != reflect.Slice {
			panic(fmt.Sprintf("model: %s's ScopedBy method is %s, but global scopes are returned by func (%[1]s) ScopedBy() []model.Scope[%[1]s], so it would never run", t.Name(), mt))
		}
		scopes := method.Call(nil)[0]
		for i := range scopes.Len() {
			scope := scopes.Index(i)
			if scope.Kind() == reflect.Interface {
				scope = scope.Elem()
			}
			if !scope.IsValid() || !adopt(t, scope) {
				panic(fmt.Sprintf("model: %s's ScopedBy returns a scope that isn't a model.Scope[%[1]s]: %v", t.Name(), scopes.Index(i)))
			}
		}
	}

	switch booted := m.Interface().(type) {
	case interface{ Booted() }:
		booted.Booted()
	default:
		if method, ok := reflect.PointerTo(t).MethodByName("Booted"); ok {
			panic(fmt.Sprintf("model: %s's Booted method is %s, but a model is booted by func (%[1]s) Booted(), so it would never run", t.Name(), method.Type))
		}
	}
}

// adopt adds scope, a Scope of a model that only reflection knows, to the
// model type t's global scopes. It reports false when scope isn't a Scope of
// t.
func adopt(t reflect.Type, scope reflect.Value) bool {
	apply := scope.MethodByName("Apply")
	if !apply.IsValid() || apply.Type().NumIn() != 2 || apply.Type().In(0).Kind() != reflect.Pointer {
		return false
	}
	b, ok := reflect.New(apply.Type().In(0).Elem()).Interface().(scopeBuilder)

	return ok && b.adopt(t, scope.Interface())
}

func (b *Builder[T]) adopt(model reflect.Type, scope any) bool {
	s, ok := scope.(Scope[T])
	if !ok || reflect.TypeFor[T]() != model {
		return false
	}
	AddGlobalScope(s)

	return true
}

// unscoped records the global scopes a query leaves out, by their keys.
type unscoped struct {
	// all leaves out every scope but those in except.
	all    bool
	except []any
	// keys are the scopes left out one by one.
	keys []any
}

func (u unscoped) skips(key any) bool {
	if u.all && !slices.Contains(u.except, key) {
		return true
	}

	return slices.Contains(u.keys, key)
}

// globallyScoped returns q, a query of s's rows, with the clauses of the
// model's global scopes that u doesn't leave out. Each scope's conditions
// are in parentheses.
func (s *schema) globallyScoped(q *db.Query, u unscoped) *db.Query {
	for _, scope := range globalScopesOf(s.model) {
		if !u.skips(scope.key) {
			q = q.Scope(scope.apply)
		}
	}

	return q
}

// globallyFiltered returns q with the conditions of the model's global
// scopes that u doesn't leave out, and none of their other clauses.
func (s *schema) globallyFiltered(q *db.Query, u unscoped) *db.Query {
	for _, scope := range globalScopesOf(s.model) {
		if !u.skips(scope.key) {
			q = q.ScopeConditions(scope.apply)
		}
	}

	return q
}

// constrained returns q, a query of s's rows read through a relationship,
// with query's clauses when there are some, and with the model's global
// scopes either way. A constraint applies the scopes itself, since its
// builder may leave some out.
func (s *schema) constrained(q *db.Query, query constraint) (*db.Query, loading) {
	if query != nil {
		return query(q)
	}

	return s.globallyScoped(q, unscoped{}), loading{}
}

// scoped returns the builder's query with the model's global scopes, apart
// from those the builder leaves out. Every method that runs the query reads
// it through scoped.
func (b *Builder[T]) scoped() *db.Query {
	return b.schema.globallyScoped(b.query, b.unscoped)
}

// filtered returns the builder's query with the conditions of the model's
// global scopes, for an update or a delete of the rows it matches, which
// can't have an order.
func (b *Builder[T]) filtered() *db.Query {
	return b.schema.globallyFiltered(b.query, b.unscoped)
}

// WithoutGlobalScope leaves one of the model's global scopes out of the
// query. scope is the name the scope was added under, or a value of the
// scope's type:
//
//	users, err := model.Query[User]().WithoutGlobalScope(ActiveScope[User]{}).Get(ctx)
//
//	users, err = model.Query[User]().WithoutGlobalScope("ancient").Get(ctx)
//
// A scope left out inside [Builder.Scope], [Builder.WhereGroup], or the
// clauses of [Builder.WithQuery] and [Builder.WhereHas] is left out of the
// whole query they build. A scope the model doesn't have is ignored.
func (b *Builder[T]) WithoutGlobalScope(scope any) *Builder[T] {
	c := *b
	c.unscoped.keys = append(b.unscoped.keys[:len(b.unscoped.keys):len(b.unscoped.keys)], scopeKey(scope))

	return &c
}

// WithoutGlobalScopes leaves the given global scopes out of the query, each
// named as [Builder.WithoutGlobalScope] names one, or every global scope
// when called without any:
//
//	users, err := model.Query[User]().WithoutGlobalScopes().Get(ctx)
func (b *Builder[T]) WithoutGlobalScopes(scopes ...any) *Builder[T] {
	c := *b
	if len(scopes) == 0 {
		c.unscoped = unscoped{all: true}

		return &c
	}
	for _, scope := range scopes {
		c = *c.WithoutGlobalScope(scope)
	}

	return &c
}

// WithoutGlobalScopesExcept leaves every global scope out of the query but
// the given ones, each named as [Builder.WithoutGlobalScope] names one.
func (b *Builder[T]) WithoutGlobalScopesExcept(scopes ...any) *Builder[T] {
	c := *b
	c.unscoped = unscoped{all: true, keys: slices.Clone(b.unscoped.keys)}
	for _, scope := range scopes {
		c.unscoped.except = append(c.unscoped.except, scopeKey(scope))
	}

	return &c
}

// RemovedScopes returns the global scopes that the query leaves out one by
// one: the names, and the types of the scopes named by a value. It is empty
// after [Builder.WithoutGlobalScopes] leaves out every scope.
func (b *Builder[T]) RemovedScopes() []any {
	return slices.Clone(b.unscoped.keys)
}
