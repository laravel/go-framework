package auth

import (
	"cmp"
	"net/http"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/internal/authguard"
	"go.laravel.com/internal/scope"
	"go.laravel.com/urls"
	"go.laravel.com/web"
)

// intendedKey is the session key of the page a guest tried to visit before
// logging in.
const intendedKey = "url.intended"

// Authenticate is a middleware that allows only authenticated users to reach
// the handler. Guests fail with [ErrUnauthenticated], returning HTTP 401 for
// JSON requests or redirecting browsers to the route named "login":
//
//	route.Middleware(auth.Authenticate{}).Group(func(route *routing.Router) {
//		route.Get("/dashboard", dashboard.Show)
//	})
type Authenticate struct{}

// Handle rejects unauthenticated requests with [ErrUnauthenticated] and
// forwards authenticated requests to next.
func (Authenticate) Handle(r *web.Request, next web.Next) *web.Response {
	if err := Authenticated(r); err != nil {
		return web.Fail(err)
	}

	return next(r)
}

// RedirectIfAuthenticated is a middleware for guest-only routes such as login
// and registration pages. Signed-in users are redirected to the route named
// "dashboard", then "home", or finally "/".
type RedirectIfAuthenticated struct{}

// Handle forwards guests to next and redirects authenticated users away from
// guest-only routes.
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

// RequireVerifiedEmail is a middleware that blocks users who have not verified
// their email address. Guests fail with [ErrUnauthenticated]. Unverified
// browsers redirect to the route named "verification.notice" (saving the target
// GET URL in the session), while JSON requests or applications without that
// route receive HTTP 403 Forbidden.
type RequireVerifiedEmail struct{}

// Handle verifies that the current user is signed in and has a verified email
// address before calling next.
func (RequireVerifiedEmail) Handle(r *web.Request, next web.Next) *web.Response {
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

// RequirePassword is a middleware that asks users to enter their password
// again before a sensitive page, such as one that deletes their account. Put it
// after [Authenticate]. Once [ConfirmPassword] accepts the password, the user
// passes until the timeout runs out. Until then, browsers redirect to the route
// named "password.confirm", saving the target GET URL in the session, while
// JSON requests, or applications without that route, receive HTTP 423 Locked.
type RequirePassword struct {
	// Route names the page that asks for the password. Empty means
	// "password.confirm".
	Route string
	// Timeout is how long a confirmation lasts. Zero means the
	// AUTH_PASSWORD_TIMEOUT setting, 3 hours by default.
	Timeout time.Duration
}

// Handle calls next if the user confirmed their password within the timeout.
func (m RequirePassword) Handle(r *web.Request, next web.Next) *web.Response {
	confirmedAt, confirmed := r.Session().Value[int64](PasswordConfirmedKey)
	timeout := cmp.Or(m.Timeout, config.From(r).Auth.PasswordTimeout)
	if confirmed && scope.Now(r.Context()).Unix()-confirmedAt <= int64(timeout/time.Second) {
		return next(r)
	}
	route := cmp.Or(m.Route, "password.confirm")
	if r.ExpectsJSON() || !urls.Has(r, route) {
		return web.Fail(&web.Error{Status: http.StatusLocked, Message: "Password confirmation required."})
	}
	rememberIntended(r)

	return web.RedirectRoute(route)
}

// Via returns a request-guard middleware that authenticates each request by
// calling user instead of reading a session, such as for bearer-token API
// routes. Return nil, nil from user to reject the request with
// [ErrUnauthenticated]:
//
//	route.Middleware(auth.Via(apiTokens)).Get("/me", users.Me)
//
// Once authenticated, [User], r.User, [Can], and [Authorize] read the guard's
// user. Routes using Via do not require a session, so [Attempt], [Login],
// [Logout], [UpdatePassword], and [ConfirmPassword] return an error on
// stateless routes, and [RequirePassword] fails there. Password
// resets and [VerifyEmail] still work using the application's configured
// [Users] provider.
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
	}
	if user == nil {
		return web.Fail(ErrUnauthenticated)
	}

	// On a route with a session, the session's guard holds the user.
	if g, ok := authguard.Find(r.Context()).(*guard[U]); ok && g.session != nil {
		g.set(user)

		return next(r)
	}

	g := &guard[U]{user: user}

	return next(r.WithContext(authguard.With(r.Context(), g)))
}

// RedirectIntended redirects the user to the URL saved in the session when
// [Authenticate] or [RequireVerifiedEmail] intercepted their GET request, or
// to fallback if no intended URL is stored:
//
//	return auth.RedirectIntended("/dashboard")
//
// [RequirePassword] saves the URL the same way.
func RedirectIntended(fallback string) *web.Response {
	return redirectIntended(web.Redirect(fallback))
}

// RedirectIntendedRoute redirects the user to the URL saved in the session
// like [RedirectIntended], or to the named route with params if no intended
// URL is stored:
//
//	return auth.RedirectIntendedRoute("dashboard")
func RedirectIntendedRoute(name string, params ...any) *web.Response {
	return redirectIntended(web.RedirectRoute(name, params...))
}

func redirectIntended(res *web.Response) *web.Response {
	return res.Then(func(r *web.Request, res *web.Response) error {
		if !r.HasSession() {
			return nil
		}
		if intended, ok := r.Session().Pull[string](intendedKey); ok && intended != "" {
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
