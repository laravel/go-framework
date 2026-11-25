package auth

import (
	"context"

	"go.laravel.com/validation"
)

// CurrentPassword is the rule that the field matches the logged-in user's
// password. Use it on forms that change a user's password or email
// address:
//
//	"current_password": {rule.Required, auth.CurrentPassword},
//
// It fails with "The password is incorrect." for a wrong password and for a
// guest. It reads the user from the context that r.Validate passes it, so it
// works on routes that run [Session] or [Via].
var CurrentPassword validation.Rule = currentPassword{}

type currentPassword struct{}

func (currentPassword) Validate(ctx context.Context, f validation.Field) error {
	if currentOf(ctx).checkPassword(f.String()) {
		return nil
	}

	return &validation.Failure{Rule: "current_password"}
}
