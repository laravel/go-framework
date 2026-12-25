package auth

import "time"

// Registered is the event your registration handler dispatches after creating
// an account, before calling [Login].
type Registered[U any] struct {
	User U
}

// LoginThrottled is dispatched when [AttemptThrottled] blocks a login before
// checking the credentials. Login is the original identifier the user entered.
type LoginThrottled struct {
	Login      string
	IP         string
	RetryAfter time.Duration
}

// AttemptingLogin is dispatched just before [Attempt] or [AttemptThrottled]
// checks the credentials. Login holds the identifier, never the password.
type AttemptingLogin struct {
	Login    string
	Remember bool
}

// CredentialsValidated is dispatched when [Attempt], [AttemptThrottled], or
// [Validate] accepts the credentials, after any password rehash and before login.
type CredentialsValidated[U any] struct {
	User U
}

// LoginFailed is dispatched when [Attempt] or [AttemptThrottled] rejects the
// credentials. User is nil when no account matches Login. Doing extra work
// only when User is present can reveal which accounts exist through timing.
type LoginFailed[U any] struct {
	User  *U
	Login string
}

// LoggedIn is dispatched when [Login], [Attempt], or [AttemptThrottled] logs
// a user in, or a remember cookie logs them back in. Remember is true when
// the user requested a remember cookie or signed in through one.
type LoggedIn[U any] struct {
	User     U
	Remember bool
}

// UserAuthenticated is dispatched after an explicit login and when a session
// or personal access token authenticates a request. A remember cookie that
// restores the session dispatches only [LoggedIn].
type UserAuthenticated[U any] struct {
	User U
}

// LoggedOut is dispatched when [Logout] signs a user out.
type LoggedOut[U any] struct {
	User U
}

// CurrentDeviceLoggedOut is dispatched when [LogoutCurrentDevice] signs a user
// out or [Session] invalidates their session after a password change elsewhere.
type CurrentDeviceLoggedOut[U any] struct {
	User U
}

// OtherDevicesLoggedOut is dispatched when [UpdatePassword] signs a user out
// of their other devices. User holds the new password hash.
type OtherDevicesLoggedOut[U any] struct {
	User U
}

// PasswordResetLinkSent is dispatched after [SendResetLink] queues the email
// or the sender passed to [SendResetLinkWith] succeeds.
type PasswordResetLinkSent[U any] struct {
	User U
}

// PasswordReset is dispatched after [ResetPassword] accepts a reset token and
// changes the password. User holds the new password hash.
type PasswordReset[U any] struct {
	User U
}

// EmailVerified is dispatched when [VerifyEmail] verifies a previously
// unverified email address. User holds the verified address.
type EmailVerified[U any] struct {
	User U
}
