// Package hooks lets the framework's packages reach behavior of other
// packages that applications don't call. The package that owns each
// behavior sets its variable in an init function.
package hooks

import (
	"context"
	"encoding/json/jsontext"
	"reflect"

	"go.laravel.com/db"
)

// DispatchReported dispatches a framework event whose listeners may observe
// an operation but cannot fail it. Package event reports listener errors and
// panics, including those of listeners that run after commit.
var DispatchReported func(ctx context.Context, event any)

// OnlyEvents returns a copy of listener, an event.Listener, that receives
// only the events whose type accepts reports true for, among the events its
// type receives, so a listener for any receives the events of types known
// only by reflection. The dispatcher calls accepts once for each event type
// it dispatches, and HasListeners reports false for the types accepts
// rejects. Package event sets it.
var OnlyEvents func(listener any, accepts func(event reflect.Type) bool) any

// ModelScope returns a function that adds to a query of the model type t the
// clauses of t's method called name, which takes and returns a
// *model.Builder of t, such as SearchIndexed. The function wraps the
// method's conditions in parentheses, as model.Builder.Scope does. It
// returns an error when t has no method called name with that signature.
// Package model sets it.
var ModelScope func(t reflect.Type, name string) (func(q *db.Query) *db.Query, error)

// ModelRows returns the models of type t whose column is one of keys, read
// through t's method called name, which takes and returns a *model.Builder
// of t, such as SearchIndexed, so the method's eager loads apply. It returns
// a []t. Package model sets it.
var ModelRows func(ctx context.Context, t reflect.Type, name, column string, keys []any) (reflect.Value, error)

// IsPromptResponse reports whether t is the type of an AI response, which a
// queued prompt gives to its callbacks' Then methods. Package ai sets it.
var IsPromptResponse func(t reflect.Type) bool

// EncodeCallback encodes callback for a job to store, on the queue of the
// application that ctx carries. Package queue sets it.
var EncodeCallback func(ctx context.Context, callback any) (jsontext.Value, error)

// CallThen calls the Then method of a callback that EncodeCallback encoded
// with response, and logs its error. Package queue sets it.
var CallThen func(ctx context.Context, callback jsontext.Value, response any)

// FactoryMethod identifies the relationships a factory can create.
type FactoryMethod string

const (
	For        FactoryMethod = "For"
	Has        FactoryMethod = "Has"
	HasOne     FactoryMethod = "HasOne"
	HasWith    FactoryMethod = "HasWith"
	AttachTo   FactoryMethod = "AttachTo"
	AttachWith FactoryMethod = "AttachWith"
)

// FactoryRelation returns the relationship name a factory needs to load
// after creating its models. Package model sets it.
var FactoryRelation func(owner, related reflect.Type, method FactoryMethod, name []string) string
