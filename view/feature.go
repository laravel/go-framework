package view

import (
	"context"
	"fmt"

	"go.laravel.com/feature"
	"go.laravel.com/internal/authguard"
	"go.laravel.com/internal/scope"
)

// featureValue evaluates the registered feature named name for the optional
// explicit scope, for feature.Global when the feature is application-wide, or
// for the current authenticated user (or guest) otherwise.
func featureValue(ctx context.Context, name string, scopes ...any) (any, error) {
	if len(scopes) > 1 {
		return nil, fmt.Errorf("view: feature %q takes at most one scope, got %d", name, len(scopes))
	}

	flag, ok := feature.Find(ctx, name)
	if !ok {
		return nil, fmt.Errorf("view: there is no feature named %s", name)
	}

	f := scope.Get[interface{ Features() *feature.Features }](ctx, "feature").Features()
	if len(scopes) == 1 {
		return f.ValueOf(ctx, flag, scopes[0])
	}
	if flag.IsGlobal() {
		return f.ValueOf(ctx, flag, feature.Global{})
	}

	g := authguard.Find(ctx)
	if g == nil {
		return nil, fmt.Errorf("view: feature %q needs a scope or a request with authentication middleware; pass a scope such as {{feature %q .User}}", name, name)
	}

	return f.ValueOf(ctx, flag, g.User())
}
