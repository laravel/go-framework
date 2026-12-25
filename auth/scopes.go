package auth

import (
	"context"
	"slices"

	"go.laravel.com/internal/authguard"
	"go.laravel.com/web"
)

// CurrentToken returns a copy of the token that authenticated the request.
// It returns nil for sessions, custom guards, test identities, and guests.
func CurrentToken(ctx context.Context) *PersonalAccessToken {
	g, ok := find(ctx)
	if !ok {
		return nil
	}
	t, _ := g.credential()
	if t == nil {
		return nil
	}
	copy := *t
	copy.Scopes = slices.Clone(t.Scopes)
	if t.LastUsedAt != nil {
		copy.LastUsedAt = new(*t.LastUsedAt)
	}
	if t.ExpiresAt != nil {
		copy.ExpiresAt = new(*t.ExpiresAt)
	}
	return &copy
}

// TokenCan reports whether the current user has the given token scope.
// Guests have no scopes. Sessions and custom guards grant every scope.
func TokenCan(ctx context.Context, name string) bool {
	g, ok := find(ctx)
	return ok && g.userID() != "" && grants(g, name)
}

// TokenCanFor checks the caller's token when user is the caller. A policy
// evaluating another user doesn't inherit the caller's restrictions.
func TokenCanFor[U Authenticatable](ctx context.Context, user *U, name string) bool {
	if user == nil {
		return false
	}
	g, ok := authguard.Find(ctx).(*guard[U])
	return !ok || g.userID() != (*user).AuthIdentifier() || grants(g, name)
}

func grants(g current, name string) bool {
	token, scopes := g.credential()
	if token != nil {
		return token.Can(name)
	}

	return scopes == nil || hasScope(scopes, name)
}

func hasScope(scopes []string, name string) bool {
	return slices.Contains(scopes, "*") || slices.Contains(scopes, name)
}

func (g *guard[U]) credential() (*PersonalAccessToken, []string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.accessToken, g.testScopes
}

func (g *guard[U]) WithScopes(names []string) authguard.Guard {
	return &guard[U]{user: g.currentUser(), acting: true, testScopes: names}
}

// RequireScopes returns middleware that requires authentication and every listed scope.
func RequireScopes(names ...string) web.Middleware {
	return requireScopes{names: slices.Clone(names)}
}

// RequireAnyScope returns middleware that requires authentication and at least one listed scope.
func RequireAnyScope(names ...string) web.Middleware {
	return requireScopes{names: slices.Clone(names), any: true}
}

type requireScopes struct {
	names []string
	any   bool
}

func (m requireScopes) Handle(r *web.Request, next web.Next) *web.Response {
	if err := Authenticated(r); err != nil {
		return web.Fail(err)
	}
	if !m.allows(currentOf(r)) {
		return web.Fail(Deny("Invalid scope provided."))
	}
	return next(r)
}

func (m requireScopes) allows(g current) bool {
	if m.any {
		return slices.ContainsFunc(m.names, func(name string) bool { return grants(g, name) })
	}
	for _, name := range m.names {
		if !grants(g, name) {
			return false
		}
	}
	return true
}
