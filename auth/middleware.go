package auth

import (
	"net/http"

	"github.com/laravel/go-framework/internal/authguard"
	"github.com/laravel/go-framework/urls"
	"github.com/laravel/go-framework/web"
)

// intendedKey is the session key of the page a guest tried to visit before
// logging in.
const intendedKey = "url.intended"

// Authenticate is the middleware that lets only logged-in users through. A
// guest gets [ErrUnauthenticated]: a 401 when the request expects JSON, and
// otherwise a redirect to the route named login.
//
//	route.Middleware(auth.Authenticate{}).Group(func(route *routing.Router) {
//		route.Get("/dashboard", dashboard.Show)
//	})
type Authenticate struct{}

func (Authenticate) Handle(r *web.Request, next web.Next) *web.Response {
	if err := Authenticated(r); err != nil {
		return web.Fail(err)
	}

	return next(r)
}

// RedirectIfAuthenticated is the middleware for pages that only guests
// need, such as the login page. It sends a logged-in user to the route named
// dashboard, or else home, or else /.
type RedirectIfAuthenticated struct{}

func (RedirectIfAuthenticated) Handle(r *web.Request, next web.Next) *web.Response {
	switch {
	case !Check(r):
		return next(r)
	case urls.Has(r, "dashboard"):
		return web.RedirectRoute("dashboard")
	case urls.Has(r, "home"):
		return web.RedirectRoute("home")
	}

	return web.Redirect(urls.To(r, "/"))
}

// EnsureEmailIsVerified is the middleware that keeps out users who haven't
// verified their email address. A browser goes to the route named
// verification.notice, and the session remembers the page a GET request was
// for. A request that expects JSON, or an application without that route,
// gets a 403. A guest gets [ErrUnauthenticated].
type EnsureEmailIsVerified struct{}

func (EnsureEmailIsVerified) Handle(r *web.Request, next web.Next) *web.Response {
	verified, loggedIn := currentOf(r.Context()).emailVerified()
	switch {
	case !loggedIn:
		return web.Fail(ErrUnauthenticated)
	case verified:
		return next(r)
	case r.ExpectsJSON() || !urls.Has(r, "verification.notice"):
		return web.Fail(&web.Error{Status: http.StatusForbidden, Message: "Your email address is not verified."})
	}
	rememberIntended(r)

	return web.RedirectRoute("verification.notice")
}

// Via returns the middleware that authenticates each request with user, a
// request guard, rather than the session, such as for API clients that send
// a token. user returns the user the request belongs to, or nil, which gets
// [ErrUnauthenticated]:
//
//	route.Middleware(auth.Via(apiTokens)).Get("/me", users.Me)
//
// Request.User, [Can], and the other functions then return the guard's
// user. The route needs no session, so it works on API routes, but
// [Attempt], [Login], [Logout], and [UpdatePassword] fail there. Password
// resets and [VerifyEmail] work there, and find users with the
// application's [Users], as auth.Session does.
func Via[U any](user func(r *web.Request) (*U, error)) web.Middleware {
	return via[U]{user}
}

type via[U any] struct {
	guard func(r *web.Request) (*U, error)
}

func (m via[U]) Handle(r *web.Request, next web.Next) *web.Response {
	user, ok := actingAs[U](r.Context())
	if !ok {
		var err error
		if user, err = m.guard(r); err != nil {
			return web.Fail(err)
		}
		if user == nil {
			return web.Fail(ErrUnauthenticated)
		}
	}

	// On a route with a session, the session's guard holds the user.
	if g, ok := authguard.Find(r.Context()).(*guard[U]); ok && g.session != nil {
		g.set(user)

		return next(r)
	}

	g := &guard[U]{user: user}

	return next(r.WithContext(authguard.With(r.Context(), g)))
}

// RedirectIntended returns a redirect to the page the user tried to visit
// before [Authenticate] sent them to log in, or else to fallback:
//
//	return auth.RedirectIntended("/dashboard")
func RedirectIntended(fallback string) *web.Response {
	return web.Redirect(fallback).Then(func(r *web.Request, res *web.Response) error {
		if !r.HasSession() {
			return nil
		}
		if intended, ok := r.Session().Pull(intendedKey).(string); ok && intended != "" {
			res.Header.Set("Location", intended)
		}

		return nil
	})
}

// rememberIntended stores the page a GET request was for, so
// RedirectIntended can return to it.
func rememberIntended(r *web.Request) {
	if r.Method == http.MethodGet && r.HasSession() {
		r.Session().Put(intendedKey, r.FullURL())
	}
}
