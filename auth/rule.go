package auth

import (
	"context"

	"go.laravel.com/validation"
)

// CurrentPassword is a validation rule that verifies a submitted field matches
// the authenticated user's password. Use it on forms that change a password or
// email address:
//
//	rule.Field(&f.CurrentPassword, rule.Required, auth.CurrentPassword)
//
// Validation fails with "The password is incorrect." for a wrong password or
// for a guest. CurrentPassword reads the user from the context passed by
// r.Validate, so it works on routes protected by [Session] or [Via], and
// panics if ctx has no authentication guard.
var CurrentPassword = CurrentPasswordRule{}

// CurrentPasswordRule is the [validation.Rule] for [CurrentPassword].
type CurrentPasswordRule struct {
	message string
}

// Message returns a copy of r that reports text when validation fails.
func (r CurrentPasswordRule) Message(text string) CurrentPasswordRule {
	r.message = text

	return r
}

// Validate checks whether f matches the authenticated user's password.
func (r CurrentPasswordRule) Validate(ctx context.Context, f validation.Field) error {
	if currentOf(ctx).checkPassword(f.String()) {
		return nil
	}

	return &validation.Failure{Rule: "current_password", Message: r.message}
}
