package api

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"html"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/internal/apispec"
	"go.laravel.com/internal/dot"
	"go.laravel.com/internal/routepattern"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/str"
	"go.laravel.com/web"
)

// Document is a generated OpenAPI 3.1.2 specification for an application's API.
type Document struct {
	OpenAPI    string                    `json:"openapi"`
	Info       Info                      `json:"info"`
	Servers    []Server                  `json:"servers,omitempty"`
	Tags       []Tag                     `json:"tags,omitempty"`
	Paths      map[string]map[string]any `json:"paths"`
	Components *Components               `json:"components,omitempty"`
}

// Info holds the OpenAPI info object.
type Info struct {
	Title       string `json:"title"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
}

// Tag holds an OpenAPI tag definition.
type Tag struct {
	Name string `json:"name"`
}

// Components holds reusable OpenAPI schemas and security schemes.
type Components struct {
	Schemas         map[string]map[string]any `json:"schemas,omitempty"`
	SecuritySchemes map[string]map[string]any `json:"securitySchemes,omitempty"`
}

// JSON marshals doc into formatted, deterministic OpenAPI 3.1.2 JSON.
func (d *Document) JSON() ([]byte, error) {
	return json.Marshal(d, json.Deterministic(true), jsontext.WithIndent("  "))
}

func init() {
	apispec.BuildDocument = func(info apispec.AppInfo) (any, error) {
		return buildDocument(info.Router.(*routing.Router), info.Config.(Config), info.BaseURL, info.AppName, info.SessionCookie)
	}
}

// DocumentFor builds the OpenAPI 3.1.2 [Document] for the Laravel application
// carried by ctx (such as a request or test client context).
func DocumentFor(ctx context.Context) (*Document, error) {
	if apispec.AppContext == nil {
		return nil, errors.New("api: application context hook is not initialized")
	}
	info, ok := apispec.AppContext(ctx)
	if !ok {
		return nil, errors.New("api: context does not carry a Laravel application scope")
	}
	return buildDocument(info.Router.(*routing.Router), info.Config.(Config), info.BaseURL, info.AppName, info.SessionCookie)
}

// Build generates and validates an OpenAPI 3.1.2 [Document] from every
// endpoint registered on router through package api. It validates resource
// tags, duplicate operation IDs, and every attached request example.
func Build(router *routing.Router, cfg Config, baseURL, appName string) (*Document, error) {
	return buildDocument(router, cfg, baseURL, appName, "")
}

func buildDocument(router *routing.Router, cfg Config, baseURL, appName, sessionCookie string) (*Document, error) {
	if apispec.CollectRoutes == nil {
		return nil, errors.New("api: routing hook is not initialized")
	}

	reg := newSchemaRegistry()
	secSchemes := map[string]map[string]any{}
	paths := map[string]map[string]any{}
	seenOpIDs := map[string]string{}
	var tagNames []string
	var problems []error

	routes := apispec.CollectRoutes(router)
	for _, r := range routes {
		meta, ok := r.Meta.(*endpointMeta)
		if !ok || meta == nil {
			continue
		}

		variants := expandOpenAPIPaths(r.URI)
		methods := openAPIMethods(r.Methods)
		if len(meta.examples) > 0 && !routeAcceptsBody(meta, methods) {
			opID := operationIDFor(r, meta, variants[0], methods[0], len(methods) > 1, 0, len(variants) > 1)
			problems = append(problems, fmt.Errorf("api: endpoint %q declares request example %q, but the endpoint has no request body", opID, meta.examples[0].name))
			continue
		}

		for vi, variant := range variants {
			for _, method := range methods {
				opID := operationIDFor(r, meta, variant, method, len(methods) > 1, vi, len(variants) > 1)
				if prev, dup := seenOpIDs[opID]; dup {
					problems = append(problems, fmt.Errorf("api: duplicate operationId %q on %s %s (already used by %s)", opID, strings.ToUpper(method), variant.path, prev))
					continue
				}
				seenOpIDs[opID] = strings.ToUpper(method) + " " + variant.path

				op, err := buildOperation(r, meta, method, opID, variant.params, sessionCookie, reg, secSchemes)
				if err != nil {
					problems = append(problems, err)
					continue
				}

				for _, tag := range effectiveTags(meta) {
					if !slices.Contains(tagNames, tag) {
						tagNames = append(tagNames, tag)
					}
				}

				if paths[variant.path] == nil {
					paths[variant.path] = map[string]any{}
				}
				paths[variant.path][method] = op
			}
		}
	}

	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}

	servers := slices.Clone(cfg.Servers)
	if len(servers) == 0 && baseURL != "" {
		servers = []Server{{URL: strings.TrimRight(baseURL, "/")}}
	}

	tags := make([]Tag, len(tagNames))
	for i, name := range tagNames {
		tags[i] = Tag{Name: name}
	}

	doc := &Document{
		OpenAPI: "3.1.2",
		Info: Info{
			Title:       cmp.Or(cfg.Title, appName, "API"),
			Version:     cmp.Or(cfg.Version, "1.0.0"),
			Description: cfg.Description,
		},
		Servers: servers,
		Tags:    tags,
		Paths:   paths,
	}

	if len(reg.schemas) > 0 || len(secSchemes) > 0 {
		doc.Components = &Components{
			Schemas:         reg.schemas,
			SecuritySchemes: secSchemes,
		}
	}

	return doc, nil
}

// HasEndpoints reports whether router has any API endpoints registered through
// package api.
func HasEndpoints(router *routing.Router) bool {
	if apispec.CollectRoutes == nil || router == nil {
		return false
	}
	for _, r := range apispec.CollectRoutes(router) {
		if meta, ok := r.Meta.(*endpointMeta); ok && meta != nil {
			return true
		}
	}
	return false
}

// DocsHTML renders a self-contained Scalar interactive API documentation page
// pointing at specURL.
func DocsHTML(title, specURL string) string {
	escapedTitle := html.EscapeString(cmp.Or(title, "API Reference"))
	escapedSpec := html.EscapeString(specURL)
	return `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>` + escapedTitle + `</title>
</head>
<body>
  <script id="api-reference" data-url="` + escapedSpec + `"></script>
  <script src="https://cdn.jsdelivr.net/npm/@scalar/api-reference"></script>
</body>
</html>
`
}

// DocsHandler returns a [web.Handler] serving Scalar HTML for specURL.
func DocsHandler(title, specURL string) web.Handler {
	page := DocsHTML(title, specURL)
	return func(*web.Request) *web.Response {
		return web.HTML(page)
	}
}

// SpecHandler returns a [web.Handler] serving the live OpenAPI 3.1.2 JSON
// document built from router and cfg.
func SpecHandler(router *routing.Router, cfg Config, baseURL, appName string) web.Handler {
	return func(r *web.Request) *web.Response {
		var (
			doc *Document
			err error
		)
		if apispec.AppContext != nil {
			if info, ok := apispec.AppContext(r.Context()); ok {
				doc, err = buildDocument(router, cfg, baseURL, appName, info.SessionCookie)
			}
		}
		if doc == nil && err == nil {
			doc, err = Build(router, cfg, baseURL, appName)
		}
		if err != nil {
			return web.Fail(err)
		}
		raw, err := doc.JSON()
		if err != nil {
			return web.Fail(err)
		}
		return &web.Response{
			Status: http.StatusOK,
			Header: http.Header{"Content-Type": {"application/json; charset=utf-8"}},
			Body:   raw,
		}
	}
}

type pathParam struct {
	name     string
	field    string
	optional bool
}

type openAPIPathVariant struct {
	path    string
	params  []pathParam
	omitted []string
}

func expandOpenAPIPaths(uri string) []openAPIPathVariant {
	if uri == "" || uri == "/" {
		return []openAPIPathVariant{{path: "/"}}
	}
	segments := strings.Split(strings.TrimPrefix(uri, "/"), "/")
	out := make([]string, len(segments))
	segParams := make([]*pathParam, len(segments))
	required := len(segments)
	for i, seg := range segments {
		name, field, kind, err := routepattern.Parse(seg)
		if err != nil || kind == routepattern.Literal {
			out[i] = seg
			continue
		}
		out[i] = "{" + name + "}"
		if kind == routepattern.Optional {
			required = min(required, i)
		}
		pp := pathParam{
			name:     name,
			field:    field,
			optional: kind == routepattern.Optional,
		}
		segParams[i] = &pp
	}

	var variants []openAPIPathVariant
	for n := len(segments); n >= max(required, 1); n-- {
		var params []pathParam
		for i := range n {
			if segParams[i] != nil {
				params = append(params, *segParams[i])
			}
		}
		var omitted []string
		for i := n; i < len(segments); i++ {
			if segParams[i] != nil {
				omitted = append(omitted, segParams[i].name)
			}
		}
		variants = append(variants, openAPIPathVariant{
			path:    "/" + strings.Join(out[:n], "/"),
			params:  params,
			omitted: omitted,
		})
	}
	if required == 0 {
		var omitted []string
		for i := range segments {
			if segParams[i] != nil {
				omitted = append(omitted, segParams[i].name)
			}
		}
		variants = append(variants, openAPIPathVariant{path: "/", omitted: omitted})
	}
	return variants
}

func openAPIMethods(methods []string) []string {
	if len(methods) == 0 {
		return []string{"get"}
	}
	hasGet := false
	for _, m := range methods {
		if strings.EqualFold(m, http.MethodGet) {
			hasGet = true
			break
		}
	}
	var out []string
	for _, m := range methods {
		lower := strings.ToLower(m)
		if lower == "head" && hasGet {
			continue
		}
		if !slices.Contains(out, lower) {
			out = append(out, lower)
		}
	}
	return out
}

func effectiveInputKind(kind inputKind, method string) inputKind {
	if kind == inputBody {
		switch strings.ToUpper(method) {
		case http.MethodGet, http.MethodHead, http.MethodDelete:
			return inputQueryStruct
		}
	}
	return kind
}

func routeAcceptsBody(meta *endpointMeta, methods []string) bool {
	if meta.inputType == nil {
		return false
	}
	for _, method := range methods {
		if effectiveInputKind(meta.inputKind, method) == inputBody {
			return true
		}
	}
	return false
}

func handlerPackageAndAction(handlerName string) (pkg, action string, ok bool) {
	if handlerName == "" || strings.Contains(handlerName, ".func") {
		return "", "", false
	}
	seg := handlerName
	if i := strings.LastIndex(seg, "/"); i >= 0 {
		seg = seg[i+1:]
	}
	pkg, rest, found := strings.Cut(seg, ".")
	if !found || pkg == "" || pkg == "main" || strings.HasSuffix(pkg, "_test") {
		return "", "", false
	}
	action = rest
	if i := strings.LastIndex(action, "."); i >= 0 {
		action = action[i+1:]
	}
	if action == "" {
		return "", "", false
	}
	return pkg, action, true
}

func effectiveTags(meta *endpointMeta) []string {
	if len(meta.tags) > 0 {
		return slices.Clone(meta.tags)
	}
	if pkg, _, ok := handlerPackageAndAction(meta.handlerName); ok {
		return []string{str.Headline(pkg)}
	}
	return nil
}

func operationIDFor(r apispec.RouteInfo, meta *endpointMeta, variant openAPIPathVariant, method string, multiMethod bool, variantIndex int, multiVariant bool) string {
	base := meta.operationID
	if base == "" {
		base = r.Name
	}
	if base == "" {
		if pkg, action, ok := handlerPackageAndAction(meta.handlerName); ok {
			singular := str.Studly(str.Singular(pkg))
			switch strings.ToLower(action) {
			case "index":
				base = "list" + str.Studly(pkg)
			case "show":
				base = "get" + singular
			case "store":
				base = "create" + singular
			case "update":
				base = "update" + singular
			case "destroy":
				base = "delete" + singular
			default:
				base = str.Camel(action)
			}
		}
	}
	if base != "" {
		id := base
		if multiVariant && variantIndex > 0 {
			if len(variant.omitted) > 0 {
				id += ".without_" + strings.Join(variant.omitted, "_")
			} else {
				id += fmt.Sprintf(".variant_%d", variantIndex)
			}
		}
		if multiMethod {
			id += "." + method
		}
		return id
	}

	// Derive from HTTP method + URI segments, e.g. get_api_v1_projects_by_project
	var parts []string
	parts = append(parts, method)
	for seg := range strings.SplitSeq(strings.Trim(variant.path, "/"), "/") {
		if seg == "" {
			continue
		}
		name, _, kind, err := routepattern.Parse(seg)
		if err == nil && kind != routepattern.Literal {
			parts = append(parts, "by", name)
		} else {
			parts = append(parts, sanitizeComponentName(seg))
		}
	}
	return strings.Join(parts, "_")
}

func buildOperation(
	r apispec.RouteInfo,
	meta *endpointMeta,
	method string,
	opID string,
	pathParams []pathParam,
	sessionCookie string,
	reg *schemaRegistry,
	secSchemes map[string]map[string]any,
) (map[string]any, error) {
	op := map[string]any{
		"operationId": opID,
	}
	if meta.summary != "" {
		op["summary"] = meta.summary
	}
	description := meta.description
	if tags := effectiveTags(meta); len(tags) > 0 {
		op["tags"] = tags
	}
	if meta.deprecated {
		op["deprecated"] = true
	}

	// Infer the endpoint's model (if its output or query references a model-backed resource).
	inferredModel := inferEndpointModel(meta)

	// Parameters: path params + query params.
	var params []map[string]any
	for _, pp := range pathParams {
		p, err := buildPathParameter(pp, r, meta, inferredModel, reg)
		if err != nil {
			return nil, err
		}
		params = append(params, p)
	}

	inKind := effectiveInputKind(meta.inputKind, method)
	hasQueryErrors := false
	switch inKind {
	case inputQueryResource:
		resType := unwrapInputType(meta.inputType).Interface().(queryResourceTyper).apiQueryResourceType()
		qParams, err := buildResourceQueryParameters(resType, meta, reg)
		if err != nil {
			return nil, err
		}
		params = append(params, qParams...)
		hasQueryErrors = true
	case inputIncludesResource:
		resType := unwrapInputType(meta.inputType).Interface().(includesResourceTyper).apiIncludesResourceType()
		incParams, err := buildResourceIncludeParameters(resType)
		if err != nil {
			return nil, err
		}
		params = append(params, incParams...)
		hasQueryErrors = true
	case inputQueryStruct:
		sParams, err := buildStructQueryParameters(meta.inputType, reg)
		if err != nil {
			return nil, err
		}
		params = append(params, sParams...)
		hasQueryErrors = true
	}

	// Add pagination query parameter automatically when returning a paginator.
	if meta.outputType != nil {
		out := unwrapPointerType(meta.outputType)
		if pagKind, _, ok := paginatorInfo(out); ok {
			switch pagKind {
			case paginatorFull, paginatorSimple:
				params = append(params, map[string]any{
					"name":        "page",
					"in":          "query",
					"required":    false,
					"description": "1-based page number.",
					"schema":      map[string]any{"type": "integer", "minimum": 1},
				})
			case paginatorCursor:
				params = append(params, map[string]any{
					"name":        "cursor",
					"in":          "query",
					"required":    false,
					"description": "Opaque cursor token returned by a previous page.",
					"schema":      map[string]any{"type": "string"},
				})
			}
		}
	}

	if len(params) > 0 {
		op["parameters"] = params
	}

	// Request body.
	hasValidationErrors := false
	if inKind == inputBody && meta.inputType != nil {
		bodySchema, err := reg.refFor(unwrapPointerType(meta.inputType))
		if err != nil {
			return nil, err
		}
		media := map[string]any{"schema": bodySchema}
		if len(meta.examples) > 0 {
			examples := map[string]any{}
			for _, ex := range meta.examples {
				validated, err := reg.validateExample(opID, ex.name, ex.value, meta.inputType, bodySchema)
				if err != nil {
					return nil, err
				}
				examples[ex.name] = map[string]any{"value": validated}
			}
			media["examples"] = examples
		}
		op["requestBody"] = map[string]any{
			"required": true,
			"content": map[string]any{
				"application/json": media,
			},
		}
		hasValidationErrors = true
	}

	// Security inference from middleware stack + explicit overrides.
	secReqs, scopeNote, hasAuth, hasScopes, isThrottled := inferSecurity(r.Middleware, meta, sessionCookie, secSchemes)
	if len(secReqs) > 0 {
		op["security"] = secReqs
	}
	if scopeNote != "" {
		if description != "" {
			description += "\n\n" + scopeNote
		} else {
			description = scopeNote
		}
	}
	if description != "" {
		op["description"] = description
	}

	// Responses.
	responses := map[string]any{}
	statusStr := strconv.Itoa(cmp.Or(meta.status, http.StatusOK))
	if meta.status == http.StatusNoContent || meta.outputType == nil {
		responses[statusStr] = map[string]any{
			"description": defaultStatusDescription(cmp.Or(meta.status, http.StatusOK)),
		}
	} else {
		outSchema, err := reg.refFor(unwrapPointerType(meta.outputType))
		if err != nil {
			return nil, err
		}
		responses[statusStr] = map[string]any{
			"description": defaultStatusDescription(cmp.Or(meta.status, http.StatusOK)),
			"content": map[string]any{
				"application/json": map[string]any{
					"schema": outSchema,
				},
			},
		}
	}

	if hasQueryErrors {
		responses["400"] = errorResponseObject("Invalid query parameter.", reg.ensureErrorSchema())
	}
	if hasAuth {
		responses["401"] = errorResponseObject("Unauthenticated.", reg.ensureErrorSchema())
	}
	if hasScopes {
		responses["403"] = errorResponseObject("Forbidden.", reg.ensureErrorSchema())
	}
	if len(pathParams) > 0 {
		responses["404"] = errorResponseObject("Resource not found.", reg.ensureErrorSchema())
	}
	if hasValidationErrors {
		responses["422"] = errorResponseObject("Validation failed.", reg.ensureValidationErrorSchema())
	}
	if isThrottled {
		responses["429"] = errorResponseObject("Too many requests.", reg.ensureErrorSchema())
	}

	// Explicit extra/override responses.
	for _, extra := range meta.responses {
		statusKey := strconv.Itoa(extra.status)
		respObj := map[string]any{
			"description": cmp.Or(extra.description, defaultStatusDescription(extra.status)),
		}
		if extra.bodyType != nil && extra.status != http.StatusNoContent {
			s, err := reg.refFor(unwrapPointerType(extra.bodyType))
			if err != nil {
				return nil, err
			}
			respObj["content"] = map[string]any{
				"application/json": map[string]any{"schema": s},
			}
		} else if existing, ok := responses[statusKey].(map[string]any); ok && extra.status != http.StatusNoContent {
			if content, hasContent := existing["content"]; hasContent {
				respObj["content"] = content
			}
		}
		responses[statusKey] = respObj
	}

	op["responses"] = responses
	return op, nil
}

func unwrapPointerType(t reflect.Type) reflect.Type {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

func unwrapInputType(t reflect.Type) reflect.Value {
	return reflect.New(unwrapPointerType(t)).Elem()
}

func inferEndpointModel(meta *endpointMeta) reflect.Type {
	if meta.outputType != nil {
		out := unwrapPointerType(meta.outputType)
		if _, itemType, ok := paginatorInfo(out); ok {
			out = itemType
		} else if out.Kind() == reflect.Slice {
			out = out.Elem()
		}
		if mt, ok := modelTypeOfResource(out); ok {
			return mt
		}
	}
	if meta.inputKind == inputQueryResource && meta.inputType != nil {
		resType := unwrapInputType(meta.inputType).Interface().(queryResourceTyper).apiQueryResourceType()
		if mt, ok := modelTypeOfResource(resType); ok {
			return mt
		}
	}
	if meta.inputKind == inputIncludesResource && meta.inputType != nil {
		resType := unwrapInputType(meta.inputType).Interface().(includesResourceTyper).apiIncludesResourceType()
		if mt, ok := modelTypeOfResource(resType); ok {
			return mt
		}
	}
	return nil
}

func buildPathParameter(
	pp pathParam,
	r apispec.RouteInfo,
	meta *endpointMeta,
	inferredModel reflect.Type,
	reg *schemaRegistry,
) (map[string]any, error) {
	param := map[string]any{
		"name":     pp.name,
		"in":       "path",
		"required": true,
	}

	var schema map[string]any
	spec, hasExplicit := meta.params[pp.name]
	if hasExplicit {
		if spec.description != "" {
			param["description"] = spec.description
		}
		if spec.example != nil {
			param["example"] = spec.example
		}
		if spec.modelType != nil {
			s, err := modelColumnParamSchema(spec.modelType, pp.field, reg)
			if err != nil {
				return nil, err
			}
			schema = s
		} else if spec.schema != nil {
			schema = cloneDeepMap(spec.schema)
		}
	}

	if schema == nil {
		if hint, ok := r.Wheres[pp.name]; ok {
			schema = constraintHintToSchema(hint)
		}
	}

	if schema == nil && inferredModel != nil && apispec.ModelInfoOf != nil {
		if info, ok := apispec.ModelInfoOf(inferredModel); ok && info.RouteParameter == pp.name {
			s, err := modelColumnParamSchema(inferredModel, pp.field, reg)
			if err != nil {
				return nil, err
			}
			schema = s
		}
	}

	if schema == nil {
		schema = map[string]any{"type": "string"}
	}
	param["schema"] = schema
	return param, nil
}

func modelColumnParamSchema(modelType reflect.Type, column string, reg *schemaRegistry) (map[string]any, error) {
	if apispec.ModelInfoOf == nil {
		return map[string]any{"type": "string"}, nil
	}
	info, ok := apispec.ModelInfoOf(modelType)
	if !ok {
		return nil, fmt.Errorf("api: Param model type %s is not a model struct with an ID field", modelType)
	}
	colName := cmp.Or(column, info.RouteKeyColumn)
	col, ok := info.Column(colName)
	if !ok {
		return nil, fmt.Errorf("api: route binding column %q does not exist on model %s", colName, info.Name)
	}
	return reg.refFor(col.Type)
}

func constraintHintToSchema(hint apispec.ConstraintSchema) map[string]any {
	s := map[string]any{"type": cmp.Or(hint.Type, "string")}
	if hint.Format != "" {
		s["format"] = hint.Format
	}
	if hint.Pattern != "" {
		s["pattern"] = hint.Pattern
	}
	if len(hint.Enum) > 0 {
		enums := make([]any, len(hint.Enum))
		for i, v := range hint.Enum {
			enums[i] = v
		}
		s["enum"] = enums
	}
	return s
}

func buildResourceQueryParameters(resType reflect.Type, meta *endpointMeta, reg *schemaRegistry) ([]map[string]any, error) {
	rm, err := resourceMetaFor(resType)
	if err != nil {
		return nil, err
	}

	customByName := make(map[string]customFilterSpec, len(meta.customFilters))
	for _, cf := range meta.customFilters {
		customByName[cf.name] = cf
	}

	var params []map[string]any
	for _, name := range rm.filterOrd {
		if cf, overridden := customByName[name]; overridden {
			params = append(params, map[string]any{
				"name":        "filter[" + name + "]",
				"in":          "query",
				"required":    false,
				"description": cmp.Or(cf.description, fmt.Sprintf("Filter results by %s.", name)),
				"schema":      map[string]any{"type": "string"},
			})
			continue
		}
		f := rm.filters[name]
		s, err := reg.refFor(f.column.Type)
		if err != nil {
			return nil, err
		}
		params = append(params, map[string]any{
			"name":        "filter[" + name + "]",
			"in":          "query",
			"required":    false,
			"description": fmt.Sprintf("Filter results by %s.", name),
			"schema":      s,
		})
	}
	for _, cf := range meta.customFilters {
		if _, already := rm.filters[cf.name]; already {
			continue
		}
		params = append(params, map[string]any{
			"name":        "filter[" + cf.name + "]",
			"in":          "query",
			"required":    false,
			"description": cmp.Or(cf.description, fmt.Sprintf("Filter results by %s.", cf.name)),
			"schema":      map[string]any{"type": "string"},
		})
	}
	if len(rm.sortOrd) > 0 {
		params = append(params, map[string]any{
			"name":        "sort",
			"in":          "query",
			"required":    false,
			"description": fmt.Sprintf("Comma-separated sort fields. Prefix with '-' for descending order. Allowed fields: %s.", strings.Join(rm.sortOrd, ", ")),
			"schema":      map[string]any{"type": "string"},
		})
	}
	incParams, err := buildResourceIncludeParameters(resType)
	if err != nil {
		return nil, err
	}
	params = append(params, incParams...)

	return params, nil
}

func buildResourceIncludeParameters(resType reflect.Type) ([]map[string]any, error) {
	rm, err := resourceMetaFor(resType)
	if err != nil {
		return nil, err
	}
	allowed := rm.includeNames()
	if len(allowed) == 0 {
		return nil, nil
	}
	return []map[string]any{{
		"name":        "include",
		"in":          "query",
		"required":    false,
		"description": fmt.Sprintf("Comma-separated direct relationships to include: %s.", strings.Join(allowed, ", ")),
		"schema":      map[string]any{"type": "string"},
	}}, nil
}

func buildStructQueryParameters(t reflect.Type, reg *schemaRegistry) ([]map[string]any, error) {
	t = unwrapPointerType(t)
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("api: query input type %s must be a struct", t)
	}
	schema, err := reg.structSchema(t)
	if err != nil {
		return nil, err
	}
	props, _ := schema["properties"].(map[string]any)
	hasRules := reflect.PointerTo(t).Implements(staticRulesType)
	reqSet := map[string]bool{}
	if hasRules {
		if reqs, ok := schema["required"].([]string); ok {
			for _, r := range reqs {
				reqSet[r] = true
			}
		}
	}

	var params []map[string]any
	for _, f := range dot.Fields(t) {
		propRaw, ok := props[f.Name]
		if !ok {
			continue
		}
		prop, ok := propRaw.(map[string]any)
		if !ok {
			continue
		}
		param := map[string]any{
			"name":     f.Name,
			"in":       "query",
			"required": reqSet[f.Name],
			"schema":   prop,
		}
		if desc, ok := prop["description"].(string); ok && desc != "" {
			param["description"] = desc
		}
		params = append(params, param)
	}
	return params, nil
}

func inferSecurity(
	mws []any,
	meta *endpointMeta,
	sessionCookie string,
	secSchemes map[string]map[string]any,
) (reqs []map[string][]string, scopeNote string, hasAuth, hasScopes, isThrottled bool) {
	var acceptsTokens, acceptsSession, authRequired, customGuard bool
	var allScopes []string
	var anyScopeGroups [][]string

	for _, mw := range mws {
		switch mw.(type) {
		case middleware.Throttle, *middleware.Throttle:
			isThrottled = true
		}
		if apispec.InspectAuthMiddleware == nil {
			continue
		}
		info, ok := apispec.InspectAuthMiddleware(mw)
		if !ok {
			continue
		}
		if info.Tokens {
			acceptsTokens = true
		}
		if info.Session {
			acceptsSession = true
		}
		if info.Required {
			authRequired = true
		}
		if info.CustomGuard {
			customGuard = true
		}
		if len(info.Scopes) > 0 {
			hasScopes = true
			if info.AnyScope {
				anyScopeGroups = append(anyScopeGroups, info.Scopes)
			} else {
				for _, s := range info.Scopes {
					if !slices.Contains(allScopes, s) {
						allScopes = append(allScopes, s)
					}
				}
			}
		}
	}

	if meta.public {
		return nil, "", false, false, isThrottled
	}

	// Build scope note for description (OpenAPI 3.1 requires empty [] for http/bearer).
	var notes []string
	if len(allScopes) > 0 {
		quoted := make([]string, len(allScopes))
		for i, s := range allScopes {
			quoted[i] = "`" + s + "`"
		}
		notes = append(notes, "Requires token scopes: "+strings.Join(quoted, ", ")+".")
	}
	for _, group := range anyScopeGroups {
		quoted := make([]string, len(group))
		for i, s := range group {
			quoted[i] = "`" + s + "`"
		}
		notes = append(notes, "Requires at least one token scope: "+strings.Join(quoted, ", ")+".")
	}
	scopeNote = strings.Join(notes, " ")

	// Explicit security schemes declared via .Security(...).
	if len(meta.security) > 0 {
		for _, scheme := range meta.security {
			registerSecurityScheme(secSchemes, scheme)
			reqs = append(reqs, map[string][]string{scheme.Key: {}})
		}
		return reqs, scopeNote, true, hasScopes, isThrottled
	}

	if !authRequired {
		return nil, scopeNote, false, hasScopes, isThrottled
	}

	if acceptsTokens {
		registerSecurityScheme(secSchemes, BearerSecurity())
		reqs = append(reqs, map[string][]string{"bearer": {}})
	}
	if acceptsSession {
		registerSecurityScheme(secSchemes, SecurityScheme{
			Key:         "session",
			Type:        "apiKey",
			In:          "cookie",
			Name:        cmp.Or(sessionCookie, "laravel_session"),
			Description: "Session cookie authentication for first-party single-page applications.",
		})
		reqs = append(reqs, map[string][]string{"session": {}})
	}
	if customGuard && len(reqs) == 0 {
		registerSecurityScheme(secSchemes, BearerSecurity())
		reqs = append(reqs, map[string][]string{"bearer": {}})
	}

	return reqs, scopeNote, true, hasScopes, isThrottled
}

func registerSecurityScheme(dst map[string]map[string]any, s SecurityScheme) {
	if _, exists := dst[s.Key]; exists {
		return
	}
	obj := map[string]any{"type": s.Type}
	if s.Scheme != "" {
		obj["scheme"] = s.Scheme
	}
	if s.BearerFormat != "" {
		obj["bearerFormat"] = s.BearerFormat
	}
	if s.In != "" {
		obj["in"] = s.In
	}
	if s.Name != "" {
		obj["name"] = s.Name
	}
	if s.Description != "" {
		obj["description"] = s.Description
	}
	dst[s.Key] = obj
}

func errorResponseObject(description string, schema map[string]any) map[string]any {
	return map[string]any{
		"description": description,
		"content": map[string]any{
			"application/json": map[string]any{
				"schema": schema,
			},
		},
	}
}

func defaultStatusDescription(status int) string {
	if text := http.StatusText(status); text != "" {
		return text
	}
	return "Response"
}
