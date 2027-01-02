package auth

import (
	"slices"

	"go.laravel.com/internal/apispec"
)

type apiSecurityProvider interface {
	apiSecurity() apispec.SecurityInfo
}

func (m apiGuard[U]) apiSecurity() apispec.SecurityInfo {
	return apispec.SecurityInfo{
		Tokens:  m.tokens,
		Session: len(m.cookies) > 0,
	}
}

func (m RequestGuard[U]) apiSecurity() apispec.SecurityInfo {
	return apispec.SecurityInfo{
		CustomGuard: true,
		Required:    !m.optional,
		Session:     m.session,
	}
}

func (m requireScopes) apiSecurity() apispec.SecurityInfo {
	return apispec.SecurityInfo{
		Required: true,
		Scopes:   slices.Clone(m.names),
		AnyScope: m.any,
	}
}

func (Authenticate) apiSecurity() apispec.SecurityInfo {
	return apispec.SecurityInfo{Required: true}
}

func init() {
	apispec.InspectAuthMiddleware = func(mw any) (apispec.SecurityInfo, bool) {
		p, ok := mw.(apiSecurityProvider)
		if !ok {
			return apispec.SecurityInfo{}, false
		}
		return p.apiSecurity(), true
	}
}
