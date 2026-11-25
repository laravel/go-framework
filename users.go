package laravel

import (
	"fmt"
	"reflect"

	"github.com/laravel/go-framework/auth"
)

// A UserProvider is the [auth.Users] of one user type, for [Options.Users].
// Build one with [Users].
type UserProvider struct {
	user  reflect.Type
	users any
}

// Users returns users as the [auth.Users] of the user type U, for
// [Options.Users]:
//
//	laravel.Users[models.User](models.Users{})
func Users[U any](users auth.Users[U]) UserProvider {
	return UserProvider{user: reflect.TypeFor[U](), users: users}
}

// usersByType returns each provider's users by its user type. Two for one
// user type are an error, since only one of them could be used.
func usersByType(providers []UserProvider) (map[reflect.Type]any, error) {
	byType := make(map[reflect.Type]any, len(providers))
	for _, provider := range providers {
		if provider.users == nil {
			return nil, fmt.Errorf("laravel: Options.Users has nil for %s: pass its Users, or leave it out to use auth.ModelUsers", provider.user)
		}
		if other, ok := byType[provider.user]; ok {
			return nil, fmt.Errorf("laravel: Options.Users has two for %s, %T and %T: keep one", provider.user, other, provider.users)
		}
		byType[provider.user] = provider.users
	}

	return byType, nil
}
