package view

import (
	"context"
	"fmt"
	"reflect"

	"go.laravel.com/internal/authguard"
)

// loggedIn reports whether the request has a logged-in user, without
// naming the user's type.
func loggedIn(ctx context.Context) bool {
	request(ctx)

	return user(ctx) != nil
}

// user returns the logged-in user, a *U, or nil for a guest.
func user(ctx context.Context) any {
	g := authguard.Find(ctx)
	if g == nil {
		return nil
	}
	if u := g.User(); !reflect.ValueOf(u).IsNil() {
		return u
	}

	return nil
}

// can reports whether the logged-in user may do what an auth.Ability or
// auth.GuestAbility decides.
func can(ctx context.Context, ability any) (bool, error) {
	request(ctx)
	a, ok := ability.(interface {
		Allowed(ctx context.Context) (bool, error)
	})
	if !ok {
		return false, fmt.Errorf("view: the ability must be an auth.Ability or an auth.GuestAbility, such as a policy returns, not a %T", ability)
	}

	return a.Allowed(ctx)
}
