package laraveltest

import (
	"time"

	"go.laravel.com/urls"
)

// Route returns the URL for the named route formatted with params, failing the
// test if the route does not exist or its parameters cannot be formatted:
//
//	client.Get(client.Route("posts.show", "post", post)).AssertOK()
func (c *Client) Route(name string, params ...any) string {
	c.t.Helper()

	link, err := urls.Route(c.Context(), name, params...)
	if err != nil {
		c.t.Fatalf("laraveltest: building route %q failed: %v", name, err)
	}

	return link
}

// SignedRoute returns a signed URL for the named route formatted with params,
// failing the test if the route cannot be built or signed:
//
//	client.Get(client.SignedRoute("unsubscribe", "user", user.ID)).AssertOK()
func (c *Client) SignedRoute(name string, params ...any) string {
	c.t.Helper()

	link, err := urls.SignedRoute(c.Context(), name, params...)
	if err != nil {
		c.t.Fatalf("laraveltest: building signed route %q failed: %v", name, err)
	}

	return link
}

// TemporarySignedRoute returns a time-limited signed URL for the named route
// that expires after lifetime, failing the test if the route cannot be built
// or signed:
//
//	client.Get(client.TemporarySignedRoute("invitations.accept", time.Hour, "invite", invite)).AssertOK()
func (c *Client) TemporarySignedRoute(name string, lifetime time.Duration, params ...any) string {
	c.t.Helper()

	link, err := urls.TemporarySignedRoute(c.Context(), name, lifetime, params...)
	if err != nil {
		c.t.Fatalf("laraveltest: building temporary signed route %q failed: %v", name, err)
	}

	return link
}
