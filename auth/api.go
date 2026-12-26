package auth

import (
	"cmp"
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/hash"
	"go.laravel.com/internal/authguard"
	"go.laravel.com/internal/hooks"
	"go.laravel.com/internal/scope"
	"go.laravel.com/web"
)

// APIGuard builds the application's API middleware and identifies the token
// owner. Laravel calls it after the web middleware group has been configured.
func (m Session[U]) APIGuard(tokens bool, cookies web.Stack) (web.Middleware, reflect.Type) {
	if len(cookies) > 0 {
		cookies.Append(m)
	}
	return apiGuard[U]{tokens: tokens, cookies: cookies, username: cmp.Or(m.Username, "email")}, reflect.TypeFor[U]()
}

type apiGuard[U Authenticatable] struct {
	tokens   bool
	cookies  web.Stack
	username string
	scopes   []string
}

func (RequestGuard[U]) customGuard() {}

// A route using Via owns its credential, and a route that starts a session
// ignores bearer tokens instead of authenticating from them.
func (m apiGuard[U]) ForRoute(stack web.Stack) web.Middleware {
	for _, mw := range stack {
		if _, custom := mw.(interface{ customGuard() }); custom {
			m.tokens = false
		}
		if _, session := mw.(interface{ sessionGuard() }); session || authguard.StartsSession(mw) {
			m.tokens = false
			m.cookies = nil
		}
		if req, ok := mw.(requireScopes); ok {
			for _, name := range req.names {
				if !slices.Contains(m.scopes, name) {
					m.scopes = append(m.scopes, name)
				}
			}
		}
	}
	return m
}

type routeScopesKey struct{}

func (m apiGuard[U]) Handle(r *web.Request, next web.Next) *web.Response {
	ctx := r.Context()
	if len(m.cookies) > 0 && useCookies(r) {
		ctx = context.WithValue(ctx, authguard.StatefulAPI{}, m.tokens)
		if len(m.scopes) > 0 {
			ctx = context.WithValue(ctx, routeScopesKey{}, m.scopes)
		}
		return web.Handler(next).Through(m.cookies...).Respond(r.WithContext(ctx))
	}

	g := &guard[U]{
		accounts:    accounts[U]{users: usersOf[U](r, m.username), hasher: hash.From(r)},
		tokenRoute:  m.tokens,
		routeScopes: m.scopes,
	}
	if len(m.cookies) > 0 {
		// OrSession may fall back to a guest, but never open a session here...
		ctx = context.WithValue(ctx, sessionKey{}, g)
	}
	if test, acting := actingAs[U](ctx); acting {
		g.acting = true
		g.user = test.currentUser()
		_, g.testScopes = test.credential()
		return next(r.WithContext(authguard.With(ctx, g)))
	}
	if m.tokens {
		if err := g.authenticateToken(r); err != nil {
			return web.Fail(err)
		}
	}
	ctx = authguard.With(ctx, g)
	if g.user != nil {
		hooks.DispatchReported(ctx, UserAuthenticated[U]{User: *g.user})
	}

	return next(r.WithContext(ctx))
}

func useCookies(r *web.Request) bool {
	if _, present := r.Header["Authorization"]; present || strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
		return false
	}
	if _, err := r.Cookie(config.From(r).Session.Cookie); err == nil {
		return true
	}
	_, err := r.Cookie(rememberCookie)
	return err == nil
}

func (g *guard[U]) authenticateToken(r *web.Request) error {
	bearer := r.BearerToken()
	if bearer == "" {
		return nil
	}
	g.invalidToken = true
	id, digest := parseBearer(bearer)
	if id == 0 || len(r.Header.Values("Authorization")) != 1 {
		return nil
	}

	// A replica may still have a revoked token or a deleted account...
	ctx := db.Writer(r.Context())
	row, err := db.Table(tokensTable).Find[storedToken](ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	now := scope.Now(ctx)
	if subtle.ConstantTimeCompare([]byte(digest), []byte(row.Token)) != 1 || row.ExpiresAt != nil && !now.Before(*row.ExpiresAt) {
		return nil
	}
	user, err := g.users.Find(ctx, row.UserID)
	if err != nil || user == nil {
		return err
	}

	token := row.record()
	if token.LastUsedAt == nil || now.Sub(*token.LastUsedAt) >= time.Minute {
		if err := token.touch(ctx, now); err != nil {
			r.Report(err)
		}
	}
	g.user, g.accessToken = user, &token
	return nil
}

func (t *PersonalAccessToken) touch(ctx context.Context, now time.Time) error {
	query := db.Table(tokensTable).WhereEq("id", t.id)
	if t.LastUsedAt == nil {
		query = query.WhereNull("last_used_at")
	} else {
		query = query.WhereEq("last_used_at", *t.LastUsedAt)
	}
	at := now.Truncate(db.From(ctx).TimePrecision())
	updated, err := query.Update(ctx, db.Values{"last_used_at": at})
	if updated > 0 {
		t.LastUsedAt = &at
	}
	return err
}

func (g *guard[U]) acceptsTokens() bool {
	return g.tokenRoute
}

func (g *guard[U]) unauthenticated(scopes ...string) error {
	if g.tokenRoute {
		if len(scopes) == 0 {
			scopes = g.routeScopes
		}
		errCode := ""
		if g.invalidToken {
			errCode = "invalid_token"
		}
		return bearerChallenge{value: bearerHeader(errCode, scopes)}
	}
	return ErrUnauthenticated
}

type bearerChallenge struct {
	unauthenticated
	value string
}

func (bearerChallenge) Unwrap() error                      { return ErrUnauthenticated }
func (bearerChallenge) Respond(*web.Request) *web.Response { return nil }

func (e bearerChallenge) Header() http.Header {
	return http.Header{"Www-Authenticate": {e.value}}
}

// bearerHeader builds an RFC 6750 Bearer challenge with an optional error code
// and the scopes the route requires. Scopes are space-separated inside a quoted
// string, so the scope parameter is omitted if any scope cannot be represented
// cleanly there.
func bearerHeader(errCode string, scopes []string) string {
	var params []string
	if errCode != "" {
		params = append(params, `error="`+errCode+`"`)
	}
	if len(scopes) > 0 && allNameableScopes(scopes) {
		params = append(params, `scope="`+strings.Join(scopes, " ")+`"`)
	}
	if len(params) == 0 {
		return "Bearer"
	}

	return "Bearer " + strings.Join(params, ", ")
}

func allNameableScopes(scopes []string) bool {
	for _, s := range scopes {
		if s == "" {
			return false
		}
		for i := range len(s) {
			b := s[i]
			if b < 0x21 || b > 0x7e || b == '"' || b == '\\' {
				return false
			}
		}
	}

	return true
}
