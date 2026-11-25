// Package authguard carries a request's authentication from package auth,
// which logs users in, to Request.User in package web, which returns the
// logged-in user. It also checks the routes that auth's emails link to.
package authguard

import "context"

// Guard is a request's authentication for users of one type, U.
type Guard interface {
	// User returns a copy of the logged-in user as a *U, or a nil *U for a
	// guest.
	User() any
	// UserID returns the logged-in user's ID as text, or "" for a guest.
	UserID() string
}

type key struct{}

// With returns ctx carrying g, in place of any guard ctx carries.
func With(ctx context.Context, g Guard) context.Context {
	return context.WithValue(ctx, key{}, g)
}

// Without returns ctx without a guard, for work that doesn't run as the
// logged-in user, such as a queued job.
func Without(ctx context.Context) context.Context {
	return With(ctx, nil)
}

// Find returns the guard ctx carries, or nil.
func Find(ctx context.Context) Guard {
	g, _ := ctx.Value(key{}).(Guard)

	return g
}
