package config

// Wayfinder chooses what wayfinder:generate writes, as config/wayfinder.php
// does for PHP Wayfinder. Each switch reads the environment variable PHP
// Wayfinder reads.
type Wayfinder struct {
	// Actions writes a file per handler package, read from
	// WAYFINDER_GENERATE_ROUTE_ACTIONS. On by default.
	Actions bool
	// Named writes the routes directory for named routes, read from
	// WAYFINDER_GENERATE_NAMED_ROUTES. On by default.
	Named bool
	// FormVariant writes the .form variants for HTML forms, read from
	// WAYFINDER_GENERATE_FORM_VARIANT. On by default.
	FormVariant bool
	// IgnoreNames and IgnoreURLs leave out the routes whose name or URI
	// matches one of their patterns, in which * matches anything, such as
	// admin.* or internal/*. Read from WAYFINDER_IGNORE_ROUTE_NAMES and
	// WAYFINDER_IGNORE_ROUTE_URLS, as comma-separated lists.
	IgnoreNames []string
	IgnoreURLs  []string
	// Models declares the types of the models the handlers query, read from
	// WAYFINDER_GENERATE_MODELS. On by default.
	Models bool
	// InertiaSharedData declares the props every Inertia page receives,
	// read from WAYFINDER_GENERATE_INERTIA_SHARED_DATA. On by default.
	InertiaSharedData bool
	// InertiaComponent adds the component a route renders to its definition
	// and a withComponent variant, read from
	// WAYFINDER_GENERATE_INERTIA_COMPONENT. Off by default.
	InertiaComponent bool
	// BroadcastChannels and BroadcastEvents write the channels the
	// application authorizes and the events it broadcasts, read from
	// WAYFINDER_GENERATE_BROADCAST_CHANNELS and
	// WAYFINDER_GENERATE_BROADCAST_EVENTS. On by default.
	BroadcastChannels bool
	BroadcastEvents   bool
	// EnvironmentVariables declares the .env file's VITE_ variables, read
	// from WAYFINDER_GENERATE_ENVIRONMENT_VARIABLES. On by default.
	EnvironmentVariables bool
	// Enums writes every exported enum, read from WAYFINDER_GENERATE_ENUMS.
	// On by default.
	Enums bool
}

func wayfinderFromEnv(env *Env) Wayfinder {
	return Wayfinder{
		Actions:              env.Bool("WAYFINDER_GENERATE_ROUTE_ACTIONS", true),
		Named:                env.Bool("WAYFINDER_GENERATE_NAMED_ROUTES", true),
		FormVariant:          env.Bool("WAYFINDER_GENERATE_FORM_VARIANT", true),
		IgnoreNames:          env.List("WAYFINDER_IGNORE_ROUTE_NAMES"),
		IgnoreURLs:           env.List("WAYFINDER_IGNORE_ROUTE_URLS"),
		Models:               env.Bool("WAYFINDER_GENERATE_MODELS", true),
		InertiaSharedData:    env.Bool("WAYFINDER_GENERATE_INERTIA_SHARED_DATA", true),
		InertiaComponent:     env.Bool("WAYFINDER_GENERATE_INERTIA_COMPONENT", false),
		BroadcastChannels:    env.Bool("WAYFINDER_GENERATE_BROADCAST_CHANNELS", true),
		BroadcastEvents:      env.Bool("WAYFINDER_GENERATE_BROADCAST_EVENTS", true),
		EnvironmentVariables: env.Bool("WAYFINDER_GENERATE_ENVIRONMENT_VARIABLES", true),
		Enums:                env.Bool("WAYFINDER_GENERATE_ENUMS", true),
	}
}
