// Package querycheck carries omitted-default conflict attribution from package
// validation back to web.Request.QueryInto without exposing query-stripping
// plumbing in validation's public API.
package querycheck

import (
	"context"
	"slices"
)

type key struct{}

// Tracker records omitted-default conflict attribution, failing cross-field
// dependencies, and evaluated implicit presence rules for web.Request.QueryInto.
type Tracker struct {
	Conflicts map[string][]string
	Deps      map[string][]string
	Implicit  map[string]bool
}

// With attaches a new [Tracker] to ctx and returns both.
func With(ctx context.Context) (context.Context, *Tracker) {
	t := &Tracker{}

	return context.WithValue(ctx, key{}, t), t
}

// From returns the [Tracker] attached to ctx, or nil if none is present.
func From(ctx context.Context) *Tracker {
	t, _ := ctx.Value(key{}).(*Tracker)

	return t
}

// Record associates field with the submitted sibling paths that contributed to
// an omitted-default validation failure when ctx carries a [Tracker].
func Record(ctx context.Context, field string, others []string) {
	t := From(ctx)
	if t == nil {
		return
	}
	if t.Conflicts == nil {
		t.Conflicts = map[string][]string{}
	}
	existing := t.Conflicts[field]
	for _, other := range others {
		if !slices.Contains(existing, other) {
			existing = append(existing, other)
		}
	}
	t.Conflicts[field] = existing
}

// RecordDeps associates a failing field with the sibling paths read through
// validation.Field.Other by the failing rule when ctx carries a [Tracker].
func RecordDeps(ctx context.Context, field string, others []string) {
	t := From(ctx)
	if t == nil || len(others) == 0 {
		return
	}
	if t.Deps == nil {
		t.Deps = map[string][]string{}
	}
	existing := t.Deps[field]
	for _, other := range others {
		if !slices.Contains(existing, other) {
			existing = append(existing, other)
		}
	}
	t.Deps[field] = existing
}

// RecordImplicit records that field had an active implicit rule evaluated.
func RecordImplicit(ctx context.Context, field string) {
	t := From(ctx)
	if t == nil {
		return
	}
	if t.Implicit == nil {
		t.Implicit = map[string]bool{}
	}
	t.Implicit[field] = true
}
