package passkeys

import "context"

type fakeKey struct{}

type fake struct {
	user any
	err  error
}

// Fake returns a copy of ctx that short-circuits passkey ceremonies in tests,
// without a browser or authenticator. [Login] returns user, [Confirm]
// succeeds and records the confirmation, and [Register] saves a passkey with
// a random credential ID that can't log in. The options functions work as
// usual. Pass it to the test client:
//
//	client.WithContext(func(ctx context.Context) context.Context {
//		return passkeys.Fake(ctx, &user)
//	}).PostJSON("/passkeys/login", map[string]any{}).AssertRedirect("/dashboard")
//
// To run real ceremonies in tests, use the software authenticator in
// passkeystest instead.
func Fake[U User](ctx context.Context, user *U) context.Context {
	return context.WithValue(ctx, fakeKey{}, fake{user: user})
}

// FakeFailed returns a copy of ctx in which [Login], [Confirm], and
// [Register] fail with [ErrInvalid], as when an authenticator's response
// doesn't verify.
func FakeFailed(ctx context.Context) context.Context {
	return context.WithValue(ctx, fakeKey{}, fake{err: ErrInvalid})
}

func fakeOf(ctx context.Context) (fake, bool) {
	outcome, ok := ctx.Value(fakeKey{}).(fake)

	return outcome, ok
}
