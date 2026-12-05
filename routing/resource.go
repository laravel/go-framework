package routing

import (
	"net/http"
	"strings"

	"go.laravel.com/str"
	"go.laravel.com/web"
)

// Resource defines handlers for the standard CRUD actions of a RESTful
// resource. Any nil handler field is skipped when registered with
// [Router.Resource]:
//
//	route.Resource("photos", routing.Resource{
//		Index: photos.Index,
//		Show:  photos.Show,
//		Store: photos.Store,
//	})
type Resource struct {
	// Index lists resources at GET /photos (named "photos.index").
	Index web.Handler
	// Create displays the creation form at GET /photos/create (named "photos.create").
	Create web.Handler
	// Store creates a resource at POST /photos (named "photos.store").
	Store web.Handler
	// Show displays one resource at GET /photos/{photo} (named "photos.show").
	Show web.Handler
	// Edit displays the edit form at GET /photos/{photo}/edit (named "photos.edit").
	Edit web.Handler
	// Update modifies a resource at PUT or PATCH /photos/{photo} (named "photos.update").
	Update web.Handler
	// Destroy deletes a resource at DELETE /photos/{photo} (named "photos.destroy").
	Destroy web.Handler

	// Parameter overrides the member path parameter name. When empty, it
	// defaults to the singularized resource name with hyphens replaced by
	// underscores (for example, "blog-posts" becomes "blog_post").
	Parameter string
}

// Resource registers a route for each non-nil handler on resource. Each route
// is named "<name>.<action>", such as "photos.show".
func (rt *Router) Resource(name string, resource Resource) {
	name = strings.Trim(name, "/")
	parameter := resource.Parameter
	if parameter == "" {
		parameter = strings.ReplaceAll(str.Singular(name), "-", "_")
	}

	// A resource with no parameter in its prefix has no parent to scope to.
	if rt.scope.resources && strings.Contains(rt.scope.prefix, "{") {
		rt = rt.derive()
		if _, named := rt.scope.scoped[parameter]; !named {
			rt.scope.scoped = withScope(rt.scope.scoped, parameter, strings.ReplaceAll(name, "-", "_"))
		}
	}

	collection := "/" + name
	member := collection + "/{" + parameter + "}"

	rt.actions(name, []action{
		{"index", []string{http.MethodGet}, collection, resource.Index},
		{"create", []string{http.MethodGet}, collection + "/create", resource.Create},
		{"store", []string{http.MethodPost}, collection, resource.Store},
		{"show", []string{http.MethodGet}, member, resource.Show},
		{"edit", []string{http.MethodGet}, member + "/edit", resource.Edit},
		{"update", []string{http.MethodPut, http.MethodPatch}, member, resource.Update},
		{"destroy", []string{http.MethodDelete}, member, resource.Destroy},
	})
}

// Singleton defines handlers for a resource that has only one instance, such
// as the signed-in user's profile, so its routes have no member parameter or
// index action. Any nil handler field is skipped when registered with
// [Router.Singleton]:
//
//	route.Singleton("profile", routing.Singleton{
//		Show:   profile.Show,
//		Edit:   profile.Edit,
//		Update: profile.Update,
//	})
type Singleton struct {
	// Create displays the creation form at GET /profile/create (named "profile.create").
	Create web.Handler
	// Store creates the resource at POST /profile (named "profile.store").
	Store web.Handler
	// Show displays the resource at GET /profile (named "profile.show").
	Show web.Handler
	// Edit displays the edit form at GET /profile/edit (named "profile.edit").
	Edit web.Handler
	// Update modifies the resource at PUT or PATCH /profile (named "profile.update").
	Update web.Handler
	// Destroy deletes the resource at DELETE /profile (named "profile.destroy").
	Destroy web.Handler
}

// Singleton registers a route for each non-nil handler on singleton. Each
// route is named "<name>.<action>", such as "profile.show".
func (rt *Router) Singleton(name string, singleton Singleton) {
	name = strings.Trim(name, "/")
	uri := "/" + name

	rt.actions(name, []action{
		{"create", []string{http.MethodGet}, uri + "/create", singleton.Create},
		{"store", []string{http.MethodPost}, uri, singleton.Store},
		{"show", []string{http.MethodGet}, uri, singleton.Show},
		{"edit", []string{http.MethodGet}, uri + "/edit", singleton.Edit},
		{"update", []string{http.MethodPut, http.MethodPatch}, uri, singleton.Update},
		{"destroy", []string{http.MethodDelete}, uri, singleton.Destroy},
	})
}

// An action is one of a resource's conventional routes.
type action struct {
	name    string
	methods []string
	uri     string
	handler web.Handler
}

// actions registers the actions that have a handler, each named after the
// resource and the action.
func (rt *Router) actions(resource string, actions []action) {
	for _, action := range actions {
		if action.handler != nil {
			rt.Match(action.methods, action.uri, action.handler).Name(resource + "." + action.name)
		}
	}
}
