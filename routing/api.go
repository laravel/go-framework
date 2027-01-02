package routing

import (
	"reflect"

	"go.laravel.com/internal/apispec"
)

func init() {
	apispec.AttachRoute = func(route any, meta any) {
		route.(*Route).apiMeta = meta
	}
	apispec.StripRequiredAuth = func(route any) {
		r := route.(*Route)
		if apispec.InspectAuthMiddleware == nil {
			return
		}
		for _, mw := range r.middleware {
			if info, ok := apispec.InspectAuthMiddleware(mw); ok && info.Required {
				r.without = append(r.without, mw)
			}
		}
	}
	apispec.CollectRoutes = func(router any) []apispec.RouteInfo {
		rt := router.(*Router)
		out := make([]apispec.RouteInfo, 0, len(rt.table.routes))
		for _, r := range rt.table.routes {
			stack := r.stack()
			mws := make([]any, len(stack))
			for i, mw := range stack {
				mws[i] = mw
			}
			var wheres map[string]apispec.ConstraintSchema
			for name, fn := range r.wheres {
				if hint, ok := constraintSchema(fn); ok {
					if wheres == nil {
						wheres = map[string]apispec.ConstraintSchema{}
					}
					wheres[name] = hint
				}
			}
			out = append(out, apispec.RouteInfo{
				Name:       r.name,
				URI:        r.uri,
				Domain:     r.domain,
				Methods:    r.answered(),
				Handler:    r.action,
				Fields:     fields(r.uri),
				Wheres:     wheres,
				Middleware: mws,
				Meta:       r.apiMeta,
			})
		}
		return out
	}
}

var (
	numberPC       = reflect.ValueOf(Number).Pointer()
	alphaPC        = reflect.ValueOf(Alpha).Pointer()
	alphaNumericPC = reflect.ValueOf(AlphaNumeric).Pointer()
	uuidPC         = reflect.ValueOf(UUID).Pointer()
	ulidPC         = reflect.ValueOf(ULID).Pointer()
)

func constraintSchema(fn Constraint) (apispec.ConstraintSchema, bool) {
	if fn == nil {
		return apispec.ConstraintSchema{}, false
	}
	switch reflect.ValueOf(fn).Pointer() {
	case numberPC:
		return apispec.ConstraintSchema{Type: "string", Pattern: `^[0-9]+$`}, true
	case alphaPC:
		return apispec.ConstraintSchema{Type: "string", Pattern: `^[A-Za-z]+$`}, true
	case alphaNumericPC:
		return apispec.ConstraintSchema{Type: "string", Pattern: `^[A-Za-z0-9]+$`}, true
	case uuidPC:
		return apispec.ConstraintSchema{Type: "string", Format: "uuid"}, true
	case ulidPC:
		return apispec.ConstraintSchema{Type: "string", Pattern: `^[0-7][0-9A-HJKMNP-TV-Za-hjkmnp-tv-z]{25}$`}, true
	default:
		return apispec.ConstraintSchema{}, false
	}
}
