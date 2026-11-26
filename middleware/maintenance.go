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

// PreventRequestsDuringMaintenance responds with 503 Service Unavailable while
// the application is in maintenance mode (enabled by the down command and
// disabled by the up command). It runs as global middleware so requests stop
// before any route middleware or handler executes.
//
// While maintenance mode is active, requests still pass through in two cases:
//
//   - The request path matches an entry in Except or a path passed to the down
//     command.
//   - The request carries a valid maintenance bypass cookie. Visiting the
//     secret path passed to down (such as /my-secret) sets that cookie for 12
//     hours and redirects to "/".
//
// Responses include any Retry-After and Refresh headers configured via down.
// The down command's --redirect flag redirects blocked requests to a single
// path, and --render returns a prerendered HTML view in place of the default
// error page.
type PreventRequestsDuringMaintenance struct {
	// Except lists path patterns that remain reachable during maintenance
	// mode, where "*" matches any characters, such as "webhooks/*".
	Except []string
}

// Handle checks whether maintenance mode is active and either forwards r to
// next, issues a bypass cookie redirect, or returns the maintenance response.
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
