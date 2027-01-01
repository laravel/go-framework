// Package api provides typed JSON API resources, queryable endpoints,
// validation-backed schemas, and OpenAPI 3.1.2 documentation for Laravel.
//
// Define response resources as Go structs, optionally embedding [Resource] to
// project directly from a model with declarative filtering, sorting, bounded
// relationship includes, and computed fields:
//
//	type ProjectResource struct {
//		api.Resource[models.Project]
//
//		ID          int64                `json:"id" api:"sort"`
//		Name        string               `json:"name" api:"filter,sort"`
//		Status      string               `json:"status" api:"filter"`
//		DeployURL   string               `json:"deploy_url" api:"computed"`
//		Owner       *UserResource        `json:"owner,omitzero" api:"include"`
//		Deployments []DeploymentResource `json:"deployments,omitzero" api:"include,limit=50"`
//	}
//
//	func (r *ProjectResource) Compute(p models.Project) {
//		r.DeployURL = "https://" + p.Slug + ".example.app"
//	}
//
// Register typed handlers on your API router with [On], [Handle], [With], and
// [Action] so runtime behavior and the generated OpenAPI specification always
// share one source of truth. Export the specification with the api:export
// command or preview it locally with Scalar at /docs/api.
package api

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"reflect"
)

// Config configures OpenAPI metadata and local interactive documentation for
// the application's API. Set it on [go.laravel.com.Options.API].
type Config struct {
	// Title is the API title shown in the OpenAPI info block and documentation
	// UI. When empty, Laravel uses APP_NAME (or "API").
	Title string
	// Version is the API version string in the OpenAPI info block. When empty,
	// it defaults to "1.0.0".
	Version string
	// Description is an optional Markdown description shown at the top of the
	// generated documentation.
	Description string
	// Servers lists the API base URLs included in the OpenAPI document. When
	// empty, Laravel uses APP_URL if configured.
	Servers []Server
	// DocsPath sets the local-only Scalar documentation URL path, defaulting
	// to "/docs/api" when APP_ENV is local and API endpoints are registered.
	// Set DocsPath to "-" to disable the mounted documentation route.
	DocsPath string
}

// Server describes an API server entry in the generated OpenAPI document.
type Server struct {
	URL         string `json:"url"`
	Description string `json:"description,omitempty"`
}

// Resource embeds model-projection metadata into an API resource struct so
// [From], [FromSlice], [Apply], and [Load] verify the resource's model type at
// compile time:
//
//	type ProjectResource struct {
//		api.Resource[models.Project]
//		ID   int64  `json:"id" api:"sort"`
//		Name string `json:"name" api:"filter,sort"`
//	}
//
// Resource adds no JSON fields to the enclosing struct.
type Resource[M any] struct{}

func (Resource[M]) apiModel() M {
	var zero M
	return zero
}

func (Resource[M]) apiResourceModelType() reflect.Type {
	return reflect.TypeFor[M]()
}

// ResourceOf constrains a resource type R to structs that embed [Resource] for
// model type M.
type ResourceOf[M any] interface {
	apiModel() M
}

type resourceModelTyper interface {
	apiResourceModelType() reflect.Type
}

// Included wraps a nullable single-record relationship on a resource so JSON
// serialization distinguishes an unloaded relationship (omitted when tagged
// with omitzero) from a loaded null relationship (encoded as null):
//
//	type ProjectResource struct {
//		api.Resource[models.Project]
//		ArchivedBy api.Included[*UserResource] `json:"archived_by,omitzero" api:"include"`
//	}
type Included[T any] struct {
	Value  T
	Loaded bool
}

// IsZero reports whether the relationship was not loaded, allowing
// encoding/json/v2's omitzero option to omit unloaded relationships while
// preserving loaded null values.
func (i Included[T]) IsZero() bool {
	return !i.Loaded
}

// MarshalJSONTo encodes i.Value as JSON.
func (i Included[T]) MarshalJSONTo(enc *jsontext.Encoder) error {
	return json.MarshalEncode(enc, i.Value)
}

func (Included[T]) apiIncludedElemType() reflect.Type {
	return reflect.TypeFor[T]()
}

type includedTyper interface {
	apiIncludedElemType() reflect.Type
}

// SchemaProvider may be implemented by a custom Go type to supply its own
// OpenAPI 3.1 JSON Schema object instead of struct reflection.
type SchemaProvider interface {
	OpenAPISchema() map[string]any
}
