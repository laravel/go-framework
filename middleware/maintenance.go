package middleware

import (
	"net/http"
	"strconv"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/date"
	"go.laravel.com/internal/maintenance"
	"go.laravel.com/web"
)

// PreventRequestsDuringMaintenance answers every request with a 503 while
// the application is down for maintenance, which the down command starts
// and the up command ends. It runs as global middleware, so a request
// stops before any route's middleware or handler runs.
//
// While the application is down, these requests still get through:
//
//   - A request whose path matches one of Except or of the paths the down
//     command excepted.
//   - A visitor with the bypass cookie. Visiting the secret that down was
//     given, as in /my-secret, sets the cookie for 12 hours and redirects
//     home.
//
// The response carries the Retry-After and Refresh headers down was given.
// down's --redirect sends every other request to one path, and --render
// answers with a view that down rendered in place of the error page.
type PreventRequestsDuringMaintenance struct {
	// Except are the paths that keep answering while the application is
	// down, where * stands for any text, such as webhooks/*.
	Except []string
}

func (m PreventRequestsDuringMaintenance) Handle(r *web.Request, next web.Next) *web.Response {
	mode, err := maintenance.Read(maintenance.Path(config.From(r).App.StoragePath()))
	if mode == nil {
		return next(r)
	}
	if err != nil {
		// A down file that can't be read still means down.
		r.Report(err)
	}

	path := strings.Trim(r.URL.Path, "/")
	now := date.Now(r)
	if mode.Secret != "" && path == strings.Trim(mode.Secret, "/") {
		return web.Redirect("/").WithCookie(maintenance.BypassCookie(mode.Secret, now.Add(maintenance.BypassLifetime)))
	}
	if mode.Secret != "" {
		if c, err := r.Cookie(maintenance.CookieName); err == nil && maintenance.ValidBypass(c.Value, mode.Secret, now) {
			return next(r)
		}
	}
	if r.Is(m.Except...) || r.Is(mode.Except...) {
		return next(r)
	}

	if mode.Redirect != "" && path != strings.Trim(mode.Redirect, "/") {
		return web.Redirect("/" + strings.TrimLeft(mode.Redirect, "/"))
	}

	status := mode.Status
	if status == 0 {
		status = http.StatusServiceUnavailable
	}
	header := http.Header{}
	if mode.Retry > 0 {
		header.Set("Retry-After", strconv.Itoa(mode.Retry))
	}
	if mode.Refresh > 0 {
		header.Set("Refresh", strconv.Itoa(mode.Refresh))
	}

	if mode.Template != "" {
		res := web.HTML(mode.Template).WithStatus(status)
		for key, values := range header {
			res.Header[key] = values
		}

		return res
	}

	return web.Fail(&web.Error{Status: status, Header: header})
}
