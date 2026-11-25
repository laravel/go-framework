package middleware

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/web"
)

// TrustHosts rejects a request whose Host header names a host the
// application doesn't serve, with a 400. Without it, a forged Host header
// ends up in the URLs the application generates, such as the link in a
// password reset email.
//
// Hosts aren't checked in the local and testing environments.
type TrustHosts struct {
	// Hosts are the hosts to trust: "example.com" is that host,
	// "*.example.com" is any of its subdomains, and "*" is every host.
	// Empty trusts the host of APP_URL and its subdomains.
	Hosts []string
}

func (m TrustHosts) Handle(r *web.Request, next web.Next) *web.Response {
	cfg := config.From(r)
	if cfg.App.Env == config.Local || cfg.App.Env == config.Testing {
		return next(r)
	}

	host := strings.ToLower(r.Hostname())
	if !m.trusts(host, cfg.App.URL) {
		return web.Abortf(http.StatusBadRequest, "The host `%s` isn't trusted.", host)
	}

	return next(r)
}

func (m TrustHosts) trusts(host, appURL string) bool {
	patterns := m.Hosts
	if len(patterns) == 0 {
		app := appHost(appURL)
		patterns = []string{app, "*." + app}
	}

	return slices.ContainsFunc(patterns, func(pattern string) bool {
		pattern = strings.ToLower(pattern)
		if parent, ok := strings.CutPrefix(pattern, "*."); ok {
			return isSubdomain(host, parent)
		}

		return pattern == "*" || pattern == host
	})
}

func appHost(appURL string) string {
	parsed, err := url.Parse(appURL)
	if err != nil {
		return ""
	}

	return parsed.Hostname()
}

func isSubdomain(host, parent string) bool {
	subdomain, ok := strings.CutSuffix(host, "."+parent)

	return ok && subdomain != "" && parent != ""
}
