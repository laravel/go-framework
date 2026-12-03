package wayfinder

// Route is one route as Laravel Ranger describes it to PHP Wayfinder. An
// adapter fills it from a framework's route table.
type Route struct {
	// Controller is the handler's qualified name, such as
	// \App\Http\Controllers\PostController, or \Closure.
	Controller string `json:"controller"`
	// See, when set, replaces Controller::Method in the @see tag, such as
	// app/handlers/posts.Show for a Go handler.
	See string `json:"see,omitempty"`
	// HasController reports whether the route has an action file.
	HasController bool `json:"hasController"`
	// Namespace is the dotted path of the action's file, such as
	// App.Http.Controllers.PostController.
	Namespace string `json:"namespace"`
	// Invokable reports whether the handler is the whole controller.
	Invokable bool `json:"invokable"`
	// Method is the handler's method, such as show or __invoke.
	Method string `json:"method"`
	// Name is the route's name, or "" when it has none.
	Name string `json:"name"`
	// Path and Line locate the handler's source for the @see tag.
	Path string `json:"path"`
	Line int    `json:"line"`
	// URI is the full URI, including its domain, with optional placeholders
	// such as {page?}.
	URI        string      `json:"uri"`
	Verbs      []Verb      `json:"verbs"`
	Parameters []Parameter `json:"parameters"`
	// Components are the Inertia components the handler renders, which the
	// route's definition names when Options.InertiaComponent is set.
	Components []string `json:"components,omitempty"`
}

// Verb is an HTTP method the route answers and the one an HTML form sends
// for it.
type Verb struct {
	Actual   string `json:"actual"`
	FormSafe string `json:"formSafe"`
}

// NewVerb returns method as Ranger's Verb describes it.
func NewVerb(method string) Verb {
	if method == "get" || method == "head" || method == "options" {
		return Verb{Actual: method, FormSafe: "get"}
	}

	return Verb{Actual: method, FormSafe: "post"}
}

// Parameter is one of a route's parameters.
type Parameter struct {
	Name     string `json:"name"`
	Optional bool   `json:"optional"`
	// Key is the bound model's attribute that fills the parameter, such as
	// slug, or "".
	Key string `json:"key"`
	// Default is the value used when the parameter is missing, or nil.
	Default *string `json:"default"`
	// Placeholder is the parameter as the URI writes it, such as {page?}.
	Placeholder string `json:"placeholder"`
	// Types are the TypeScript types the parameter accepts directly, and
	// KeyTypes the types of the bound model's key, which may include null.
	Types    []string `json:"types"`
	KeyTypes []string `json:"keyTypes"`
	// NullableKey reports whether the key's column may be null.
	NullableKey bool `json:"nullableKey"`
}
