# Upgrade guide

Each section of this guide covers one minor version of Laravel for Go and lists the changes to make to your application when you upgrade to it.

Until 1.0, a new minor version, such as v0.2.0, may change the framework's public API. `go get -u` moves your application to the newest minor version, so read that version's section before you run it. Patch releases, such as v0.1.1, never require changes to your application.

To upgrade, run `go get go.laravel.com@latest`, then work through the section for the new version. Each change says how likely it is to affect your application.

## Upgrading to v0.2.0 from v0.1

### Your user type implements `auth.Authenticatable`

**Likelihood of impact: high.** Every application with authentication changes.

Authentication no longer reads your user type's `ID`, `Password`, `RememberToken`, `Email`, and `EmailVerifiedAt` fields by name. Your user type implements `auth.Authenticatable` instead, and `auth.MustVerifyEmail` if it uses [email verification](docs/verification.md). The compiler now checks these methods wherever authentication logs a user in, so a user type that lacks one stops the build rather than panicking at the first login. `auth.RequireVerifiedEmail` is the exception: it checks for `auth.MustVerifyEmail` when a logged-in user reaches it, and panics if the type lacks it.

Add these methods to `models/user.go`, and import `strconv`:

```go
func (u User) AuthIdentifier() string {
	return strconv.FormatInt(u.ID, 10)
}

func (u User) AuthPassword() string {
	return u.Password
}

func (u User) AuthRememberToken() string {
	if u.RememberToken == nil {
		return ""
	}

	return *u.RememberToken
}

func (u User) WithAuthRememberToken(token string) User {
	u.RememberToken = &token

	return u
}

func (u User) HasVerifiedEmail() bool {
	return u.EmailVerifiedAt != nil
}

func (u User) EmailForVerification() string {
	return u.Email
}
```

Keep the value receivers. A pointer receiver doesn't satisfy the interface. If your `Password` is a `*string`, as it is for [social login](docs/social-login.md), return `""` when it's nil.

`AuthIdentifier` must return the same text for an ID as before, `fmt.Sprint` of the `ID` field, or existing sessions and remember cookies stop matching their users. `strconv.FormatInt` gives that text for an `int64` ID.

Laravel also no longer recognizes an `EmailVerified` bool field, or an `EmailVerifiedAt` of type `time.Time` or `sql.NullTime`. Whatever your fields are, `HasVerifiedEmail` now decides.
