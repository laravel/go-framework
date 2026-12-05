package auth

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
)

// PasswordProvider is implemented by user types that name their own password
// hash. Without it, authentication reads the user's Password field and
// ModelUsers writes the "password" column.
//
// Implement it on the pointer or the value of your user type. Laravel calls
// AuthPasswordColumn on a zero user, so it must not read the receiver:
//
//	func (u User) AuthPassword() string       { return u.PassHash }
//	func (User) AuthPasswordColumn() string   { return "pass_hash" }
//
// A type that has one of the methods but not both fails when the application
// first uses it, since Laravel would otherwise ignore the method.
type PasswordProvider interface {
	// AuthPassword returns the user's password hash.
	AuthPassword() string
	// AuthPasswordColumn returns the column that holds the password hash.
	AuthPasswordColumn() string
}

// RememberTokenProvider is implemented by user types that name their own
// remember token. Without it, authentication reads and sets the user's
// RememberToken field and ModelUsers writes the "remember_token" column.
//
//	func (u User) AuthRememberToken() string          { return u.Token }
//	func (u *User) SetAuthRememberToken(token string) { u.Token = token }
//	func (User) AuthRememberTokenColumn() string      { return "token" }
//
// SetAuthRememberToken must be implemented on the pointer. AuthRememberTokenColumn
// is called on a zero user, so it must not read the receiver.
type RememberTokenProvider interface {
	// AuthRememberToken returns the user's remember token, or "" for none.
	AuthRememberToken() string
	// SetAuthRememberToken sets the user's remember token. ModelUsers calls it
	// after it saves the token.
	SetAuthRememberToken(token string)
	// AuthRememberTokenColumn returns the column that holds the remember token.
	AuthRememberTokenColumn() string
}

// Authenticatable is a user type that names every field authentication needs:
// the password hash and the remember token. It is the two providers together.
// Laravel never requires it. Each provider works alone. Assert it to make the
// compiler check that your user type is complete:
//
//	var _ auth.Authenticatable = (*User)(nil)
type Authenticatable interface {
	PasswordProvider
	RememberTokenProvider
}

const (
	defaultPasswordColumn      = "password"
	defaultRememberTokenColumn = "remember_token"
)

// passwordColumn returns the column of U's password hash.
func passwordColumn[U any]() string {
	if p, ok := any(new(U)).(PasswordProvider); ok {
		return p.AuthPasswordColumn()
	}

	return defaultPasswordColumn
}

// rememberTokenColumn returns the column of U's remember token.
func rememberTokenColumn[U any]() string {
	if p, ok := any(new(U)).(RememberTokenProvider); ok {
		return p.AuthRememberTokenColumn()
	}

	return defaultRememberTokenColumn
}

// checkedProviders holds the user types that checkProviders has accepted.
var checkedProviders sync.Map

// checkProviders panics when a pointer to U has some of the methods of a
// provider but is not one, which would otherwise leave Laravel reading the
// fields by name and ignoring the methods.
func checkProviders[U any]() {
	t := reflect.TypeFor[U]()
	if _, ok := checkedProviders.Load(t); ok {
		return
	}

	ptr := reflect.PointerTo(t)
	for _, provider := range []reflect.Type{reflect.TypeFor[PasswordProvider](), reflect.TypeFor[RememberTokenProvider]()} {
		if ptr.Implements(provider) {
			continue
		}

		var found bool
		var problems []string
		for i := range provider.NumMethod() {
			want := provider.Method(i)
			have, ok := ptr.MethodByName(want.Name)
			switch {
			case !ok:
				problems = append(problems, fmt.Sprintf("it has no %s method", want.Name))
			case withoutReceiver(have.Type) != want.Type:
				found = true
				problems = append(problems, fmt.Sprintf("its %s method is %s, but it must be %s", want.Name, withoutReceiver(have.Type), want.Type))
			default:
				found = true
			}
		}
		if found {
			panic(fmt.Sprintf("auth: %s is not a %s, so Laravel would ignore its methods: %s", t, provider.Name(), strings.Join(problems, "; ")))
		}
	}

	checkedProviders.Store(t, struct{}{})
}

// withoutReceiver returns the type of a method as a func without its receiver.
func withoutReceiver(method reflect.Type) reflect.Type {
	in := make([]reflect.Type, 0, method.NumIn())
	for i := 1; i < method.NumIn(); i++ {
		in = append(in, method.In(i))
	}
	out := make([]reflect.Type, 0, method.NumOut())
	for i := range method.NumOut() {
		out = append(out, method.Out(i))
	}

	return reflect.FuncOf(in, out, method.IsVariadic())
}
