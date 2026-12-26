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
}

func (RequestGuard[U]) customGuard() {}

// A route using Via owns its credential, even if it ultimately chooses a guest...
func (m apiGuard[U]) ForRoute(stack web.Stack) web.Middleware {
	if slices.ContainsFunc(stack, func(mw web.Middleware) bool {
		_, custom := mw.(interface{ customGuard() })
		return custom
	}) {
		m.tokens = false
	}
	return m
}

func (m apiGuard[U]) Handle(r *web.Request, next web.Next) *web.Response {
	ctx := r.Context()
	if len(m.cookies) > 0 && useCookies(r) {
		ctx = context.WithValue(ctx, authguard.StatefulAPI{}, m.tokens)
		return web.Handler(next).Through(m.cookies...).Respond(r.WithContext(ctx))
	}

	g := &guard[U]{accounts: accounts[U]{users: usersOf[U](r, m.username), hasher: hash.From(r)}}
	if len(m.cookies) > 0 {
		// OrSession may fall back to a guest, but never open a session here...
		ctx = context.WithValue(ctx, sessionKey{}, g)
	}
	if _, acting := actingAs[U](ctx); acting {
		return next(r.WithContext(ctx))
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
		g.challenge = "Bearer"
		return nil
	}
	g.challenge = `Bearer error="invalid_token"`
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
	user, err := Found(g.users.Find(ctx, row.UserID))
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

func (g *guard[U]) unauthenticated() error {
	if g.challenge != "" {
		return bearerChallenge{value: g.challenge}
	}
	return ErrUnauthenticated
}

type bearerChallenge struct {
	unauthenticated
	value string
}

func (bearerChallenge) Unwrap() error { return ErrUnauthenticated }

func (e bearerChallenge) Header() http.Header {
	return http.Header{"Www-Authenticate": {e.value}}
}
