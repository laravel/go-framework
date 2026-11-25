// Package auth logs users in and out, protects routes, and checks what users
// may do.
//
// The [Session] middleware, in the web middleware group after StartSession,
// keeps the logged-in user's ID in the session:
//
//	m.Web.Append(auth.Session[models.User]{})
//
// Handlers then log users in with [Attempt] or [Login], read them with
// r.User[models.User](), and log them out with [Logout]. Code below the
// handler reads them from the request's context with [User]. The
// [Authenticate] middleware keeps guests out of routes, and [Can] and
// [Authorize] check abilities, which are plain functions of the user:
//
//	func UpdatePost(post *models.Post) auth.Ability[models.User] {
//		return func(user *models.User) error {
//			return auth.Allow(user.ID == post.UserID)
//		}
//	}
//
//	if err := auth.Authorize(r, policies.UpdatePost(&post)); err != nil {
//		return web.Fail(err)
//	}
//
// The user type is a struct, usually a model, with an ID field, a Password
// field that holds the bcrypt hash, and a RememberToken field of type string
// or *string. Email verification reads Email and EmailVerifiedAt too.
package auth

import (
	"context"
	"fmt"
	"net/http"
	"reflect"

	"go.laravel.com/internal/authguard"
	"go.laravel.com/urls"
	"go.laravel.com/web"
)

// current is what the request's guard does for code that doesn't name the
// user type, such as middleware.
type current interface {
	userID() string
	attempt(ctx context.Context, login, password string, remember bool) error
	logout(ctx context.Context) error
	updatePassword(ctx context.Context, password string) error
	checkPassword(password string) bool
	emailVerified() (verified, loggedIn bool)
}

// User returns the logged-in user, or nil for a guest, from the context of
// a request, as r.User does in a handler. Name your user type in brackets:
//
//	func Greeting(ctx context.Context) string {
//		if user := auth.User[models.User](ctx); user != nil {
//			return "Welcome back, " + user.Name
//		}
//
//		return "Welcome"
//	}
//
// A listener receives the context the event was dispatched with, so it
// reads the user who dispatched it. A queued job, a command, and a
// scheduled task have no logged-in user until [WithUser] gives their ctx
// one. User panics when ctx has no authentication, or when it logs in
// users of another type.
func User[U any](ctx context.Context) *U {
	return guardOf[U](ctx).User().(*U)
}

// Check reports whether a user is logged in. It panics when ctx has no
// authentication.
func Check(ctx context.Context) bool {
	return currentOf(ctx).userID() != ""
}

// ID returns the logged-in user's ID as text, or "" for a guest or a
// context without authentication, such as a job's. The Throttle middleware
// counts each user's requests by it.
func ID(ctx context.Context) string {
	g, ok := find(ctx)
	if !ok {
		return ""
	}

	return g.userID()
}

// Authenticated returns nil when a user is logged in, or else
// [ErrUnauthenticated], which sends a guest to the login page. A form's
// Authorize method returns it to let any logged-in user submit the form:
//
//	func (UpdatePassword) Authorize(r *web.Request) error {
//		return auth.Authenticated(r)
//	}
func Authenticated(ctx context.Context) error {
	if Check(ctx) {
		return nil
	}

	return ErrUnauthenticated
}

// ErrUnauthenticated is the error for a guest on a page that needs a
// logged-in user. A request that expects JSON gets a 401. A browser goes to
// the route named login, when there is one, and the session remembers the
// page a GET request was for, so [RedirectIntended] can send the user back
// once they log in.
var ErrUnauthenticated error = unauthenticated{}

type unauthenticated struct{}

func (unauthenticated) Error() string   { return "Unauthenticated." }
func (unauthenticated) StatusCode() int { return http.StatusUnauthorized }

func (unauthenticated) Respond(r *web.Request) *web.Response {
	if r.ExpectsJSON() || !urls.Has(r, "login") {
		return nil
	}
	rememberIntended(r)

	return web.RedirectRoute("login")
}

// guardOf returns the request's guard for users of type U. It panics when
// there is none, or when it logs in users of another type, since either is
// a mistake in the program.
func guardOf[U any](ctx context.Context) *guard[U] {
	c, ok := find(ctx)
	if !ok {
		panic(fmt.Sprintf("auth: ctx has no authentication for %s: on a route, append auth.Session[%[1]s]{} to the web middleware group, after StartSession, or protect the route with auth.Via; %s", typeName[U](), noUserOutsideRequests))
	}
	g, ok := c.(*guard[U])
	if !ok {
		panic(fmt.Sprintf("auth: this route's authentication logs in %s, not %s", reflect.TypeOf(c).Elem().Name(), typeName[U]()))
	}

	return g
}

// currentOf returns the request's guard. It panics when there is none.
func currentOf(ctx context.Context) current {
	c, ok := find(ctx)
	if !ok {
		panic("auth: ctx has no authentication: on a route, append auth.Session to the web middleware group, after StartSession, or protect the route with auth.Via; " + noUserOutsideRequests)
	}

	return c
}

// noUserOutsideRequests ends the panic for a context without
// authentication.
const noUserOutsideRequests = "a queued job, a command, and a scheduled task have no logged-in user, so pass one with auth.WithUser(ctx, &user)"

// find returns the guard of the innermost middleware or WithUser call.
func find(ctx context.Context) (current, bool) {
	c, ok := authguard.Find(ctx).(current)

	return c, ok
}

// WithUser returns a copy of ctx in which user is logged in, without a
// session and without running a request guard. Code outside a request,
// such as a queued job or a command, uses it to run shared code that reads
// the user with [User] or checks an ability with [Authorize]:
//
//	func (j PublishPost) Handle(ctx context.Context) error {
//		return posts.Publish(auth.WithUser(ctx, &j.Author), &j.Post)
//	}
//
// A handler may use it too, to run code as a user other than the one
// logged in. laraveltest's ActingAs uses it, so a test can send a request
// as a user. No client can set a request's context, so this doesn't open a
// way in.
func WithUser[U any](ctx context.Context, user *U) context.Context {
	return authguard.With(ctx, &guard[U]{user: user, acting: true})
}

// actingAs returns the user WithUser logged in, when it's a U.
func actingAs[U any](ctx context.Context) (*U, bool) {
	g, ok := authguard.Find(ctx).(*guard[U])
	if !ok || !g.acting {
		return nil, false
	}

	return g.currentUser(), true
}

func typeName[U any]() string {
	return reflect.TypeFor[U]().String()
}
