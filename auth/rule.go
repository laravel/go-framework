package auth

import (
	"context"

	"go.laravel.com/validation"
)

// CurrentPassword is a validation rule that verifies a submitted field matches
// the authenticated user's password. Use it on forms that change a password or
// email address:
//
//	"current_password": {rule.Required, auth.CurrentPassword},
//
// Validation fails with "The password is incorrect." for a wrong password or
// for a guest. CurrentPassword reads the user from the context passed by
// r.Validate, so it works on routes protected by [Session] or [Via], and
// panics if ctx has no authentication guard.
var CurrentPassword validation.Rule = currentPassword{}

type currentPassword struct{}

func (currentPassword) Validate(ctx context.Context, f validation.Field) error {
	if currentOf(ctx).checkPassword(f.String()) {
		return nil
	}

	return &validation.Failure{Rule: "current_password"}
}
