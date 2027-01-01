// Package apispec connects package api with routing, web, validation, model,
// and auth without introducing import cycles or exposing framework-only hooks
// on public types.
package apispec

import (
	"context"
	"reflect"
)

// ConstraintSchema describes OpenAPI schema hints inferred from a routing
// parameter constraint such as routing.Number or routing.UUID.
type ConstraintSchema struct {
	Type    string
	Format  string
	Pattern string
	Enum    []string
}

// RouteInfo holds the resolved metadata of a single registered route needed to
// generate an OpenAPI operation.
type RouteInfo struct {
	Name       string
	URI        string
	Domain     string
	Methods    []string
	Handler    string
	Fields     map[string]string
	Wheres     map[string]ConstraintSchema
	Middleware []any
	Meta       any
}

// SecurityInfo summarizes authentication requirements extracted from a single
// middleware value in a route's resolved stack.
type SecurityInfo struct {
	Tokens      bool
	Session     bool
	Required    bool
	CustomGuard bool
	Scopes      []string
	AnyScope    bool
}

// FieldRuleSpec pairs a validation field pattern (such as "title" or "tags.*")
// with its declared rules.
type FieldRuleSpec struct {
	Pattern string
	Rules   []any
}

// RuleConstraint describes JSON Schema constraints extracted from a single
// built-in validation rule.
type RuleConstraint struct {
	Kind      string
	HasMin    bool
	Min       float64
	HasMax    bool
	Max       float64
	HasStep   bool
	Step      float64
	Pattern   string
	Enum      []any
	MinInt    int
	MaxInt    int
	HasMinInt bool
	HasMaxInt bool
}

// ColumnInfo describes one column field on a model struct.
type ColumnInfo struct {
	Name       string
	FieldName  string
	Index      []int
	Type       reflect.Type
	PrimaryKey bool
}

// RelationInfo describes one relationship field on a model struct.
type RelationInfo struct {
	Name        string
	FieldName   string
	Kind        string
	Index       []int
	Type        reflect.Type
	RelatedType reflect.Type
	Many        bool
	MorphTo     bool
}

// ModelInfo describes a reflected model schema for resource validation,
// query filtering, sorting, relationship loading, and path-parameter schemas.
type ModelInfo struct {
	Name           string
	Table          string
	RouteParameter string
	RouteKeyColumn string
	Columns        []ColumnInfo
	Relations      []RelationInfo
}

// Column looks up a column by its database column name.
func (m ModelInfo) Column(name string) (ColumnInfo, bool) {
	for _, c := range m.Columns {
		if c.Name == name {
			return c, true
		}
	}

	return ColumnInfo{}, false
}

// Relation looks up a relationship by its snake_case name.
func (m ModelInfo) Relation(name string) (RelationInfo, bool) {
	for _, r := range m.Relations {
		if r.Name == name {
			return r, true
		}
	}

	return RelationInfo{}, false
}

// AppInfo holds the resolved application metadata needed to build an OpenAPI
// document.
type AppInfo struct {
	Router        any
	Config        any
	BaseURL       string
	AppName       string
	SessionCookie string
}

// Hooks installed by sibling framework packages in their init functions.
var (
	// AttachRoute stores API endpoint metadata on a *routing.Route.
	AttachRoute func(route any, meta any)
	// StripRequiredAuth excludes any required authentication middleware on a
	// *routing.Route when the route is marked public.
	StripRequiredAuth func(route any)
	// CollectRoutes returns all registered routes (excluding fallbacks) from a *routing.Router.
	CollectRoutes func(router any) []RouteInfo
	// BindStrictQuery decodes and validates query parameters strictly into dst,
	// returning a 400 *web.Error wrapping *web.InputError on any failure.
	BindStrictQuery func(req any, dst any) error
	// InspectRules returns field rule specs from a validation.Rules value.
	InspectRules func(rules any) []FieldRuleSpec
	// InspectRule extracts JSON Schema constraint metadata from a validation.Rule.
	InspectRule func(rule any) (RuleConstraint, bool)
	// InspectAuthMiddleware extracts authentication metadata from a web.Middleware.
	InspectAuthMiddleware func(mw any) (SecurityInfo, bool)
	// ModelInfoOf returns reflected schema info for a model struct type.
	ModelInfoOf func(t reflect.Type) (ModelInfo, bool)
	// ParseColumnValue parses a query string filter value into a column's Go type.
	ParseColumnValue func(t reflect.Type, text string) (any, bool)
	// WithRelationLimit attaches an eager load with a per-parent row limit to a
	// *model.Builder[M], returning the derived *model.Builder[M].
	WithRelationLimit func(builder any, relation string, limit int) any
	// LoadRelationLimit eager-loads relation onto modelPtr with a per-parent
	// row limit.
	LoadRelationLimit func(ctx context.Context, modelPtr any, relation string, limit int) error
	// LoadRelationWhere eager-loads relation onto modelPtr with a constrained
	// builder callback and optional per-parent row limit.
	LoadRelationWhere func(ctx context.Context, modelPtr any, relation string, builderType reflect.Type, apply func(builder any) any, limit int) error
	// AppContext extracts application metadata from a context carrying an
	// application scope.
	AppContext func(ctx context.Context) (AppInfo, bool)
	// BuildDocument builds an *api.Document using the full AppInfo (including
	// session cookie name).
	BuildDocument func(info AppInfo) (any, error)
)
