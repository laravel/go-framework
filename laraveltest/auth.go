package laraveltest

import (
	"context"
	"slices"

	"go.laravel.com/auth"
	"go.laravel.com/auth/social"
	"go.laravel.com/webtest"
)

// ActingAs returns a client whose requests are sent as user, logged in
// without a password, a session, or the route's request guard:
//
//	client.ActingAs(&user).Get("/dashboard").AssertOK()
//
// It shares its cookies with c. On routes that run auth.Session, the
// session's operations still work, so the user can log out. Its Context
// logs the user in too, for code that a test calls itself:
//
//	err := billing.ChargeCart(client.ActingAs(&user).Context())
func (c *Client) ActingAs[U any](user *U) *Client {
	return c.WithContext(func(ctx context.Context) context.Context {
		return auth.WithUser(ctx, user)
	})
}

// FakeSocial returns a client whose logins with provider skip the provider,
// as social.Fake describes: the redirect goes to
// https://social.fake/{provider}/authorize, and the callback's social.User
// returns profile.
//
//	google := client.FakeSocial(social.Google, &social.Profile{ID: "google-123", Email: "taylor@laravel.com", EmailVerified: true})
//	google.Get("/auth/google/callback").AssertRedirect("/dashboard")
//
// It shares its cookies with c.
func (c *Client) FakeSocial(provider social.Provider, profile *social.Profile) *Client {
	return c.WithContext(func(ctx context.Context) context.Context {
		return social.Fake(ctx, provider, profile)
	})
}

// FakeSocialDenied returns a client whose logins with provider skip the
// provider, and whose callback's social.User fails with social.ErrDenied, as
// when the user cancels. It shares its cookies with c.
func (c *Client) FakeSocialDenied(provider social.Provider) *Client {
	return c.WithContext(func(ctx context.Context) context.Context {
		return social.FakeDenied(ctx, provider)
	})
}

// WithHeader returns a client that sends the header with every request, as
// webtest.Client.WithHeader does, and keeps c's application, so the chain
// may go on to ActingAs or Travel. It shares its cookies with c.
func (c *Client) WithHeader(key, value string) *Client {
	return c.with(c.Client.WithHeader(key, value))
}

// WithToken returns a client that sends token as a bearer token, as
// webtest.Client.WithToken does. It shares its cookies with c.
func (c *Client) WithToken(token string) *Client {
	return c.with(c.Client.WithToken(token))
}

// From returns a client whose requests came from page, as
// webtest.Client.From does. It shares its cookies with c.
func (c *Client) From(page string) *Client {
	return c.with(c.Client.From(page))
}

// WithIP returns a client whose requests come from ip, as
// webtest.Client.WithIP does. It shares its cookies with c.
func (c *Client) WithIP(ip string) *Client {
	return c.with(c.Client.WithIP(ip))
}

// WithCookie returns a client that sends the cookie with every request, as
// webtest.Client.WithCookie does. It shares its cookies with c.
func (c *Client) WithCookie(name, value string) *Client {
	return c.with(c.Client.WithCookie(name, value))
}

// WithoutRedirects returns a client that returns a redirect as it is,
// rather than following it, as webtest.Client.WithoutRedirects does. It
// shares its cookies with c.
func (c *Client) WithoutRedirects() *Client {
	return c.with(c.Client.WithoutRedirects())
}

// WithContext returns a client that changes each request's context with
// change, as webtest.Client.WithContext does, and changes its own
// [Client.Context] the same way, so code the test calls itself sees the
// change too. It shares its cookies with c.
func (c *Client) WithContext(change func(ctx context.Context) context.Context) *Client {
	clone := *c
	clone.Client = c.Client.WithContext(change)
	clone.contexts = append(slices.Clip(c.contexts), change)

	return &clone
}

// with returns a copy of c that sends its requests with client.
func (c *Client) with(client *webtest.Client) *Client {
	clone := *c
	clone.Client = client

	return &clone
}

// NewBrowser returns a client of the same application with an empty
// cookie jar of its own, as a second browser has, so one test can follow two
// visitors, or one user logged in on two devices:
//
//	client.Post("/login", form)
//	phone := client.NewBrowser()
//	phone.Post("/login", form)
//
// It shares c's application, so its database, clock, and fakes, but none
// of c's cookies, headers, or ActingAs user.
func (c *Client) NewBrowser() *Client {
	clone := *c
	clone.Client = c.Client.NewBrowser()
	clone.contexts = nil

	return &clone
}
