package feature

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"

	"go.laravel.com/internal/scope"
)

// Features is an application's features: the store that keeps their
// values, the flags it defines, and its fakes. laravel.New builds it from
// the application's options.
//
// The context of each request, job attempt, command run, and test carries
// a [Features.Fresh] copy, which remembers every value it reads or
// decides, so each check of a feature for one scope sees the same value and
// reads the store once. The package's functions, such as [Active] and
// [For], check the features of the context they're given. Its methods are
// safe for concurrent use.
type Features struct {
	shared *shared
	memo   *memo
}

// shared is what every Features of one application shares.
type shared struct {
	store Store
	flags map[string]Definition
	// defined holds the flags in name order.
	defined []Definition

	mu    sync.Mutex
	fakes map[string]any
}

// New returns features that keep their values in store, for the flags the
// application defines. It fails when two flags share a name, or a flag has
// none. laravel.New builds the application's features from its options.
func New(store Store, flags ...Definition) (*Features, error) {
	s := &shared{store: store, flags: map[string]Definition{}, fakes: map[string]any{}}
	var errs []error
	for _, flag := range flags {
		name := flag.Name()
		switch _, taken := s.flags[name]; {
		case name == "":
			errs = append(errs, errors.New("feature: a feature needs a name"))
		case taken:
			errs = append(errs, fmt.Errorf("feature: two features are named %s: give one of them another name", name))
		default:
			s.flags[name] = flag
			s.defined = append(s.defined, flag)
		}
	}
	slices.SortFunc(s.defined, func(a, b Definition) int { return cmp.Compare(a.Name(), b.Name()) })

	return &Features{shared: s, memo: &memo{}}, errors.Join(errs...)
}

// Fresh returns features that share f's store, flags, and fakes, and
// remember values of their own. The framework gives each request, job
// attempt, command, and test context fresh features.
func (f *Features) Fresh() *Features {
	return &Features{shared: f.shared, memo: &memo{}}
}

// Store returns the store the features keep their values in.
func (f *Features) Store() Store {
	return f.shared.store
}

// application is what package feature reads from the application that a
// context carries.
type application interface {
	Features() *Features
}

// from returns the features of ctx's unit of work. function names the
// exported function that needed them, for the panic.
func from(ctx context.Context, function string) *Features {
	return scope.Get[application](ctx, function).Features()
}

// Defined returns every feature the application defines, in name order.
func Defined(ctx context.Context) []Definition {
	return slices.Clone(from(ctx, "feature.Defined").shared.defined)
}

// Find returns the feature named name, and reports false when the
// application defines none, for code that receives a feature's name as
// text, such as an admin page.
func Find(ctx context.Context, name string) (Definition, bool) {
	flag, ok := from(ctx, "feature.Find").shared.flags[name]

	return flag, ok
}

// own panics when the application doesn't list the flag, since listing it
// is part of the program.
func own(f *Features, flag Definition) {
	if f.shared.flags[flag.Name()] != flag {
		panic(fmt.Sprintf("feature: %s isn't one of the application's features: add it to laravel.Options.Features, or to Registrar.Features in the package that defines it", flag.Name()))
	}
}

// For returns the features of one scope, such as a user. A nil pointer is a
// guest:
//
//	if active, err := feature.For(user).Active(r, features.NewAPI); err != nil {
//		return web.Fail(err)
//	} else if active {
//		// ...
//	}
func For[S Scope](scope S) Scoped[S] {
	return Scoped[S]{scope: scope}
}

// Active reports whether the application-wide feature is active.
func Active[V any](ctx context.Context, flag *Flag[Global, V]) (bool, error) {
	return active(flag.value(ctx, owned(ctx, "feature.Active", flag), Global{}))
}

// Value returns the application-wide feature's value.
func Value[V any](ctx context.Context, flag *Flag[Global, V]) (V, error) {
	return flag.value(ctx, owned(ctx, "feature.Value", flag), Global{})
}

// Activate stores true for the application-wide feature.
func Activate(ctx context.Context, flag *Flag[Global, bool]) error {
	return flag.write(ctx, owned(ctx, "feature.Activate", flag), Global{}, true)
}

// ActivateWith stores the value for the application-wide feature.
func ActivateWith[V any](ctx context.Context, flag *Flag[Global, V], value V) error {
	return activateWith(ctx, owned(ctx, "feature.ActivateWith", flag), Global{}, flag, value)
}

// Deactivate stores the inactive value for the application-wide feature.
func Deactivate[V any](ctx context.Context, flag *Flag[Global, V]) error {
	var zero V

	return flag.write(ctx, owned(ctx, "feature.Deactivate", flag), Global{}, zero)
}

// Forget deletes the application-wide feature's stored value, so the next
// check decides it again.
func Forget[V any](ctx context.Context, flag *Flag[Global, V]) error {
	return flag.forget(ctx, owned(ctx, "feature.Forget", flag), Global{})
}

// All returns the value of every application-wide feature, by name.
func All(ctx context.Context) (map[string]any, error) {
	return all(ctx, from(ctx, "feature.All"), Global{})
}

// Load reads the feature's values for many scopes with one store read, and
// decides the missing ones, so later checks for those scopes don't read the
// store. Scopes that ctx's features have already checked keep their
// values:
//
//	if err := feature.Load(r, features.BillingV2, teams...); err != nil {
//		return web.Fail(err)
//	}
func Load[S Scope, V any](ctx context.Context, flag *Flag[S, V], scopes ...S) error {
	f := owned(ctx, "feature.Load", flag)
	keys := map[string]S{}
	for _, scope := range scopes {
		if isGuest(scope) {
			continue
		}
		key := scope.FeatureScope()
		if _, ok := f.memo.get(flag.name, key); !ok {
			keys[key] = scope
		}
	}
	if len(keys) == 0 {
		return nil
	}

	names := make([]string, 0, len(keys))
	for key := range keys {
		names = append(names, key)
	}
	slices.Sort(names)
	stored, err := f.shared.store.Get(ctx, []string{flag.name}, names)
	if err != nil {
		return err
	}
	for _, key := range names {
		raw, found := stored[Pair{Feature: flag.name, Scope: key}]
		if _, err := flag.settle(ctx, f, keys[key], key, raw, found); err != nil {
			return err
		}
	}

	return nil
}

// ForEveryone returns changes to a feature's stored values for every scope
// at once.
func ForEveryone() Everyone {
	return Everyone{}
}

// Fake makes every check of the feature return value, for every scope, for
// the rest of the application's life, without reading or writing the
// store. It's meant for tests, where each test builds an application of its
// own:
//
//	feature.Fake(client.Context(), features.NewAPI, true)
func Fake[S Scope, V any](ctx context.Context, flag *Flag[S, V], value V) {
	owned(ctx, "feature.Fake", flag).shared.setFake(flag.name, &fake[S, V]{value: value})
}

// FakeUsing makes every check of the feature return what using returns
// for the scope, so a test gives scopes different values. It runs on every
// check, and nothing is stored. Like the feature's function, it doesn't run
// for a guest unless the feature is for guests:
//
//	feature.FakeUsing(client.Context(), features.NewAPI, func(user *models.User) bool {
//		return user.ID == 1
//	})
func FakeUsing[S Scope, V any](ctx context.Context, flag *Flag[S, V], using func(scope S) V) {
	owned(ctx, "feature.FakeUsing", flag).shared.setFake(flag.name, &fake[S, V]{using: using})
}

// owned returns the features of ctx's unit of work, after checking that
// the application lists the flag. function names the exported function
// that needed them, for the panic.
func owned[S Scope, V any](ctx context.Context, function string, flag *Flag[S, V]) *Features {
	f := from(ctx, function)
	own(f, flag)

	return f
}

type fake[S Scope, V any] struct {
	value V
	using func(scope S) V
}

func (s *shared) setFake(name string, fake any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fakes[name] = fake
}

func (s *shared) fake(name string) any {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.fakes[name]
}

// Scoped is the features of one scope, from [For]. Each method takes a
// feature of the scope's type, which the compiler checks, or a
// [Definition], whose scope type the method checks when it runs.
type Scoped[S Scope] struct {
	scope S
}

// Active reports whether the feature is active for the scope: true, or a
// rich value other than the zero value.
func (s Scoped[S]) Active[V any](ctx context.Context, flag *Flag[S, V]) (bool, error) {
	return active(flag.value(ctx, owned(ctx, "feature.Scoped.Active", flag), s.scope))
}

// active reports whether a feature's value is active.
func active[V any](value V, err error) (bool, error) {
	return err == nil && !isZero(value), err
}

// Value returns the feature's value for the scope:
//
//	color, err := feature.For(user).Value(r, features.PurchaseButton)
func (s Scoped[S]) Value[V any](ctx context.Context, flag *Flag[S, V]) (V, error) {
	return flag.value(ctx, owned(ctx, "feature.Scoped.Value", flag), s.scope)
}

// Activate stores true for the scope.
func (s Scoped[S]) Activate(ctx context.Context, flag *Flag[S, bool]) error {
	return flag.write(ctx, owned(ctx, "feature.Scoped.Activate", flag), s.scope, true)
}

// ActivateWith stores the rich value for the scope. The zero value is
// inactive, so store it with [Scoped.Deactivate] instead.
func (s Scoped[S]) ActivateWith[V any](ctx context.Context, flag *Flag[S, V], value V) error {
	return activateWith(ctx, owned(ctx, "feature.Scoped.ActivateWith", flag), s.scope, flag, value)
}

func activateWith[S Scope, V any](ctx context.Context, f *Features, scope S, flag *Flag[S, V], value V) error {
	if err := activating(flag.name, value); err != nil {
		return err
	}

	return flag.write(ctx, f, scope, value)
}

// activating fails for the zero value, which is inactive, so activating
// with it would deactivate the feature.
func activating[V any](name string, value V) error {
	if isZero(value) {
		return fmt.Errorf("feature: %s can't activate with the zero value, which is inactive: call Deactivate", name)
	}

	return nil
}

// Deactivate stores the inactive value for the scope: false, or the zero
// value.
func (s Scoped[S]) Deactivate[V any](ctx context.Context, flag *Flag[S, V]) error {
	var zero V

	return flag.write(ctx, owned(ctx, "feature.Scoped.Deactivate", flag), s.scope, zero)
}

// Forget deletes the scope's stored value, so the next check decides it
// again.
func (s Scoped[S]) Forget[V any](ctx context.Context, flag *Flag[S, V]) error {
	return flag.forget(ctx, owned(ctx, "feature.Scoped.Forget", flag), s.scope)
}

// All returns the value of every feature of the scope's type, by name,
// reading the stored values with one store read. An inactive value is
// false, so the map encodes as JSON that pages may read, as in
// {"new_api": true, "purchase-button": "seafoam-green"}.
func (s Scoped[S]) All(ctx context.Context) (map[string]any, error) {
	return all(ctx, from(ctx, "feature.Scoped.All"), s.scope)
}

func all[S Scope](ctx context.Context, f *Features, scope S) (map[string]any, error) {
	values := map[string]any{}
	type missing struct {
		flag Definition
		key  string
	}
	var wanted []missing
	var names, keys []string
	for _, flag := range f.shared.defined {
		if flag.scope() != reflect.TypeFor[S]() {
			continue
		}
		value, key, decided := flag.lookupAny(ctx, f, scope)
		if decided {
			values[flag.Name()] = shown(value)
			continue
		}
		wanted = append(wanted, missing{flag, key})
		names = append(names, flag.Name())
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	if len(wanted) == 0 {
		return values, nil
	}

	stored, err := f.shared.store.Get(ctx, names, keys)
	if err != nil {
		return nil, err
	}
	for _, m := range wanted {
		raw, found := stored[Pair{Feature: m.flag.Name(), Scope: m.key}]
		value, err := m.flag.settleAny(ctx, f, scope, m.key, raw, found)
		if err != nil {
			return nil, err
		}
		values[m.flag.Name()] = shown(value)
	}

	return values, nil
}

// shown is how [Scoped.All] lists a value: false when it's inactive.
func shown(value any) any {
	if value == nil || reflect.ValueOf(value).IsZero() {
		return false
	}

	return value
}

// ValueOf returns the value of a feature found by name, as [Scoped.Value]
// does. It fails when the feature is for another scope type.
func (s Scoped[S]) ValueOf(ctx context.Context, flag Definition) (any, error) {
	f := from(ctx, "feature.Scoped.ValueOf")
	if err := fits[S](f, flag); err != nil {
		return nil, err
	}
	value, err := flag.valueAny(ctx, f, s.scope)

	return shown(value), err
}

// Set stores a value of a feature found by name, such as one an admin page
// sends as JSON. The value must fit the feature's type: a bool, or what the
// rich value encodes as. False, nil, and the zero value deactivate the
// feature. A value that doesn't fit is a [*ValueError], and nothing is
// stored. It fails when the feature is for another scope type.
func (s Scoped[S]) Set(ctx context.Context, flag Definition, value any) error {
	f := from(ctx, "feature.Scoped.Set")
	if err := fits[S](f, flag); err != nil {
		return err
	}
	if value == false {
		value = nil
	}

	return flag.setAny(ctx, f, s.scope, value)
}

func fits[S Scope](f *Features, flag Definition) error {
	own(f, flag)
	if want := flag.scope(); want != reflect.TypeFor[S]() {
		return fmt.Errorf("feature: %s is checked for %s, not %s", flag.Name(), want, reflect.TypeFor[S]())
	}

	return nil
}

// Everyone changes a feature's stored values for every scope at once, from
// [ForEveryone]. Scopes without a stored value still decide the feature on
// their next check, so change the feature's function too when a rollout is
// final.
type Everyone struct{}

// Activate stores true over every stored value of the feature.
func (Everyone) Activate[S Scope](ctx context.Context, flag *Flag[S, bool]) error {
	return updateAll(ctx, owned(ctx, "feature.Everyone.Activate", flag), flag.name, true)
}

// ActivateWith stores the rich value over every stored value of the
// feature.
func (Everyone) ActivateWith[S Scope, V any](ctx context.Context, flag *Flag[S, V], value V) error {
	f := owned(ctx, "feature.Everyone.ActivateWith", flag)
	if err := activating(flag.name, value); err != nil {
		return err
	}

	return updateAll(ctx, f, flag.name, value)
}

// Deactivate stores the inactive value over every stored value of the
// feature.
func (Everyone) Deactivate[S Scope, V any](ctx context.Context, flag *Flag[S, V]) error {
	var zero V

	return updateAll(ctx, owned(ctx, "feature.Everyone.Deactivate", flag), flag.name, zero)
}

// Forget deletes every stored value of the feature, so every scope decides
// it again on its next check.
func (Everyone) Forget[S Scope, V any](ctx context.Context, flag *Flag[S, V]) error {
	f := owned(ctx, "feature.Everyone.Forget", flag)
	if err := f.shared.store.Purge(ctx, flag.name); err != nil {
		return err
	}
	f.memo.forgetFeature(flag.name)

	return nil
}

func updateAll[V any](ctx context.Context, f *Features, name string, value V) error {
	encoded, err := encode(name, value)
	if err != nil {
		return err
	}
	if err := f.shared.store.UpdateAll(ctx, name, encoded); err != nil {
		return err
	}
	f.memo.forgetFeature(name)

	return nil
}

// memo holds the values one Features read or decided.
type memo struct {
	mu     sync.Mutex
	values map[Pair]any
}

func (m *memo) get(feature, scope string) (any, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	value, ok := m.values[Pair{feature, scope}]

	return value, ok
}

// publish keeps the value unless the memo has one already, and returns the
// one it keeps, so checks that race agree.
func (m *memo) publish(feature, scope string, value any) any {
	m.mu.Lock()
	defer m.mu.Unlock()
	if earlier, ok := m.values[Pair{feature, scope}]; ok {
		return earlier
	}
	if m.values == nil {
		m.values = map[Pair]any{}
	}
	m.values[Pair{feature, scope}] = value

	return value
}

func (m *memo) put(feature, scope string, value any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.values == nil {
		m.values = map[Pair]any{}
	}
	m.values[Pair{feature, scope}] = value
}

func (m *memo) forget(feature, scope string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values, Pair{feature, scope})
}

func (m *memo) forgetFeature(feature string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for pair := range m.values {
		if pair.Feature == feature {
			delete(m.values, pair)
		}
	}
}
