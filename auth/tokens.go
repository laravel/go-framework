package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/internal/scope"
	"go.laravel.com/schema"
	"go.laravel.com/str"
)

const tokensTable = "personal_access_tokens"

// TokenConfig enables personal access tokens on API routes when assigned to
// laravel.Middleware.Tokens. Tokens belong to the web [Session]'s user type.
type TokenConfig struct {
	// Prefix identifies new tokens to secret scanners. It may contain ASCII
	// letters, digits, and -._~+/. Changing it leaves existing tokens valid.
	Prefix string
}

// CreateTokensTable creates personal_access_tokens for users with integer IDs.
// Register it as a migration after the users table.
func CreateTokensTable(ctx context.Context) error {
	return schema.Create(ctx, tokensTable, func(table *schema.Blueprint) {
		table.ID()
		table.ForeignID("user_id").Index().Constrained().CascadeOnDelete()
		table.String("name")
		table.Char("token").Length(64)
		table.Text("scopes")
		table.Timestamp("created_at")
		table.Timestamp("last_used_at").Nullable()
		table.Timestamp("expires_at").Nullable().Index()
	})
}

// PersonalAccessToken describes an issued token without revealing its secret or hash.
type PersonalAccessToken struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	Scopes     []string   `json:"scopes" db:"-"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	ExpiresAt  *time.Time `json:"expires_at"`

	// Never let an edited or decoded ID authorize a different deletion...
	id    int64
	owner string
}

// Can reports whether the token grants the named scope. It doesn't check expiration.
func (t PersonalAccessToken) Can(name string) bool {
	return slices.Contains(t.Scopes, "*") || slices.Contains(t.Scopes, name)
}

// Revoke deletes the original token. Revoking it again succeeds.
func (t PersonalAccessToken) Revoke(ctx context.Context) error {
	if t.id == 0 {
		return errors.New("auth: load the token with auth.FindToken before revoking it")
	}
	_, err := ownedTokens(t.owner).WhereEq("id", t.id).Delete(ctx)

	return err
}

// NewAccessToken pairs a token record with its one-time plain text credential.
type NewAccessToken struct {
	Token     PersonalAccessToken `json:"token"`
	plainText string
}

// PlainText returns the bearer credential. Show it once, when issuing the token.
func (t NewAccessToken) PlainText() string { return t.plainText }

// String hides the credential in formatted output.
func (NewAccessToken) String() string { return "[REDACTED]" }

// GoString hides the credential in Go syntax.
func (t NewAccessToken) GoString() string { return t.String() }

// LogValue omits the credential from structured logs.
func (t NewAccessToken) LogValue() slog.Value { return slog.AnyValue(t.Token) }

// TokenOption configures a token issued by [CreateToken].
type TokenOption func(*tokenOptions)

type tokenOptions struct {
	scopes   []string
	lifetime *time.Duration
}

// WithScopes limits a token to the given scopes. An empty list grants none.
// The literal "*" grants all scopes. Other names match exactly.
func WithScopes(names ...string) TokenOption {
	if slices.Contains(names, "*") {
		names = []string{"*"}
	} else {
		names = append([]string{}, names...)
		slices.Sort(names)
		names = slices.Compact(names)
	}

	return func(o *tokenOptions) { o.scopes = slices.Clone(names) }
}

// ExpiresIn limits a token's lifetime. A zero duration expires immediately.
func ExpiresIn(lifetime time.Duration) TokenOption {
	return func(o *tokenOptions) { o.lifetime = &lifetime }
}

// CreateToken issues a token for user. By default the token grants all scopes
// and never expires. Only a hash of the credential is stored.
//
//	token, err := auth.CreateToken(r, user, "Export", auth.WithScopes("orders:read"))
func CreateToken[U Authenticatable](ctx context.Context, user *U, name string, options ...TokenOption) (*NewAccessToken, error) {
	prefix, err := tokenPrefix[U](ctx)
	if err != nil {
		return nil, err
	}
	o := tokenOptions{scopes: []string{"*"}}
	for _, option := range options {
		option(&o)
	}

	now := scope.Now(ctx)
	precision := db.From(ctx).TimePrecision()
	token := PersonalAccessToken{owner: (*user).AuthIdentifier(), Name: name, Scopes: o.scopes, CreatedAt: now.Truncate(precision)}
	if o.lifetime != nil {
		token.ExpiresAt = new(now.Add(*o.lifetime).Truncate(precision))
	}

	secret := str.Random(secretLength)
	id, err := db.Table(tokensTable).InsertGetID(ctx, db.Values{
		"user_id":    token.owner,
		"name":       name,
		"token":      tokenDigest(prefix, secret),
		"scopes":     db.NewJSON(token.Scopes),
		"created_at": token.CreatedAt,
		"expires_at": token.ExpiresAt,
	})
	if err != nil {
		return nil, err
	}
	token.ID, token.id = id, id

	return &NewAccessToken{Token: token, plainText: bearerToken(prefix, id, secret)}, nil
}

func tokenPrefix[U Authenticatable](ctx context.Context) (string, error) {
	app := scope.Get[interface{ AccessTokens() (reflect.Type, string) }](ctx, "auth.CreateToken")
	owner, prefix := app.AccessTokens()
	if owner == nil {
		return "", errors.New("auth: enable personal access tokens by setting m.Tokens = &auth.TokenConfig{} in bootstrap/app.go")
	}
	if owner != reflect.TypeFor[U]() {
		return "", fmt.Errorf("auth: personal access tokens belong to %s, not %s", owner, typeName[U]())
	}

	return prefix, nil
}

type storedToken struct {
	PersonalAccessToken
	UserID string
	Token  string
	Scopes db.JSON[[]string]
}

func (row storedToken) record() PersonalAccessToken {
	t := row.PersonalAccessToken
	t.id, t.owner, t.Scopes = row.ID, row.UserID, row.Scopes.V
	return t
}

func ownedTokens(owner string) *db.Query {
	return db.Table(tokensTable).WhereEq("user_id", owner)
}

// Tokens lists the user's tokens in ID order, including expired tokens.
func Tokens[U Authenticatable](ctx context.Context, user *U) ([]PersonalAccessToken, error) {
	if _, err := tokenPrefix[U](ctx); err != nil {
		return nil, err
	}
	rows, err := ownedTokens((*user).AuthIdentifier()).OrderBy("id").Get[storedToken](db.Writer(ctx))
	if err != nil {
		return nil, err
	}
	tokens := make([]PersonalAccessToken, len(rows))
	for i, row := range rows {
		tokens[i] = row.record()
	}

	return tokens, nil
}

// FindToken returns the user's token with the given ID, or nil, nil if the
// token doesn't exist or belongs to another user.
func FindToken[U Authenticatable](ctx context.Context, user *U, id int64) (*PersonalAccessToken, error) {
	if _, err := tokenPrefix[U](ctx); err != nil {
		return nil, err
	}
	row, err := ownedTokens((*user).AuthIdentifier()).Find[storedToken](db.Writer(ctx), id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return new(row.record()), nil
}

// RevokeAllTokens deletes all of the user's tokens and returns the number deleted.
func RevokeAllTokens[U Authenticatable](ctx context.Context, user *U) (int64, error) {
	if _, err := tokenPrefix[U](ctx); err != nil {
		return 0, err
	}
	return ownedTokens((*user).AuthIdentifier()).Delete(ctx)
}
