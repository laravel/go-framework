package auth

import "time"

// Registered is the event your registration handler dispatches after creating
// an account, before calling [Login].
type Registered[U any] struct {
	User U
}

// LoginThrottled is dispatched when [Attempt], [AttemptThrottled], or
// [Validate] blocks a password check before checking the credentials. Login is
// the original identifier the user entered.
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

// OtherDevicesLoggedOut is dispatched when [LogoutOtherDevices] or
// [UpdatePassword] signs a user out of their other devices. User holds the new
// password hash.
type OtherDevicesLoggedOut[U any] struct {
	User U
}

// PasswordUpdated is dispatched when [UpdatePassword] saves a new password for
// the user. User holds the new password hash.
type PasswordUpdated[U any] struct {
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

// TwoFactorChallenged is dispatched when [Attempt], [AttemptThrottled], or
// [LoginWithTwoFactor] starts a two-factor challenge instead of signing the
// user in immediately.
type TwoFactorChallenged[U any] struct {
	User U
}

// TwoFactorFailed is dispatched when [CompleteTwoFactorChallenge] or
// [VerifyTwoFactor] rejects an invalid or already used code.
type TwoFactorFailed[U any] struct {
	User U
}

// TwoFactorThrottled is dispatched when [CompleteTwoFactorChallenge],
// [VerifyTwoFactor], or [ConfirmTwoFactor] blocks a code check after five
// attempts in a minute.
type TwoFactorThrottled[U any] struct {
	User       U
	RetryAfter time.Duration
}

// TwoFactorEnabled is dispatched when [ConfirmTwoFactor] saves confirmed
// two-factor credentials for the user.
type TwoFactorEnabled[U any] struct {
	User U
}

// TwoFactorDisabled is dispatched when [DisableTwoFactor] removes confirmed
// two-factor credentials for the user.
type TwoFactorDisabled[U any] struct {
	User U
}

// RecoveryCodesGenerated is dispatched when [ConfirmTwoFactor] generates the
// initial recovery codes or [RegenerateRecoveryCodes] replaces them.
type RecoveryCodesGenerated[U any] struct {
	User U
}

// RecoveryCodeUsed is dispatched when a recovery code completes a login in
// [CompleteTwoFactorChallenge] or [VerifyTwoFactor]. Remaining reports how
// many recovery codes the user has left.
type RecoveryCodeUsed[U any] struct {
	User      U
	Remaining int
}
