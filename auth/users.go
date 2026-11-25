package auth

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/laravel/go-framework/db"
	"github.com/laravel/go-framework/internal/scope"
	"github.com/laravel/go-framework/model"
)

// Users finds and updates the users that log in. [ModelUsers] keeps them in
// a model's table. Write your own to choose who can log in, such as to leave
// out suspended accounts, and register it in laravel.Options.Users, so every
// route uses it.
//
// Find and FindForLogin return nil, nil when no user matches. Each method
// receives the request's context, so model queries run on the
// application's database.
type Users[U any] interface {
	// Find returns the user whose ID is id, as text. It loads the logged-in
	// user on each request, from the ID in the session or the remember
	// cookie, so a user it leaves out is logged out.
	Find(ctx context.Context, id string) (*U, error)
	// FindForLogin returns the user who logs in with login, such as an
	// email address. A user it leaves out can't log in.
	FindForLogin(ctx context.Context, login string) (*U, error)
	// UpdatePassword stores hash as the user's password and sets it on
	// user.
	UpdatePassword(ctx context.Context, user *U, hash string) error
	// UpdateRememberToken stores the user's remember token and sets it on
	// user.
	UpdateRememberToken(ctx context.Context, user *U, token string) error
}

// EmailVerifier is a [Users] that stores email verifications, for
// [VerifyEmail]. ModelUsers is one.
type EmailVerifier[U any] interface {
	MarkEmailAsVerified(ctx context.Context, user *U) error
}

// ModelUsers finds users with the model package, in U's table. Users log in
// with their email column, or the column Username names.
//
// To leave some users out, embed it in a type of your own and replace Find
// and FindForLogin:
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
	// Username is the column users log in with. Empty means email.
	Username string
}

func (m ModelUsers[U]) Find(ctx context.Context, id string) (*U, error) {
	user, err := model.Find[U](ctx, id)

	return Found(&user, err)
}

func (m ModelUsers[U]) FindForLogin(ctx context.Context, login string) (*U, error) {
	user, err := model.Query[U]().Where(cmp.Or(m.Username, "email"), "=", login).First(ctx)

	return Found(&user, err)
}

func (m ModelUsers[U]) UpdatePassword(ctx context.Context, user *U, hash string) error {
	return model.Update(ctx, user, db.Values{"password": hash})
}

// UpdateRememberToken leaves updated_at alone, so logging in and out
// doesn't count as changing the user.
func (m ModelUsers[U]) UpdateRememberToken(ctx context.Context, user *U, token string) error {
	values := db.Values{"remember_token": token}
	if _, ok := reflect.TypeFor[U]().FieldByName("UpdatedAt"); ok {
		values["updated_at"] = db.Raw("updated_at")
	}
	if _, err := model.Query[U]().Where("id", "=", fieldsOf(user).id()).Update(ctx, values); err != nil {
		return err
	}
	fieldsOf(user).setRememberToken(token)

	return nil
}

func (m ModelUsers[U]) MarkEmailAsVerified(ctx context.Context, user *U) error {
	return model.Update(ctx, user, db.Values{"email_verified_at": scope.Now(ctx)})
}

// Found returns a [Users] query's result: the user, or nil, nil when the
// query found no row.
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
	v reflect.Value
}

func fieldsOf[U any](user *U) fields {
	return fields{reflect.ValueOf(user).Elem()}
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
	return f.text("Password")
}

func (f fields) rememberToken() string {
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
