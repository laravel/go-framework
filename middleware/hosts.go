package middleware

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/web"
)

// TrustHosts rejects requests whose Host header does not match an allowed host
// with a 400 Bad Request response. Without TrustHosts, a forged Host header
// can poison generated URLs, such as password-reset links.
//
// Host checks are skipped in the local and testing environments.
type TrustHosts struct {
	// Hosts lists trusted host patterns: "example.com" matches that exact
	// host, "*.example.com" matches any subdomain, and "*" matches every host.
	// When empty, TrustHosts trusts the host in APP_URL and its subdomains.
	Hosts []string
}

// Handle checks r's Host header against m.Hosts in non-local, non-testing
// environments and aborts with 400 Bad Request if untrusted.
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
