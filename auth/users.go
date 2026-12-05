package auth

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/internal/scope"
	"go.laravel.com/model"
)

// Users loads and updates accounts for authentication. By default, [ModelUsers]
// queries the table for model type U. Implement Users and register it in
// laravel.Options.Users to customize which accounts can sign in, such as
// excluding suspended users.
//
// Find and FindForLogin must return nil, nil when no user matches. Every
// method receives the request context so queries run against the application's
// database.
type Users[U any] interface {
	// Find returns the user with the given string ID, or nil, nil if none
	// matches. [Session] calls Find on every request using the ID stored in
	// the session or remember cookie, so omitting a user signs them out.
	Find(ctx context.Context, id string) (*U, error)
	// FindForLogin returns the user matching the login identifier (such as an
	// email address), or nil, nil if none matches. Omitting a user prevents
	// them from signing in.
	FindForLogin(ctx context.Context, login string) (*U, error)
	// UpdatePassword persists the bcrypt hash for user and updates the field
	// on user.
	UpdatePassword(ctx context.Context, user *U, hash string) error
	// UpdateRememberToken persists the remember token for user and updates
	// the field on user.
	UpdateRememberToken(ctx context.Context, user *U, token string) error
}

// EmailVerifier is an optional interface implemented by [Users] providers
// (including [ModelUsers]) that persist email verification timestamps for
// [VerifyEmail].
type EmailVerifier[U any] interface {
	// MarkEmailAsVerified marks user's email address as verified in storage.
	MarkEmailAsVerified(ctx context.Context, user *U) error
}

// ModelUsers implements [Users] and [EmailVerifier] using the model package to
// query U's database table. Users sign in by their email column, or by the
// column configured in [ModelUsers.Username].
//
// Embed ModelUsers in your own type and override Find and FindForLogin to
// filter which accounts may sign in:
//
//	type Users struct {
//		auth.ModelUsers[models.User]
//	}
//
//	func (Users) Find(ctx context.Context, id string) (*models.User, error) {
//		user, err := model.Query[models.User]().WhereNull("suspended_at").Find(ctx, id)
//		return auth.Found(&user, err)
//	}
type ModelUsers[U any] struct {
	// Username is the column queried by [ModelUsers.FindForLogin]. An empty
	// string defaults to "email".
	Username string
}

// Find loads the user with primary key id from U's table, returning nil, nil
// when no row exists.
func (m ModelUsers[U]) Find(ctx context.Context, id string) (*U, error) {
	user, err := model.Find[U](ctx, id)

	return Found(&user, err)
}

// FindForLogin loads the first user matching login on [ModelUsers.Username]
// ("email" by default), returning nil, nil when no row exists.
func (m ModelUsers[U]) FindForLogin(ctx context.Context, login string) (*U, error) {
	user, err := model.Query[U]().Where(cmp.Or(m.Username, "email"), "=", login).First(ctx)

	return Found(&user, err)
}

// UpdatePassword updates the password column for user in U's table. The
// column is "password", or the one U names with [PasswordProvider].
func (m ModelUsers[U]) UpdatePassword(ctx context.Context, user *U, hash string) error {
	return model.Update(ctx, user, db.Values{passwordColumn[U](): hash})
}

// UpdateRememberToken updates the remember token column for user, which is
// "remember_token" or the one U names with [RememberTokenProvider], without
// modifying updated_at, so signing in and out does not count as an account
// edit.
func (m ModelUsers[U]) UpdateRememberToken(ctx context.Context, user *U, token string) error {
	values := db.Values{rememberTokenColumn[U](): token}
	if _, ok := reflect.TypeFor[U]().FieldByName("UpdatedAt"); ok {
		values["updated_at"] = db.Raw("updated_at")
	}
	if _, err := model.Query[U]().Where("id", "=", fieldsOf(user).id()).Update(ctx, values); err != nil {
		return err
	}
	fieldsOf(user).setRememberToken(token)

	return nil
}

// MarkEmailAsVerified sets the email_verified_at column for user to the
// current application time.
func (m ModelUsers[U]) MarkEmailAsVerified(ctx context.Context, user *U) error {
	return model.Update(ctx, user, db.Values{"email_verified_at": scope.Now(ctx)})
}

// Found adapts a model query result to the [Users] contract, returning nil, nil
// when err matches [sql.ErrNoRows], nil, err for any other error, or user, nil
// on success.
func Found[U any](user *U, err error) (*U, error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, err
	}

	return user, nil
}

// fields reads and sets the fields of a user that authentication needs.
type fields struct {
	v    reflect.Value
	user any
}

func fieldsOf[U any](user *U) fields {
	return fields{v: reflect.ValueOf(user).Elem(), user: user}
}

// field returns the user's field called name. It panics when the user type
// has none, since that's a mistake in the program.
func (f fields) field(name, want string) reflect.Value {
	field := f.v.FieldByName(name)
	if !field.IsValid() {
		panic(fmt.Sprintf("auth: users log in with a %s field, but %s has none: add %s %s", name, f.v.Type(), name, want))
	}

	return field
}

// id returns the user's ID as text, as a route parameter holds it.
func (f fields) id() string {
	return fmt.Sprint(f.field("ID", "int64").Interface())
}

func (f fields) password() string {
	if p, ok := f.user.(PasswordProvider); ok {
		return p.AuthPassword()
	}

	return f.text("Password")
}

func (f fields) rememberToken() string {
	if p, ok := f.user.(RememberTokenProvider); ok {
		return p.AuthRememberToken()
	}

	return f.text("RememberToken")
}

func (f fields) email() string {
	return f.text("Email")
}

// text returns a string or *string field's value.
func (f fields) text(name string) string {
	field := f.field(name, "string")
	switch {
	case field.Kind() == reflect.String:
		return field.String()
	case field.Kind() == reflect.Pointer && field.Type().Elem().Kind() == reflect.String:
		if field.IsNil() {
			return ""
		}

		return field.Elem().String()
	}

	panic(fmt.Sprintf("auth: %s.%s is a %s, but it must be a string or a *string", f.v.Type(), name, field.Type()))
}

func (f fields) setRememberToken(token string) {
	if p, ok := f.user.(RememberTokenProvider); ok {
		p.SetAuthRememberToken(token)

		return
	}

	field := f.field("RememberToken", "*string")
	if field.Kind() == reflect.Pointer {
		field.Set(reflect.ValueOf(&token))
	} else {
		field.SetString(token)
	}
}

// emailVerified reports whether the user verified their email: an
// EmailVerifiedAt field that holds a time, or an EmailVerified bool.
func (f fields) emailVerified() bool {
	if field := f.v.FieldByName("EmailVerified"); field.IsValid() && field.Kind() == reflect.Bool {
		return field.Bool()
	}

	field := f.field("EmailVerifiedAt", "*time.Time")
	switch value := field.Interface().(type) {
	case *time.Time:
		return value != nil && !value.IsZero()
	case time.Time:
		return !value.IsZero()
	case sql.NullTime:
		return value.Valid
	}

	panic(fmt.Sprintf("auth: %s.EmailVerifiedAt is a %s, but it must be a *time.Time", f.v.Type(), field.Type()))
}
