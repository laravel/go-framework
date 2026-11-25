package routing

import (
	"net/http"
	"strings"

	"go.laravel.com/str"
	"go.laravel.com/web"
)

// A Resource is the handlers for the conventional actions on one kind of
// thing. An action left nil has no route.
//
//	route.Resource("photos", routing.Resource{
//		Index: photos.Index,
//		Show:  photos.Show,
//		Store: photos.Store,
//	})
type Resource struct {
	// Index lists the resources: GET /photos, named photos.index.
	Index web.Handler
	// Create shows the form for a new resource: GET /photos/create.
	Create web.Handler
	// Store saves a new resource: POST /photos.
	Store web.Handler
	// Show shows one resource: GET /photos/{photo}.
	Show web.Handler
	// Edit shows the form for a resource: GET /photos/{photo}/edit.
	Edit web.Handler
	// Update saves a resource: PUT or PATCH /photos/{photo}.
	Update web.Handler
	// Destroy deletes a resource: DELETE /photos/{photo}.
	Destroy web.Handler

	// Parameter names the path parameter. Empty means the singular of the
	// resource's name, with dashes as underscores: blog-posts is blog_post.
	Parameter string
}

// Resource registers a route for each action the resource handles. Each is
// named after the resource and the action, such as photos.show.
func (rt *Router) Resource(name string, resource Resource) {
	name = strings.Trim(name, "/")
	parameter := resource.Parameter
	if parameter == "" {
		parameter = strings.ReplaceAll(str.Singular(name), "-", "_")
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

// A Singleton is the handlers for a resource that exists once, such as the
// signed-in user's profile, so its paths don't name one and it has no
// index. An action left nil has no route.
//
//	route.Singleton("profile", routing.Singleton{
//		Show:   profile.Show,
//		Edit:   profile.Edit,
//		Update: profile.Update,
//	})
type Singleton struct {
	// Create shows the form for the resource: GET /profile/create, named
	// profile.create.
	Create web.Handler
	// Store saves the resource: POST /profile.
	Store web.Handler
	// Show shows the resource: GET /profile.
	Show web.Handler
	// Edit shows the form for changing the resource: GET /profile/edit.
	Edit web.Handler
	// Update saves the resource: PUT or PATCH /profile.
	Update web.Handler
	// Destroy deletes the resource: DELETE /profile.
	Destroy web.Handler
}

// Singleton registers a route for each action the singleton handles. Each is
// named after the singleton and the action, such as profile.show.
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
