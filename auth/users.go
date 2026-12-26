package auth

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/internal/scope"
	"go.laravel.com/model"
)

// ErrUserNotFound reports that no user matches. Return it from a [Users]
// provider or a request guard given to [Via] or [RequestGuard.Or], such as to
// refuse an account that exists.
var ErrUserNotFound = errors.New("auth: no user matches")

// Users loads and updates accounts for authentication. By default, [ModelUsers]
// queries the table for model type U. Implement Users and register it in
// laravel.Options.Users to customize which accounts can sign in, such as
// excluding suspended users.
//
// Find, FindForLogin, and FindByEmail report that no user matches with an error
// that matches [ErrUserNotFound] or [sql.ErrNoRows], such as the error of a
// model query, or with nil, nil. Any other error fails the request. Every
// method receives the request context so queries run against the application's
// database.
type Users[U Authenticatable] interface {
	// Find returns the user with the given string ID. [Session] calls Find on
	// every request using the ID stored in the session or remember cookie, so
	// omitting a user signs them out.
	Find(ctx context.Context, id string) (*U, error)
	// FindForLogin returns the user matching the login identifier (such as an
	// email address or username). Omitting a user prevents them from signing in.
	FindForLogin(ctx context.Context, login string) (*U, error)
	// FindByEmail returns the user with the given email address for password
	// resets.
	FindByEmail(ctx context.Context, email string) (*U, error)
	// UpdatePassword persists the bcrypt hash for user and updates the field
	// on user.
	UpdatePassword(ctx context.Context, user *U, hash string) error
	// UpdateRememberToken persists the remember token for user in storage.
	UpdateRememberToken(ctx context.Context, user *U, token string) error
}

// EmailVerifier is an optional interface implemented by [Users] providers
// (including [ModelUsers]) that persist email verification timestamps for
// [VerifyEmail].
type EmailVerifier[U any] interface {
	// MarkEmailAsVerified marks user's email address as verified in storage.
	MarkEmailAsVerified(ctx context.Context, user *U) error
}

// TwoFactorUpdate describes a conditional two-factor credential write passed
// to [TwoFactorUpdater.UpdateTwoFactor]. It either stores updated credentials
// or disables two-factor authentication while rotating the user's remember
// token.
type TwoFactorUpdate struct {
	credentials   *TwoFactorCredentials
	rememberToken string
	disable       bool
}

func storeTwoFactor(creds TwoFactorCredentials) TwoFactorUpdate {
	return TwoFactorUpdate{credentials: &creds}
}

func disableTwoFactor(rememberToken string) TwoFactorUpdate {
	return TwoFactorUpdate{rememberToken: rememberToken, disable: true}
}

// Credentials returns the credentials to store, or nil when disabling
// two-factor authentication.
func (u TwoFactorUpdate) Credentials() *TwoFactorCredentials {
	return u.credentials
}

// RememberToken returns the replacement remember token when disabling
// two-factor authentication, or "" when storing credentials.
func (u TwoFactorUpdate) RememberToken() string {
	return u.rememberToken
}

// IsDisable reports whether u removes the user's two-factor credentials.
func (u TwoFactorUpdate) IsDisable() bool {
	return u.disable
}

// TwoFactorUpdater is an optional interface implemented by [Users] providers
// (including [ModelUsers]) that persist conditional two-factor updates.
type TwoFactorUpdater[U any] interface {
	// UpdateTwoFactor writes update only if user's stored password and
	// two-factor column still match user. It returns the updated user, or
	// nil, nil if a concurrent change modified the account first.
	UpdateTwoFactor(ctx context.Context, user *U, update TwoFactorUpdate) (*U, error)
}

// ModelUsers implements [Users], [EmailVerifier], and [TwoFactorUpdater] using
// the model package to query U's database table. Users sign in by their email
// column, or by the column configured in [ModelUsers.Username].
//
// Embed ModelUsers in your own type and override Find, FindForLogin, and
// FindByEmail to filter which accounts may sign in or reset their password:
//
//	type Users struct {
//		auth.ModelUsers[models.User]
//	}
//
//	func (Users) Find(ctx context.Context, id string) (*models.User, error) {
//		user, err := model.Query[models.User]().WhereNull("suspended_at").Find(ctx, id)
//		return &user, err
//	}
type ModelUsers[U Authenticatable] struct {
	// Username is the column queried by [ModelUsers.FindForLogin]. An empty
	// string defaults to "email".
	Username string
}

// Find loads the user with primary key id from U's table on the writer
// connection, returning nil, nil when no row exists.
func (m ModelUsers[U]) Find(ctx context.Context, id string) (*U, error) {
	user, err := model.Find[U](db.Writer(ctx), id)

	return Found(&user, err)
}

// FindForLogin loads the first user matching login on [ModelUsers.Username]
// ("email" by default) on the writer connection, returning nil, nil when no
// row exists.
func (m ModelUsers[U]) FindForLogin(ctx context.Context, login string) (*U, error) {
	user, err := model.Query[U]().Where(cmp.Or(m.Username, "email"), "=", login).First(db.Writer(ctx))

	return Found(&user, err)
}

// FindByEmail loads the first user matching email on the email column on the
// writer connection, returning nil, nil when no row exists.
func (m ModelUsers[U]) FindByEmail(ctx context.Context, email string) (*U, error) {
	user, err := model.Query[U]().Where("email", "=", email).First(db.Writer(ctx))

	return Found(&user, err)
}

// UpdatePassword updates the password column for user in U's table.
func (m ModelUsers[U]) UpdatePassword(ctx context.Context, user *U, hash string) error {
	return model.Update(ctx, user, db.Values{"password": hash})
}

// UpdateRememberToken conditionally updates the remember_token column for user
// without modifying updated_at, so signing in and out does not count as an
// account edit and stale requests cannot overwrite a newer token.
func (m ModelUsers[U]) UpdateRememberToken(ctx context.Context, user *U, token string) error {
	values := db.Values{"remember_token": token}
	if _, ok := reflect.TypeFor[U]().FieldByName("UpdatedAt"); ok {
		values["updated_at"] = db.Raw("updated_at")
	}
	q := model.Query[U]().Where("id", "=", (*user).AuthIdentifier())
	if old := (*user).AuthRememberToken(); old == "" {
		q = q.WhereNull("remember_token")
	} else {
		q = q.Where("remember_token", "=", old)
	}
	_, err := q.Update(db.Writer(ctx), values)

	return err
}

// UpdateTwoFactor atomically writes update only when user's password and
// two_factor column still match the loaded values, without running model hooks
// or modifying updated_at. It returns the reloaded user, or nil, nil if a
// concurrent request modified the account first.
func (m ModelUsers[U]) UpdateTwoFactor(ctx context.Context, user *U, update TwoFactorUpdate) (*U, error) {
	tf, err := requireTwoFactorUser(user)
	if err != nil {
		return nil, err
	}
	if !hasTwoFactorColumn[U]() {
		return nil, fmt.Errorf("auth: %s needs a two_factor column", typeName[U]())
	}

	values := db.Values{}
	if _, ok := reflect.TypeFor[U]().FieldByName("UpdatedAt"); ok {
		values["updated_at"] = db.Raw("updated_at")
	}
	if update.IsDisable() {
		values["two_factor"] = nil
		values["remember_token"] = update.RememberToken()
	} else {
		values["two_factor"] = crypt.NewEncrypted(*update.Credentials())
	}

	q := model.Query[U]().
		Where("id", "=", (*user).AuthIdentifier()).
		Where("password", "=", (*user).AuthPassword())
	if old := tf.TwoFactorCredentials(); old == nil {
		q = q.WhereNull("two_factor")
	} else {
		q = q.Where("two_factor", "=", old.payload)
	}

	changed, err := q.Update(db.Writer(ctx), values)
	if err != nil || changed == 0 {
		return nil, err
	}

	fresh, err := m.Find(ctx, (*user).AuthIdentifier())
	if err != nil || fresh == nil {
		return nil, err
	}
	if (*fresh).AuthPassword() != (*user).AuthPassword() {
		return nil, nil
	}
	freshCreds := userTwoFactorCredentials(fresh)
	if !freshCreds.equal(update.Credentials()) {
		return nil, nil
	}

	return fresh, nil
}

func hasTwoFactorColumn[U any]() bool {
	t := reflect.TypeFor[U]()
	if t.Kind() != reflect.Struct {
		return false
	}
	for i := range t.NumField() {
		f := t.Field(i)
		col, _, _ := strings.Cut(f.Tag.Get("db"), ",")
		if col == "two_factor" || (col == "" && f.Name == "TwoFactor") {
			return true
		}
	}

	return false
}

// MarkEmailAsVerified sets the email_verified_at column for user to the
// current application time.
func (m ModelUsers[U]) MarkEmailAsVerified(ctx context.Context, user *U) error {
	return model.Update(ctx, user, db.Values{"email_verified_at": scope.Now(ctx)})
}

// Found reduces the result of a [Users] provider or a request guard to one form:
// nil, nil when err matches [ErrUserNotFound] or [sql.ErrNoRows], nil, err for
// any other error, or user, nil on success. Authentication applies it to every
// lookup, so call it only when you call a provider or a guard yourself.
func Found[U any](user *U, err error) (*U, error) {
	switch {
	case errors.Is(err, ErrUserNotFound), errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, err
	}

	return user, nil
}

// Authenticatable is a user type that authentication can log in. Implement
// it on your user model with value receivers, so the model's own type
// satisfies it:
//
//	func (u User) AuthIdentifier() string { return strconv.FormatInt(u.ID, 10) }
//	func (u User) AuthPassword() string   { return u.Password }
//
//	func (u User) AuthRememberToken() string {
//		if u.RememberToken == nil {
//			return ""
//		}
//		return *u.RememberToken
//	}
type Authenticatable interface {
	// AuthIdentifier returns the user's ID as text, as a route parameter
	// holds it. [Users.Find] receives it back, and [ModelUsers] matches it
	// against the id column, so return the primary key unless your own
	// [Users] finds users by another value.
	AuthIdentifier() string
	// AuthPassword returns the user's password hash. Authentication checks
	// logins against it, and signs it into the session and the remember
	// cookie, so they stop working once the password changes.
	AuthPassword() string
	// AuthRememberToken returns the user's remember token, or "" if they
	// have none.
	AuthRememberToken() string
}

// MustVerifyEmail is an [Authenticatable] user type whose email address can be
// verified, for [VerificationLink], [VerifyEmail], and [RequireVerifiedEmail]:
//
//	func (u User) HasVerifiedEmail() bool       { return u.EmailVerifiedAt != nil }
//	func (u User) EmailForVerification() string { return u.Email }
type MustVerifyEmail interface {
	Authenticatable
	// HasVerifiedEmail reports whether the user verified their email
	// address.
	HasVerifiedEmail() bool
	// EmailForVerification returns the email address to verify. Changing it
	// invalidates verification links sent to the old address.
	EmailForVerification() string
}

// TwoFactorAuthenticatable is an [Authenticatable] user type that supports
// two-factor authentication. Implement it on your user model with value
// receivers:
//
//	func (u User) TwoFactorCredentials() *auth.TwoFactorCredentials {
//		if u.TwoFactor == nil {
//			return nil
//		}
//		return &u.TwoFactor.Value
//	}
//
//	func (u User) TwoFactorAccount() string { return u.Email }
type TwoFactorAuthenticatable interface {
	Authenticatable
	// TwoFactorCredentials returns the user's confirmed two-factor credentials,
	// or nil if the user has not completed setup.
	TwoFactorCredentials() *TwoFactorCredentials
	// TwoFactorAccount returns the account label shown in authenticator apps,
	// typically the user's email address.
	TwoFactorAccount() string
}
