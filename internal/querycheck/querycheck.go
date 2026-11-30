// Package querycheck carries omitted-default conflict attribution from package
// validation back to web.Request.QueryInto without exposing query-stripping
// plumbing in validation's public API.
package querycheck

import (
	"context"
	"slices"
)

type key struct{}

// Tracker records submitted sibling field paths read through validation.Field.Other
// when a rule fails against a pre-populated default on an omitted field.
type Tracker struct {
	Conflicts map[string][]string
}

// With attaches a new [Tracker] to ctx and returns both.
func With(ctx context.Context) (context.Context, *Tracker) {
	t := &Tracker{}

	return context.WithValue(ctx, key{}, t), t
}

// Record associates field with the submitted sibling paths that contributed to
// an omitted-default validation failure when ctx carries a [Tracker].
func Record(ctx context.Context, field string, others []string) {
	t, ok := ctx.Value(key{}).(*Tracker)
	if !ok || t == nil {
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
