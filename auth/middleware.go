package auth

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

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
// JSON requests and routes that accept personal access tokens (with a
// WWW-Authenticate Bearer challenge), or redirecting browsers to the route
// named "login":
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
	g := currentOf(r.Context())
	verified, loggedIn := g.emailVerified()
	switch {
	case !loggedIn:
		return web.Fail(g.unauthenticated())
	case verified:
		return next(r)
	case g.acceptsTokens() || r.ExpectsJSON() || !urls.Has(r, "verification.notice"):
		return web.Fail(&web.Error{Status: http.StatusForbidden, Message: "Your email address is not verified."})
	}
	rememberIntended(r)

	return web.RedirectRoute("verification.notice")
}

const defaultPasswordConfirmationLifetime = 3 * time.Hour

// RequirePassword is a middleware that requires the authenticated user to have
// confirmed their password recently before accessing a sensitive route:
//
//	route.Get("/settings/security", security.Show).Middleware(auth.RequirePassword{})
//	route.Delete("/account", account.Destroy).Middleware(auth.RequirePassword{Within: 15 * time.Minute})
//
// Guests fail with [ErrUnauthenticated]. Users whose confirmation is missing
// or older than [RequirePassword.Within] (three hours by default) redirect to
// the route named "password.confirm", while JSON requests or applications
// without that route receive HTTP 423 Locked.
//
// For GET requests, RequirePassword saves the requested URL so
// [RedirectIntended] returns there after confirmation. For non-GET requests,
// it saves the request's Referer header when it is on the application's origin,
// or clears any stale intended URL otherwise.
type RequirePassword struct {
	// Within is how long a password confirmation remains valid. A non-positive
	// duration defaults to three hours.
	Within time.Duration
}

// Handle checks that the user is signed in and confirmed their password within
// [RequirePassword.Within] before calling next.
func (m RequirePassword) Handle(r *web.Request, next web.Next) *web.Response {
	if err := Authenticated(r); err != nil {
		return web.Fail(err)
	}
	if !r.HasSession() {
		return web.Fail(fmt.Errorf("auth: RequirePassword needs a session: use it on routes with StartSession and auth.Session"))
	}

	within := m.Within
	if within <= 0 {
		within = defaultPasswordConfirmationLifetime
	}

	if confirmedAt, ok := r.Session().Value[time.Time](passwordConfirmedAtKey); ok && !confirmedAt.IsZero() {
		age := scope.Now(r).Sub(confirmedAt)
		if age >= 0 && age < within {
			return next(r)
		}
	}

	if r.ExpectsJSON() || !urls.Has(r, passwordConfirmRoute) {
		return web.Fail(&web.Error{Status: http.StatusLocked, Message: "Password confirmation required."})
	}

	if r.Method == http.MethodGet {
		r.Session().Put(intendedKey, r.FullURL())
	} else if form := sameOriginReferer(r); form != "" {
		r.Session().Put(intendedKey, form)
	} else {
		r.Session().Forget(intendedKey)
	}

	return web.RedirectRoute(passwordConfirmRoute)
}

func sameOriginReferer(r *web.Request) string {
	referer := r.Header.Get("Referer")
	if referer == "" {
		return ""
	}
	if strings.HasPrefix(referer, r.Root()+"/") {
		return referer
	}
	if strings.HasPrefix(referer, "/") && !strings.HasPrefix(referer, "//") &&
		!strings.HasPrefix(referer, `/\`) && !strings.ContainsAny(referer, "\t\r\n") {
		return referer
	}

	return ""
}

// Via returns a [RequestGuard] middleware that authenticates each request by
// calling user instead of reading a session, such as for bearer-token API
// routes. When user finds no one, the request fails with [ErrUnauthenticated].
// Report that with an error that matches [ErrUserNotFound] or [sql.ErrNoRows],
// such as the error of a model query, or with nil, nil:
//
//	route.Middleware(auth.Via(apiTokens)).Get("/me", users.Me)
//
// Chain [RequestGuard.Or] to try additional request guards in order,
// [RequestGuard.OrSession] to fall back to the session guard, and
// [RequestGuard.Optional] to let unauthenticated requests continue as guests.
//
// Once authenticated, [User], r.User, [Can], and [Authorize] read the guard's
// user. Routes using Via do not require a session, so [Attempt], [Login],
// [Logout], [LogoutCurrentDevice], and [UpdatePassword] return an error on
// stateless routes. Password resets and [VerifyEmail] still work using the
// application's configured [Users] provider. Via panics if user is nil.
func Via[U Authenticatable](user func(r *web.Request) (*U, error)) RequestGuard[U] {
	if user == nil {
		panic("auth: Via requires a non-nil guard function")
	}

	return RequestGuard[U]{guards: []func(r *web.Request) (*U, error){user}}
}

// RequestGuard is the middleware returned by [Via]. By default, requests that
// no guard authenticates fail with [ErrUnauthenticated].
type RequestGuard[U Authenticatable] struct {
	guards   []func(r *web.Request) (*U, error)
	session  bool
	optional bool
}

// Or returns a copy of m that tries user when earlier request guards find no
// user, as [Via] describes. Guards run in the order they are chained, and the
// first user found wins. Any other error from an earlier guard stops the chain
// and fails the request. Or panics if user is nil.
func (m RequestGuard[U]) Or(user func(r *web.Request) (*U, error)) RequestGuard[U] {
	if user == nil {
		panic("auth: RequestGuard.Or requires a non-nil guard function")
	}
	m.guards = slices.Concat(m.guards, []func(r *web.Request) (*U, error){user})

	return m
}

// OrSession returns a copy of m that falls back to [Session] for U when no
// request guard authenticates the request. Use it on routes that run
// [Session] (such as in the web group or API routes with StartSession and
// Session) and accept either a request credential or a browser session cookie.
//
// If neither a request guard nor the session authenticates the request, it
// fails with [ErrUnauthenticated] unless [RequestGuard.Optional] is also
// chained. Handle fails with an error when the route has no [Session]
// middleware or when its [Session] authenticates a different user type.
func (m RequestGuard[U]) OrSession() RequestGuard[U] {
	m.session = true

	return m
}

// Optional returns a copy of m that lets the request continue as a guest when
// none of the configured guards authenticate it, so r.User and [User] return
// nil instead of failing with [ErrUnauthenticated] or panicking on stateless
// routes.
//
// Without [RequestGuard.OrSession], an unauthenticated request stays a guest
// even on routes with [Session]. Chain both OrSession and Optional (in either
// order) to try the request guard, then the session guard, and still allow
// guests.
func (m RequestGuard[U]) Optional() RequestGuard[U] {
	m.optional = true

	return m
}

// Handle runs the configured request guards in order, falling back to the
// session guard or guest state according to [RequestGuard.OrSession] and
// [RequestGuard.Optional], and forwards the request to next.
func (m RequestGuard[U]) Handle(r *web.Request, next web.Next) *web.Response {
	var sg *guard[U]
	if m.session {
		var err error
		if sg, err = sessionGuard[U](r.Context()); err != nil {
			return web.Fail(err)
		}
	}

	if g, acting := actingAs[U](r.Context()); acting {
		if g.currentUser() == nil && !m.optional {
			return web.Fail(ErrUnauthenticated)
		}

		return next(r)
	}

	user, err := m.authenticate(r)
	if err != nil {
		return web.Fail(err)
	}
	if user != nil {
		return next(r.WithContext(authguard.With(r.Context(), &guard[U]{user: user})))
	}

	if m.session {
		if !m.optional && sg.currentUser() == nil {
			return web.Fail(ErrUnauthenticated)
		}

		return next(r.WithContext(authguard.With(r.Context(), sg)))
	}
	if m.optional {
		return next(r.WithContext(authguard.With(r.Context(), &guard[U]{})))
	}

	return web.Fail(ErrUnauthenticated)
}

func (m RequestGuard[U]) authenticate(r *web.Request) (*U, error) {
	for _, guard := range m.guards {
		user, err := Found(guard(r))
		if err != nil || user != nil {
			return user, err
		}
	}

	return nil, nil
}

// RedirectIntended redirects the user to the URL saved in the session when
// [Authenticate] or [RequireVerifiedEmail] intercepted their GET request, or
// to fallback if no intended URL is stored:
//
//	return auth.RedirectIntended("/dashboard")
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
