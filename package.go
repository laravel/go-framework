package laravel

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"

	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/feature"
	"go.laravel.com/internal/views"
	"go.laravel.com/mail"
	"go.laravel.com/notification"
	"go.laravel.com/queue"
	"go.laravel.com/routing"
	"go.laravel.com/schedule"
	"go.laravel.com/session"
	"go.laravel.com/slack"
	"go.laravel.com/web"
	"go.laravel.com/workflow"
)

// A Package adds routes, middleware, assets, migrations, and commands to
// the applications that install it. Its views are html/template files that
// it embeds and adds with [Registrar.Views]. An application installs a package by listing it in
// [Options.Packages]:
//
//	laravel.Options{
//		Packages: []laravel.Package{inspire.New()},
//	}
type Package interface {
	// Register adds the package to the application. The application's
	// configuration is final, so Register may read it, and the package's
	// own settings from [Registrar.Env], to decide what to add. An error
	// stops the application from starting.
	//
	// Register may run more than once for one package value, such as when
	// a test finds the application's migrations before it builds the
	// application, so it should set the package up the same way each time.
	Register(app *Registrar) error
}

// A Registrar is what a [Package] adds itself to. Each method matches a
// field of [Options], and the application's own options apply after every
// package, so the application has the last word.
type Registrar struct {
	env *config.Env
	cfg *config.Config

	web, api   []func(route *routing.Router, cfg *config.Config)
	middleware []func(m *Middleware)
	migrations []db.Migration
	seeders    []Seeder
	assets     map[string]fs.FS
	views      map[string]fs.FS
	commands   []Command
	channels   []func(channel *routing.Channels)
	features   []feature.Definition

	listeners        []Listener
	mailers          map[string]mail.Transport
	jobs             []any
	queueConnections map[string]queue.Connection

	notificationChannels []notification.Channel
	slackActions         []slack.Action
	ticks                []Tick
	schedules            []func(ctx context.Context, s *schedule.Schedule)
	services             []any

	cacheStores   map[string]cache.Store
	sessionStores map[string]session.Store
	featureStores map[string]feature.Store
	logHandlers   []func(next slog.Handler) slog.Handler
	viewFuncs     []func(ctx context.Context) template.FuncMap
	errorHandlers []web.Errors

	workflows      []any
	workflowStores map[string]workflow.Store

	// problems are the mistakes found while the current package
	// registers, such as a namespace another package has.
	problems []error
}

// Env returns the environment that the package reads its own settings
// from: the process's and the .env file's variables, or those the
// application set in [Options.Env]. A variable set to a value that doesn't
// parse stops the application from starting, alongside Laravel's own.
func (r *Registrar) Env() *config.Env {
	return r.env
}

// Config returns the application's configuration.
func (r *Registrar) Config() *config.Config {
	return r.cfg
}

// Web registers routes that browsers visit, alongside [Routes.Web]. They
// run the web middleware.
func (r *Registrar) Web(routes func(route *routing.Router, cfg *config.Config)) {
	r.web = append(r.web, routes)
}

// API registers stateless routes under /api, alongside [Routes.API]. They
// run the API middleware.
func (r *Registrar) API(routes func(route *routing.Router, cfg *config.Config)) {
	r.api = append(r.api, routes)
}

// Middleware changes the middleware the application runs, before
// [Options.Middleware] does, so the application may remove what a package
// adds.
func (r *Registrar) Middleware(change func(m *Middleware)) {
	r.middleware = append(r.middleware, change)
}

// Migrations adds migrations that the migrate commands run with the
// application's, in name order.
func (r *Registrar) Migrations(migrations ...db.Migration) {
	r.migrations = append(r.migrations, migrations...)
}

// Seeders adds seeders, which db:seed runs in order before the
// application's own. An application seeder of the same name replaces the
// package's.
func (r *Registrar) Seeders(seeders ...Seeder) {
	r.seeders = append(r.seeders, seeders...)
}

// Channels authorizes subscriptions to the package's private and presence
// channels, alongside [Routes.Channels]. Its patterns match before the
// application's, so give them a prefix of the package's own, such as
// billing.invoices.{invoice}. Leave [routing.Channels.Via] to the
// application, since it picks the connection for every channel.
func (r *Registrar) Channels(channels func(channel *routing.Channels)) {
	r.channels = append(r.channels, channels)
}

// Features adds the package's feature flags, alongside [Options.Features],
// so feature:purge --except-defined keeps their values.
func (r *Registrar) Features(flags ...feature.Definition) {
	r.features = append(r.features, flags...)
}

// Assets serves the package's files, such as its stylesheets and scripts,
// at /vendor/<namespace>/. Views link to them with view.VendorAsset, as
// in view.VendorAsset(ctx, "inspire", "inspire.css"). An application
// overrides one with its own file in public/vendor/inspire.
func (r *Registrar) Assets(namespace string, files fs.FS) {
	r.namespace("assets", r.assets, namespace, files)
}

// Views adds the package's views, the html/template files of files, such
// as an embed.FS, named with the namespace first: the package's
// quote.html renders as web.View("inspire::quote", data). An application
// replaces one with its own file in resources/views/vendor/inspire, such
// as quote.html.
func (r *Registrar) Views(namespace string, files fs.FS) {
	if _, laravel := views.Namespaces()[namespace]; laravel {
		r.problems = append(r.problems, fmt.Errorf("the views namespace %s is Laravel's: give the package's views a namespace of its own", namespace))
		return
	}
	r.namespace("views", r.views, namespace, files)
}

// Commands adds commands that the application runs by name, as it runs
// its own. An application command of the same name replaces the package's.
func (r *Registrar) Commands(commands ...Command) {
	r.commands = append(r.commands, commands...)
}

// Listeners adds event listeners, which run before the application's own
// listeners of the same events.
func (r *Registrar) Listeners(listeners ...Listener) {
	r.listeners = append(r.listeners, listeners...)
}

// Mailer adds a mailer that sends through transport, such as one for
// another provider. MAIL_MAILER may then name it. A mailer of the
// application's own, in [Options.Mailers], replaces one with the same name.
func (r *Registrar) Mailer(name string, transport mail.Transport) {
	if r.mailers == nil {
		r.mailers = map[string]mail.Transport{}
	}
	r.mailers[name] = transport
}

// Jobs adds the package's job and callback types, alongside
// [Options.Jobs].
func (r *Registrar) Jobs(jobs ...any) {
	r.jobs = append(r.jobs, jobs...)
}

// Services registers the package's own services, such as the value its
// constructor returns, so that its jobs, and the application's code, reach
// them with [ServicesOf]. A package registers one value, of a type of its
// own:
//
//	func (q *Quotes) Register(app *laravel.Registrar) error {
//		app.Services(q)
//		app.Jobs(SendDailyQuote{})
//
//		return nil
//	}
//
//	// From returns the Quotes that ctx's application installed.
//	func From(ctx context.Context) *Quotes {
//		return laravel.ServicesOf[*Quotes](ctx)
//	}
//
// The application fails to start when two packages register services of
// the same type.
func (r *Registrar) Services(services any) {
	if services == nil {
		r.problems = append(r.problems, errors.New("Services is given nil: give it the package's own value, such as the one its constructor returns"))
		return
	}
	r.services = append(r.services, services)
}

// QueueConnection adds a queue connection, such as one with the package's
// own driver. A connection in [Options.QueueConnections] of the same name
// replaces it.
func (r *Registrar) QueueConnection(name string, connection queue.Connection) {
	r.queueConnections[name] = connection
}

// NotificationChannels adds notification channels, such as one for
// Discord, alongside [Options.NotificationChannels]. See
// [notification.NewChannel].
func (r *Registrar) NotificationChannels(channels ...notification.Channel) {
	r.notificationChannels = append(r.notificationChannels, channels...)
}

// SlackActions adds a value of each [slack.Action] type that the
// package's Slack buttons and menus run, alongside
// [Options.SlackActions], so a click on one of them finds its type. Give
// each an ActionName that starts with the package's name, such as
// billing.refund, since two action types with one name stop the
// application from starting.
func (r *Registrar) SlackActions(actions ...slack.Action) {
	r.slackActions = append(r.slackActions, actions...)
}

// Ticks adds ticks that run inside each server process, alongside
// [Options.Ticks]. Start their names with the package's name, such as
// flags:refresh, since two ticks with one name stop the application from
// starting.
func (r *Registrar) Ticks(ticks ...Tick) {
	r.ticks = append(r.ticks, ticks...)
}

// Schedule defines tasks that the scheduler runs, before the application's
// own [Options.Schedule]:
//
//	app.Schedule(func(ctx context.Context, s *schedule.Schedule) {
//		s.Command("reports:generate").DailyAt("06:00")
//	})
func (r *Registrar) Schedule(define func(ctx context.Context, s *schedule.Schedule)) {
	r.schedules = append(r.schedules, define)
}

// CacheStore adds a cache store called name, such as one for another
// service. CACHE_STORE, or CACHE_FAILOVER_STORES, may then name it. The
// names of Laravel's stores, such as redis, are taken.
func (r *Registrar) CacheStore(name string, store cache.Store) {
	r.cacheStores = addStore(r, "cache", r.cacheStores, name, store, "memory", "database", "redis", "failover", "discard")
}

// SessionStore adds a session store called name, such as one for another
// service. SESSION_DRIVER may then name it. The names of Laravel's
// drivers, such as redis, are taken.
func (r *Registrar) SessionStore(name string, store session.Store) {
	r.sessionStores = addStore(r, "session", r.sessionStores, name, store, "cookie", "database", "file", "memory", "redis")
}

// FeatureStore adds a store for feature values called name, such as one
// for another service. FEATURE_STORE may then name it. The names of
// Laravel's stores, database and memory, are taken.
func (r *Registrar) FeatureStore(name string, store feature.Store) {
	r.featureStores = addStore(r, "feature", r.featureStores, name, store, "database", "memory")
}

// addStore adds store to stores under name, unless name is one of
// Laravel's or another package's, or store is nil.
func addStore[S any](r *Registrar, kind string, stores map[string]S, name string, store S, laravel ...string) map[string]S {
	_, taken := stores[name]
	switch {
	case any(store) == nil:
		r.problems = append(r.problems, fmt.Errorf("the %s store %s is nil: give it the store's value", kind, name))
	case name == "" || slices.Contains(laravel, name):
		r.problems = append(r.problems, fmt.Errorf("the %s store name %q is Laravel's: give the package's store a name of its own", kind, name))
	case taken:
		r.problems = append(r.problems, fmt.Errorf("the %s store %s is already taken by another package", kind, name))
	default:
		if stores == nil {
			stores = map[string]S{}
		}
		stores[name] = store
	}

	return stores
}

// storeNames lists Laravel's store names, then the stores packages added,
// for an error about a setting that names none of them, such as "memory,
// database, or vault".
func storeNames[S any](laravel []string, packages map[string]S) string {
	names := slices.Concat(laravel, slices.Sorted(maps.Keys(packages)))
	if len(names) == 1 {
		return names[0]
	}

	return strings.Join(names[:len(names)-1], ", ") + ", or " + names[len(names)-1]
}

// LogHandler sends the application's log records through a handler of the
// package's own, such as one that sends errors to a tracker. wrap receives
// the application's handler, and returns the handler that receives every
// record first, which passes each on to next:
//
//	app.LogHandler(func(next slog.Handler) slog.Handler {
//		return slog.NewMultiHandler(next, tracker.Handler(slog.LevelError))
//	})
//
// The handler receives each record with the context it was logged with,
// so web.RequestID(ctx) returns the request's ID. Handlers of later
// packages receive the records first.
func (r *Registrar) LogHandler(wrap func(next slog.Handler) slog.Handler) {
	r.logHandlers = append(r.logHandlers, wrap)
}

// Errors customizes how the application reports and renders errors, as
// [Options.Errors] does, such as to keep a card number out of old input or
// to render a declined card as JSON:
//
//	app.Errors(web.Errors{
//		Ignore:    func(err error) bool { return errors.Is(err, ErrCardDeclined) },
//		DontFlash: []string{"card.number", "card.cvc"},
//	})
//
// The application's own Errors apply after every package's: its Render
// runs first, and a nil response falls back to each package's Render in
// turn, while its Respond sees the response that the packages' Respond
// returned. Every Report runs, an error that any Ignore matches isn't
// reported, and every DontFlash field stays out of old input.
func (r *Registrar) Errors(errs web.Errors) {
	r.errorHandlers = append(r.errorHandlers, errs)
}

// errors returns the application's error handling, after the packages'.
func (r *Registrar) errors(own web.Errors) web.Errors {
	all := append(slices.Clone(r.errorHandlers), own)
	if len(all) == 1 {
		return own
	}
	// Render asks the application first, so it reads the list backwards.
	slices.Reverse(all)

	combined := web.Errors{
		Ignore: func(err error) bool {
			return slices.ContainsFunc(all, func(e web.Errors) bool { return e.Ignore != nil && e.Ignore(err) })
		},
		Report: func(ctx context.Context, err error) {
			for _, e := range slices.Backward(all) {
				if e.Report != nil {
					e.Report(ctx, err)
				}
			}
		},
		Render: func(req *web.Request, err error) *web.Response {
			for _, e := range all {
				if e.Render != nil {
					if res := e.Render(req, err); res != nil {
						return res
					}
				}
			}

			return nil
		},
		Respond: func(req *web.Request, res *web.Response, err error) *web.Response {
			for _, e := range slices.Backward(all) {
				if e.Respond != nil {
					res = e.Respond(req, res, err)
				}
			}

			return res
		},
	}
	for _, e := range all {
		combined.DontFlash = append(combined.DontFlash, e.DontFlash...)
	}

	return combined
}

// ViewFuncs adds functions to every view, such as the application's and
// the package's own, alongside [Options.ViewFuncs]. They take ctx, the
// context of each render, from the closure. A function of the same name
// as one of Laravel's replaces it, and the application's replace the
// package's.
func (r *Registrar) ViewFuncs(funcs func(ctx context.Context) template.FuncMap) {
	r.viewFuncs = append(r.viewFuncs, funcs)
}

// logger returns logger, with its handler wrapped by the packages' log
// handlers.
func (r *Registrar) logger(logger *slog.Logger) *slog.Logger {
	if len(r.logHandlers) == 0 {
		return logger
	}
	handler := logger.Handler()
	for _, wrap := range r.logHandlers {
		handler = wrap(handler)
	}

	return slog.New(handler)
}

func (r *Registrar) namespace(kind string, into map[string]fs.FS, namespace string, files fs.FS) {
	switch {
	case namespace == "" || strings.ContainsAny(namespace, "/:."):
		r.problems = append(r.problems, fmt.Errorf("the %s namespace %q isn't a name: use letters, digits, dashes, and underscores", kind, namespace))
	case into[namespace] != nil:
		r.problems = append(r.problems, fmt.Errorf("the %s namespace %s is already taken by another package", kind, namespace))
	default:
		into[namespace] = files
	}
}

// register runs each package's Register in order. The error names each
// package that failed.
func register(packages []Package, env *config.Env, cfg *config.Config) (*Registrar, error) {
	registrar := &Registrar{
		env:    env,
		cfg:    cfg,
		assets: map[string]fs.FS{},
		views:  map[string]fs.FS{},

		queueConnections: map[string]queue.Connection{},
	}

	var errs []error
	for i, pkg := range packages {
		if pkg == nil || reflect.ValueOf(pkg).Kind() == reflect.Pointer && reflect.ValueOf(pkg).IsNil() {
			errs = append(errs, fmt.Errorf("laravel: Options.Packages[%d] is nil: list the value that the package's constructor returns, such as inspire.New()", i))
			continue
		}
		registrar.problems = nil
		registered := len(registrar.services)
		if err := pkg.Register(registrar); err != nil {
			registrar.problems = append(registrar.problems, err)
		}
		for _, s := range registrar.services[registered:] {
			if slices.ContainsFunc(registrar.services[:registered], func(other any) bool { return reflect.TypeOf(other) == reflect.TypeOf(s) }) {
				registrar.problems = append(registrar.problems, fmt.Errorf("its services are a %T, as another package's are: give them a type of the package's own", s))
			}
		}
		for _, problem := range registrar.problems {
			errs = append(errs, fmt.Errorf("laravel: the package %T: %w", pkg, problem))
		}
	}

	return registrar, errors.Join(errs...)
}
