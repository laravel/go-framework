package laravel

import (
	"fmt"
	"reflect"

	"go.laravel.com/auth"
	"go.laravel.com/web"
)

// UserProvider pairs a user model type with its [auth.Users] implementation
// for [Options.Users]. Construct one with [Users].
type UserProvider struct {
	user     reflect.Type
	users    any
	username string
}

// Users creates a [UserProvider] that registers users for user type U in
// [Options.Users]:
//
//	laravel.Users[models.User](models.Users{})
func Users[U auth.Authenticatable](users auth.Users[U]) UserProvider {
	return UserProvider{user: reflect.TypeFor[U](), users: users}
}

// usersByType pairs each user type's provider with its session login field.
func usersByType(providers []UserProvider, stack web.Stack) (map[reflect.Type]UserProvider, error) {
	byType := make(map[reflect.Type]UserProvider, len(providers))
	for _, provider := range providers {
		if other, ok := byType[provider.user]; ok {
			return nil, fmt.Errorf("laravel: Options.Users has two for %s, %T and %T: keep one", provider.user, other.users, provider.users)
		}
		byType[provider.user] = provider
	}

	for _, mw := range stack {
		if session, ok := mw.(interface{ LoginField() (reflect.Type, string) }); ok {
			user, username := session.LoginField()
			provider := byType[user]
			provider.username = username
			byType[user] = provider
		}
	}

	return byType, nil
}
