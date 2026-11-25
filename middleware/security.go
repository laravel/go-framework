package middleware

import "go.laravel.com/web"

// SecurityHeaders adds two security headers to every response:
//
//   - X-Frame-Options: SAMEORIGIN, so only the application's own pages may
//     show its pages in a frame, which stops another site from hiding them
//     inside its own to trick visitors into clicking.
//   - X-Content-Type-Options: nosniff, so browsers use the Content-Type the
//     response sends instead of guessing one, which stops an uploaded file
//     from running as a script.
//
// It runs as global middleware, so error pages and files from the public
// directory carry the headers too. A header that the response already has
// keeps its value.
//
// Global middleware runs before routing, so a route can't skip it. To let
// other sites frame one page, such as an embeddable widget, move
// SecurityHeaders into the web group and exclude it from that route:
//
//	m.Remove(middleware.SecurityHeaders{})
//	m.Web.Prepend(middleware.SecurityHeaders{})
//
//	route.Get("/widget", widget.Show).Without(middleware.SecurityHeaders{})
type SecurityHeaders struct{}

func (SecurityHeaders) Handle(r *web.Request, next web.Next) *web.Response {
	res := next(r)
	for key, value := range map[string]string{"X-Frame-Options": "SAMEORIGIN", "X-Content-Type-Options": "nosniff"} {
		if res.Header.Get(key) == "" {
			res.Header.Set(key, value)
		}
	}

	return res
}
