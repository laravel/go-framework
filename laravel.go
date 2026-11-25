// Package laravel builds a Laravel application: an [http.Handler] made of
// your routes, Laravel's default middleware, and your configuration.
//
// An application describes itself with [Options], and main runs it:
//
//	func main() {
//		laravel.Run(laravel.Options{
//			Routes: laravel.Routes{Web: routes.Web, API: routes.API, Health: "/up"},
//		})
//	}
//
// [Run] reads the command from the command line, such as serve, which is the
// default, migrate, or one of the application's own [Command] values. The
// application is also a plain handler, so [http.Server] and
// [net/http/httptest] take it as it is.
package laravel

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"

	"go.opentelemetry.io/otel/trace"

	"github.com/laravel/go-framework/cache"
	"github.com/laravel/go-framework/config"
	"github.com/laravel/go-framework/crypt"
	"github.com/laravel/go-framework/db"
	"github.com/laravel/go-framework/event"
	"github.com/laravel/go-framework/feature"
	"github.com/laravel/go-framework/head"
	"github.com/laravel/go-framework/httpclient"
	"github.com/laravel/go-framework/internal/authguard"
	"github.com/laravel/go-framework/internal/scope"
	"github.com/laravel/go-framework/lottery"
	"github.com/laravel/go-framework/mail"
	"github.com/laravel/go-framework/middleware"
	"github.com/laravel/go-framework/model"
	"github.com/laravel/go-framework/notification"
	"github.com/laravel/go-framework/process"
	"github.com/laravel/go-framework/queue"
	"github.com/laravel/go-framework/redis"
	"github.com/laravel/go-framework/routing"
	"github.com/laravel/go-framework/schedule"
	"github.com/laravel/go-framework/session"
	"github.com/laravel/go-framework/slack"
	"github.com/laravel/go-framework/sms"
	"github.com/laravel/go-framework/storage"
	"github.com/laravel/go-framework/web"
	"github.com/laravel/go-framework/workflow"
)

// Version is the framework's version.
const Version = "0.1.0"

// Options describe an application. Every field is optional.
type Options struct {
	// Config is the application's configuration. Nil loads it from Env.
	Config *config.Config
	// Configure changes Laravel's configuration for settings that an
	// environment variable can't hold well, such as a second database or a
	// storage disk of your own. It runs on the configuration that Laravel
	// built, or that laraveltest built for a test, after packages have
	// registered, with the environment that the application's own settings
	// come from:
	//
	//	Configure: func(cfg *config.Config, env *config.Env) {
	//		cfg.Database.Connections = map[string]config.Connection{
	//			"reporting": {URL: env.String("REPORTING_DATABASE_URL", "")},
	//		}
	//	},
	//
	// A variable that Configure reads and can't parse stops [New], as the
	// application's own settings do.
	Configure func(cfg *config.Config, env *config.Env)
	// Env is the environment that Laravel reads its configuration from when
	// Config is nil, and that packages read their own settings from. Nil
	// reads the process's environment and the .env file in the
	// application's root directory.
	Env *config.Env
	// Packages are the packages the application installs, which add their
	// routes, middleware, assets, migrations, and commands. Each
	// registers in order, before the rest of these options apply, so the
	// application has the last word.
	Packages []Package
	// Routes are the application's routes.
	Routes Routes
	// Middleware changes the middleware the application runs. It receives
	// Laravel's defaults.
	Middleware func(m *Middleware, cfg *config.Config)
	// Users registers custom [auth.Users] implementations, one per user type
	// that needs custom lookups, such as leaving out suspended accounts:
	//
	//	Users: []laravel.UserProvider{laravel.Users[models.User](models.Users{})},
	//
	// Laravel uses the registered provider on every route: logins through
	// auth.Session, routes authenticated by auth.Via, password resets, and
	// email verification. Any user type without a registered provider uses
	// [auth.ModelUsers]. Registering two providers for the same user type
	// stops the application from starting.
	Users []UserProvider
	// Views are the application's views, the html/template files in
	// resources/views, which the skeleton embeds as resources.Views. A
	// file's path without its extension and with dots for slashes names it,
	// as in posts.show, and a file in vendor/mail replaces one of Laravel's
	// mail components. In debug mode,
	// views are read from resources/views on disk, so an edit shows
	// without a restart.
	Views fs.FS
	// ViewFuncs returns the application's own functions for its views,
	// which take ctx, the context of each render, from the closure:
	//
	//	ViewFuncs: func(ctx context.Context) template.FuncMap {
	//		return template.FuncMap{"team": func() *models.Team { return shared.Team(ctx) }}
	//	},
	//
	// A function of the same name as one of Laravel's replaces it.
	ViewFuncs func(ctx context.Context) template.FuncMap
	// Errors customizes how errors are reported and rendered.
	Errors web.Errors
	// Head is the head metadata every page starts from, such as a
	// description and social tags. See package head.
	Head head.Config
	// Logger receives the request log and reported errors. Nil logs to
	// the channels that LOG_CHANNEL lists, as config.Log describes.
	//
	// The request log has one info line per request, with its status and
	// duration. A request whose client left before the response was ready
	// shows nginx's status 499, which no client receives.
	Logger *slog.Logger
	// LogHandler sends the application's log records through a handler of
	// your own, alongside the channels or Logger, such as one that sends
	// errors to a tracker. It receives the application's handler, and
	// returns the handler that receives every record first, which passes
	// each on to next:
	//
	//	LogHandler: func(next slog.Handler, env *config.Env) (slog.Handler, error) {
	//		return slog.NewMultiHandler(next, web.LogHandler(tracker.Handler(slog.LevelError))), nil
	//	},
	//
	// It runs once, before the application's services are built, and
	// receives the records before the handlers that packages add. An
	// error stops the application from starting.
	LogHandler func(next slog.Handler, env *config.Env) (slog.Handler, error)
	// Drivers are the database drivers the application may connect with,
	// such as postgres.Driver. DATABASE_URL's scheme picks one.
	Drivers []db.Driver
	// QueryListener is called after each query that runs without an
	// error, on every database connection, such as to log slow queries.
	QueryListener db.Listener
	// Cache is the store the cache keeps its values in, such as a store of
	// your own. Nil uses the store that CACHE_STORE names.
	Cache cache.Store
	// CacheStores are the application's own cache stores, by name, such as
	// a Memcached store. CACHE_STORE, CACHE_FAILOVER_STORES, and
	// cache.Named may name one, and one with the name of a built-in store,
	// such as redis, replaces it.
	CacheStores map[string]cache.Store
	// Migrations are the application's migrations, which the migrate
	// commands run. The skeleton lists them in database/migrations.
	Migrations []db.Migration
	// Seeders are the application's seeders, which db:seed runs in order.
	// The skeleton lists them in database/seeders.
	Seeders []Seeder
	// Commands are the application's own commands, which it runs by name
	// as it runs migrate. One with the same name as a package's command
	// replaces it.
	Commands []Command
	// DB is the application's database, which [App.Close] closes. Nil
	// opens the one DATABASE_URL names. laraveltest.RefreshDatabase sets it
	// to a test's transaction.
	DB *db.DB
	// Morphs are a value of each model that a polymorphic relationship's
	// type column may name, such as models.Post{}, so a morph_to
	// relationship can find a model's type by its morph name.
	Morphs []any

	// Listeners are the application's event listeners, which run when it
	// dispatches their events. The skeleton lists them in listeners.All.
	// Each runs after the listeners that packages register.
	Listeners []Listener
	// Features are the application's feature flags, which feature.Active
	// checks and feature:purge keeps when it's given --except-defined. The
	// skeleton lists them in features.All.
	Features []feature.Definition
	// FeatureStore is the store that feature values are kept in, such as a
	// Redis store of your own. Nil uses the store that FEATURE_STORE names.
	FeatureStore feature.Store
	// Mailers are the application's own mailers, by name, such as a
	// transport for another provider. MAIL_MAILER may name one, and one
	// with the name of a built-in mailer, such as smtp, replaces it.
	Mailers map[string]mail.Transport
	// SlackActions are a value of each action type that the application's
	// Slack buttons and menus run, such as actions.Refund{}, so
	// slack.Interactions and the queue worker can find an action by its
	// name. Packages add theirs with [Registrar.SlackActions]. See
	// [slack.Action].
	SlackActions []slack.Action
	// Jobs are a value of each job and callback type the application
	// dispatches, such as jobs.ProcessPodcast{}, so a worker can find a
	// job's type by its name. The skeleton lists them in jobs.All.
	Jobs []any
	// Workflows are a value of each workflow type the application starts,
	// such as workflows.OnboardUser{}, so a worker can find a run's
	// workflow by its name. See package workflow.
	Workflows []any
	// WorkflowStore is the store that workflow runs are kept in, such as a
	// store of your own. Nil uses the store that WORKFLOW_STORE names.
	WorkflowStore workflow.Store
	// Services builds the application's own services, such as the clients
	// of the APIs it calls. [New] calls it once, after the application's
	// own services exist, with the application's environment. A service
	// may hold a client that a function of package httpclient started,
	// which sends each request with the client of the application in the
	// request's ctx, so fakes answer it in tests. The skeleton builds them in
	// package services and passes the constructor through [BuildServices],
	// and its services.From returns them from a context with [ServicesOf],
	// so a handler reaches them as services.From(r), and a job, command, or
	// listener as services.From(ctx). Tests build the same services from
	// the test's environment, and a test replaces one by setting its field,
	// as in services.From(client.Context()).Billing = fakeBilling.
	Services func(env *config.Env, app *App) any
	// QueueConnections add queue connections, or replace the ones in
	// config.Queue.Connections, by name, such as a connection with a
	// driver of your own.
	QueueConnections map[string]queue.Connection

	// NotificationChannels are notification channels of the application's
	// own, such as one for Discord, alongside those its packages add. See
	// [notification.NewChannel].
	NotificationChannels []notification.Channel

	// HTTP configures the application's HTTP client, which package
	// httpclient's functions send with. It receives Laravel's client, and
	// returns the one the application uses, such as one with a shorter
	// timeout or hooks. Start from the client it receives, so fakes still
	// answer its requests in tests.
	HTTP func(client *httpclient.Client) *httpclient.Client
	// Lottery decides the application's lottery draws in place of chance,
	// such as lottery.AlwaysWin in tests. laraveltest.Lottery sets it.
	Lottery lottery.Results

	// Ticks run at an interval inside each server process, alongside the
	// ticks that packages add. Only the serve command runs them.
	Ticks []Tick
	// Schedule defines the application's scheduled tasks, after those that
	// packages define. Its ctx carries the application, so the tasks'
	// arguments may come from config.From(ctx). The skeleton defines it in
	// commands.Schedule.
	Schedule func(ctx context.Context, s *schedule.Schedule)

	// TracerProvider exports the application's traces in place of the OTLP
	// exporter that the OTEL_* variables configure, such as an
	// OpenTelemetry SDK provider with an exporter of your own. [App.Close]
	// shuts it down when it has a Shutdown method. See package tracing.
	TracerProvider trace.TracerProvider
}

// Routes are an application's routes.
type Routes struct {
	// Web registers the routes that browsers visit. They run the web
	// middleware: encrypted cookies, sessions, and CSRF protection. It
	// receives the application's configuration, so some routes may be
	// registered only in some environments.
	Web func(route *routing.Router, cfg *config.Config)
	// API registers the stateless routes, under APIPrefix. They run the
	// API middleware and answer errors as JSON. A path under the prefix
	// that matches no route answers with a JSON 404. It receives the
	// configuration as Web does.
	API func(route *routing.Router, cfg *config.Config)
	// APIPrefix is the path the API routes are under, such as /api/v1.
	// Empty means /api.
	APIPrefix string
	// Bare registers routes that run neither the web nor the API
	// middleware, such as webhooks that need no session, under no prefix.
	// It receives the configuration as Web does.
	Bare func(route *routing.Router, cfg *config.Config)
	// Health is the path of the health check, such as /up. It answers GET
	// requests with a 200 before any middleware runs, on any host, and logs
	// them at the debug level. A GET route at the same path could never run,
	// so it's an error when the application starts. Empty means there is
	// none.
	Health string

	// Channels authorizes subscriptions to the application's private and
	// presence channels. Browsers ask at POST /broadcasting/auth, which
	// runs the web middleware.
	Channels func(channel *routing.Channels)
}

// An App is a Laravel application. It answers requests as an
// [http.Handler], and [App.Run] runs its commands.
type App struct {
	kernel *web.Kernel
	router *routing.Router
	// root is the directory that holds the .env file.
	root string

	migrations  []db.Migration
	seeders     []Seeder
	drivers     []db.Driver
	ownCommands []Command
	// viewNamespaces are the views of Laravel and its packages, which
	// vendor:publish copies.
	viewNamespaces map[string]fs.FS

	stop func()
	// logs are the daily log channel's files, or nil.
	logs *dailyFiles

	ticks    []Tick
	schedule *schedule.Schedule
	// background is the work that Background and r.Background start.
	background group

	// stopTracing exports the spans still waiting, or is nil when the
	// tracer provider has no Shutdown.
	stopTracing func(ctx context.Context) error
}

// New returns the application that options describe. It fails when the
// configuration is invalid or the routes can't work together, and the
// error lists every problem.
func New(options Options) (*App, error) {
	// The queue and the broadcaster hold the application for the jobs and
	// broadcasts they run later, so it exists before they're built.
	app := new(App)
	root := config.Root()
	cfg, env, packages, prepareErr := prepare(options, root)

	logger := options.Logger
	var logs *dailyFiles
	var loggerErr error
	if logger == nil {
		logger, logs, loggerErr = newLogger(cfg)
	}
	logger = packages.logger(logger)
	if options.LogHandler != nil && prepareErr == nil {
		handler, err := options.LogHandler(logger.Handler(), env)
		if err != nil {
			loggerErr = errors.Join(loggerErr, fmt.Errorf("laravel: Options.LogHandler: %w", err))
		} else {
			logger = slog.New(handler)
		}
	}

	conn, dbErr := options.DB, error(nil)
	if conn == nil && cfg.Database.URL != "" {
		if conn, dbErr = openDatabase(cfg, logger, options.Drivers, options.QueryListener); dbErr != nil {
			conn = db.Unavailable(dbErr)
		}
	}

	connections, connectionsErr := openConnections(cfg, logger, options.Drivers, options.QueryListener)

	cacheConn, cacheConnErr := storeConnection(conn, connections, "DB_CACHE_CONNECTION", cfg.Cache.Connection)
	redisConnections := redis.New(cfg.Redis)
	cacheStores := map[string]cache.Store{}
	maps.Copy(cacheStores, packages.cacheStores)
	maps.Copy(cacheStores, options.CacheStores)
	appCache, cacheErr := cacheStore(cfg, cacheConn, redisConnections, cacheStores, options.Cache)
	namedCache := namedCaches(cfg, cacheConn, redisConnections, cacheStores, appCache)
	sessionConn, sessionConnErr := storeConnection(conn, connections, "SESSION_CONNECTION", cfg.Session.Connection)
	m, sessionsErr := newMiddleware(cfg, sessionConn, redisConnections, packages.sessionStores, packages.middleware, options.Middleware)
	featureConn, featureConnErr := storeConnection(conn, connections, "DB_FEATURE_CONNECTION", cfg.Features.Connection)
	appFeatures, featuresErr := newFeatures(cfg, featureConn, slices.Concat(packages.features, options.Features), packages.featureStores, options.FeatureStore)
	disks, storageErr := storage.New(cfg.Filesystems, cfg.App.BasePath, logger)
	if conn == nil {
		conn = db.Unavailable(errNoDatabase)
	}
	// Broadcasting listens first, so browsers hear of an event before slow
	// listeners run. A failed broadcast doesn't stop them: a WebSocket push
	// mustn't cost the email another listener sends.
	broadcaster, broadcastErr := newBroadcaster(cfg, logger, app)
	listeners := slices.Concat(packages.listeners, options.Listeners)
	events := event.New(append([]event.Listener{event.Listen(broadcaster.Event).ContinueOnError()}, bind(listeners)...))
	encrypter, _ := crypt.New(cfg.App.Key, cfg.App.Cipher, cfg.App.PreviousKeys...)
	conn = conn.WithEncrypter(encrypter).WithMorphs(options.Morphs...)
	for name, other := range connections {
		connections[name] = other.WithEncrypter(encrypter).WithMorphs(options.Morphs...)
	}
	proxies, proxiesErr := web.ParseProxies(m.Proxies...)

	router := newRouter(cfg, m, packages, options)
	public := cfg.App.PublicPath()

	// app has no commands of its own yet, so these are Laravel's.
	ownCommands, commandsErr := checkCommands(packages.commands, options.Commands, app.commands(""))

	health := options.Routes.Health
	if health != "" {
		health = "/" + strings.Trim(health, "/")
	}

	handler, routesErr := router.Handler()
	jobs := slices.Concat(
		[]any{deliverBroadcast{}, deliverMail{}, deliverNotification{}, deliverSMS{}, runSlackAction{}},
		workflow.Jobs(),
		packages.jobs,
		options.Jobs,
		queuedJobs(listeners),
	)
	built := base{cfg: cfg, logger: logger, db: conn, connections: connections, redis: redisConnections, cache: appCache, namedCache: namedCache}
	jobQueue, queueErr := newQueue(built, app, jobs, packages.queueConnections, options)
	listenersErr := checkListeners(listeners, jobQueue)
	workflows, workflowsErr := newWorkflows(built, packages, options)
	namespaces := viewNamespaces(packages.views)
	appViews, viewsErr := newViews(cfg, namespaces, packages.viewFuncs, options)
	mailer, mailErr := newMailer(cfg, logger, disks, app, packages.mailers, appViews, options)
	texter, smsErr := newTexter(cfg, logger, app)
	bot, slackErr := slack.New(slack.Options{Actions: slices.Concat(packages.slackActions, options.SlackActions), Queue: app.queueSlackAction, Logger: logger})
	notifier, notifierErr := notification.New(notification.Options{
		Mailer:   mailer,
		Channels: slices.Concat([]notification.Channel{sms.Channel.OnConnection(cfg.SMS.QueueConnection).OnQueue(cfg.SMS.Queue), slack.Channel}, packages.notificationChannels, options.NotificationChannels),
		Queue:    app.queueNotification,
	})
	httpClient := httpclient.New(httpclient.Options{BasePath: cfg.App.BasePath, Logger: logger, UserAgent: "Laravel-Go/" + Version})
	if options.HTTP != nil {
		httpClient = options.HTTP(httpClient)
	}
	ticks := slices.Concat(packages.ticks, options.Ticks)
	ticksErr := checkTicks(ticks)
	users, usersErr := usersByType(options.Users)
	err := errors.Join(
		ticksErr,
		usersErr,
		prepareErr,
		loggerErr,
		dbErr,
		connectionsErr,
		cacheConnErr,
		cacheErr,
		sessionConnErr,
		sessionsErr,
		proxiesErr,
		routesErr,
		hiddenByHealth(router, health),
		authguard.CheckPages(router.Lookup),
		commandsErr,
		featureConnErr,
		featuresErr,
		broadcastErr,
		storageErr,
		viewsErr,
		mailErr,
		smsErr,
		slackErr,
		queueErr,
		notifierErr,
		listenersErr,
		workflowsErr,
		checkQueueConnections(cfg, jobQueue),
	)
	if err != nil {
		_ = conn.Close()
		for _, other := range connections {
			_ = other.Close()
		}
		_ = redisConnections.Close()
		return nil, err
	}

	stop := make(chan struct{})

	*app = App{
		kernel: &web.Kernel{
			Config:    cfg,
			Handler:   handler.Through(m.Global...),
			Errors:    packages.errors(options.Errors),
			Head:      options.Head,
			Logger:    logger,
			Proxies:   proxies,
			Health:    health,
			Routes:    router.Lookup,
			RouteKey:  model.RouteKey,
			AssetHash: router.AssetHash,
			Views:     appViews,
			Public:    public,
			Stop:      stop,

			DB:          conn,
			Connections: connections,
			Events:      events,
			Redis:       redisConnections,
			Cache:       appCache,
			NamedCache:  namedCache,

			Features:  appFeatures,
			Broadcast: broadcaster,
			Storage:   disks,
			Mailer:    mailer,
			SMS:       texter,
			Slack:     bot,
			Queue:     jobQueue,
			Notifier:  notifier,
			HTTP:      httpClient,
			Process:   process.New(process.Options{BasePath: cfg.App.BasePath, Logger: logger}),
			Lottery:   options.Lottery,

			Users:    users,
			Services: slices.Concat(packages.services, []any{workflows}),

			Background: app.background.start,
		},
		router: router,
		root:   root,

		migrations:     slices.Concat(packages.migrations, options.Migrations),
		seeders:        seeders(packages.seeders, options.Seeders),
		drivers:        options.Drivers,
		viewNamespaces: namespaces,
		ownCommands:    ownCommands,

		stop: sync.OnceFunc(func() { close(stop) }),
		logs: logs,

		ticks: ticks,
	}
	if err := app.startTracing(cfg, logger, options.TracerProvider); err != nil {
		_ = app.Close()
		return nil, err
	}
	if options.Services != nil {
		// The environment's problems before now stopped New above, so any
		// problem now is a variable that the services read.
		app.kernel.Services = append(app.kernel.Services, options.Services(env, app))
		if err := env.Err(); err != nil {
			_ = app.Close()
			return nil, err
		}
	}
	if err := app.buildSchedule(append(packages.schedules, options.Schedule)...); err != nil {
		_ = app.Close()
		return nil, err
	}

	return app, nil
}

// ServeHTTP answers a request.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.kernel.ServeHTTP(w, r)
}

// Config returns the application's configuration. Code that has a context,
// such as a handler, a job, or a command, uses config.From(ctx).
func (a *App) Config() *config.Config {
	return a.kernel.Config
}

// Context returns a copy of ctx that carries the application, for code
// that holds the application but runs outside a request, a job, or a
// command, such as a main of your own:
//
//	ctx := app.Context(context.Background())
//	name := config.From(ctx).App.Name
//
// Requests, jobs, listeners, commands, scheduled tasks, ticks, and seeders
// receive a context that carries it already.
func (a *App) Context(ctx context.Context) context.Context {
	return a.kernel.Context(ctx)
}

// Close exports the spans still waiting, within five seconds, and closes
// the application's database and Redis connections, the queue drivers that
// hold connections of their own, and the daily log file.
func (a *App) Close() error {
	errs := []error{a.shutDownTracing(), a.kernel.DB.Close(), a.kernel.Queue.Close(), a.kernel.Redis.Close()}
	for _, conn := range a.kernel.Connections {
		errs = append(errs, conn.Close())
	}
	if a.logs != nil {
		errs = append(errs, a.logs.Close())
	}

	return errors.Join(errs...)
}

// Routes returns the application's routes in the order they were
// registered, followed by its fallbacks.
func (a *App) Routes() []web.Route {
	return a.router.Routes()
}

// BuildServices adapts the constructor of the application's own services
// to [Options.Services]. The application holds a pointer to what build
// returns:
//
//	Services: laravel.BuildServices(services.New),
func BuildServices[S any](build func(env *config.Env, app *App) S) func(env *config.Env, app *App) any {
	return func(env *config.Env, app *App) any {
		s := build(env, app)

		return &s
	}
}

// ServicesOf returns the services of type T that ctx's application holds:
// its own, which [Options.Services] built, or a package's, which it
// registered with [Registrar.Services]. The skeleton's services.From and a
// package's From, such as inspire.From, wrap it:
//
//	func From(ctx context.Context) *Services {
//		return laravel.ServicesOf[*Services](ctx)
//	}
//
// It panics when the application holds no services of type T, or when ctx
// doesn't carry the application.
func ServicesOf[T any](ctx context.Context) T {
	for _, s := range scope.Get[interface{ Services() []any }](ctx, "laravel.ServicesOf").Services() {
		if found, ok := s.(T); ok {
			return found
		}
	}
	panic(fmt.Sprintf("laravel: the application has no services of type %s: build them in laravel.Options.Services, or install the package that registers them in laravel.Options.Packages", reflect.TypeFor[T]()))
}

// A base is what New builds first, for the services that it builds on
// them: the configuration, the logger, the databases, Redis, and the
// cache.
type base struct {
	cfg         *config.Config
	logger      *slog.Logger
	db          *db.DB
	connections map[string]*db.DB
	redis       *redis.Connections
	cache       *cache.Cache
	namedCache  func(name string) (*cache.Cache, error)
}

// connection returns the database that variable names, as storeConnection
// does.
func (b base) connection(variable, name string) (*db.DB, error) {
	return storeConnection(b.db, b.connections, variable, name)
}

// errNoDatabase is the error of every query in an application without
// DATABASE_URL.
var errNoDatabase = errors.New("laravel: the application has no database: set DATABASE_URL, such as postgres://postgres@127.0.0.1/laravel")

// openDatabase opens the database DATABASE_URL names.
func openDatabase(cfg *config.Config, logger *slog.Logger, drivers []db.Driver, listener db.Listener) (*db.DB, error) {
	return db.Open(db.Config{
		URL:            cfg.Database.URL,
		BasePath:       cfg.App.BasePath,
		MaxConnections: cfg.Database.MaxConnections,
		ReadHosts:      cfg.Database.ReadHosts,
		Sticky:         cfg.Database.Sticky,
		TimePrecision:  cfg.Database.TimePrecision,
		MaxLifetime:    cfg.Database.MaxLifetime,
		Name:           cmp.Or(cfg.Database.Default, "default"),
		Logger:         logger,
		Listener:       listener,
	}, drivers...)
}

// openConnections opens the named connections in config.Database.Connections.
// Like the default database, a connection doesn't connect until its first
// query.
func openConnections(cfg *config.Config, logger *slog.Logger, drivers []db.Driver, listener db.Listener) (map[string]*db.DB, error) {
	connections := map[string]*db.DB{}
	var errs []error
	for name, connection := range cfg.Database.Connections {
		if connection.URL == "" {
			connections[name] = db.Unavailable(fmt.Errorf("laravel: the database connection %s has no URL: set it in config.Database.Connections", name))
			continue
		}

		conn, err := db.Open(db.Config{
			URL:            connection.URL,
			BasePath:       cfg.App.BasePath,
			MaxConnections: connection.MaxConnections,
			ReadHosts:      connection.ReadHosts,
			Sticky:         connection.Sticky,
			TimePrecision:  connection.TimePrecision,
			MaxLifetime:    connection.MaxLifetime,
			Name:           name,
			Logger:         logger,
			Listener:       listener,
		}, drivers...)
		if err != nil {
			errs = append(errs, fmt.Errorf("the database connection %s: %w", name, err))
			continue
		}
		connections[name] = conn
	}

	return connections, errors.Join(errs...)
}

// Migrations returns the migrations of the application that options
// describe: its own and those its packages add. Packages register to find
// them, as they do in [New]. laraveltest.RefreshDatabase uses it to build
// the test database before the application.
func Migrations(options Options) ([]db.Migration, error) {
	_, _, packages, err := prepare(options, config.Root())
	if err != nil {
		return nil, err
	}

	return slices.Concat(packages.migrations, options.Migrations), nil
}

// prepare returns the application's configuration, the environment that
// its packages and services read, and what its packages registered. The
// error lists the environment's invalid variables, which keep their
// defaults, and every package that failed to register.
func prepare(options Options, root string) (*config.Config, *config.Env, *Registrar, error) {
	// The environment is read only when something reads it: Laravel for a
	// configuration of its own, and the options that receive it.
	env := options.Env
	if env == nil && (options.Config == nil || len(options.Packages) > 0 || options.Services != nil || options.Configure != nil || options.LogHandler != nil) {
		env = config.ReadEnv(root)
	}

	cfg := options.Config
	if cfg == nil {
		cfg = config.FromEnv(env)
	}
	own := *cfg
	if !filepath.IsAbs(own.App.BasePath) {
		own.App.BasePath = filepath.Join(root, own.App.BasePath)
	}

	packages, packagesErr := register(options.Packages, env, &own)
	if options.Configure != nil {
		options.Configure(&own, env)
	}
	var envErr error
	if env != nil {
		envErr = env.Err()
	}
	defaultErr := useDefaultConnection(&own.Database)

	return &own, env, packages, errors.Join(envErr, packagesErr, defaultErr)
}

// useDefaultConnection makes the connection that DB_CONNECTION names the
// default database, in place of DATABASE_URL's.
func useDefaultConnection(database *config.Database) error {
	if database.Default == "" {
		return nil
	}
	connection, ok := database.Connections[database.Default]
	if !ok {
		return fmt.Errorf("laravel: DB_CONNECTION is set to %q, which isn't a connection in config.Database.Connections", database.Default)
	}
	database.URL, database.MaxConnections, database.ReadHosts, database.Sticky = connection.URL, connection.MaxConnections, connection.ReadHosts, connection.Sticky
	database.TimePrecision, database.MaxLifetime = connection.TimePrecision, connection.MaxLifetime

	return nil
}

// Middleware is the middleware an application runs, apart from what its
// routes add. [Options.Middleware] receives Laravel's defaults and changes
// them:
//
//	Middleware: func(m *laravel.Middleware, cfg *config.Config) {
//		m.Web.Append(web.MiddlewareFunc(shareLocale))
//		m.Replace(middleware.ValidateCSRFToken{Except: []string{"webhooks/*"}})
//		m.Proxies = []string{"10.0.0.0/8"}
//	},
type Middleware struct {
	// Global runs on every request, before routing.
	Global web.Stack
	// Web runs on the routes of [Routes.Web].
	Web web.Stack
	// API runs on the routes of [Routes.API].
	API web.Stack
	// Proxies are the addresses and networks of the proxies whose
	// X-Forwarded-* headers are believed, such as 10.0.0.0/8. A * trusts
	// every proxy. On Laravel Cloud the default is *.
	Proxies []string
}

// Replace swaps the middleware of the same type as replacement for it,
// wherever it runs, keeping its place.
func (m *Middleware) Replace(replacement web.Middleware) {
	m.Global.Replace(replacement)
	m.Web.Replace(replacement)
	m.API.Replace(replacement)
}

// Remove takes every middleware of the same type as one of the given out,
// wherever it runs.
func (m *Middleware) Remove(middleware ...web.Middleware) {
	m.Global.Remove(middleware...)
	m.Web.Remove(middleware...)
	m.API.Remove(middleware...)
}

// newMiddleware returns Laravel's default middleware as the packages, then
// the Middleware option, change it.
func newMiddleware(cfg *config.Config, conn *db.DB, redisConnections *redis.Connections, sessionStores map[string]session.Store, packages []func(m *Middleware), change func(m *Middleware, cfg *config.Config)) (*Middleware, error) {
	store, err := sessionStore(cfg, conn, redisConnections, sessionStores)
	m := &Middleware{
		Global: web.Stack{
			middleware.SecurityHeaders{},
			middleware.TrustHosts{},
			middleware.HandleCORS{},
			middleware.PreventRequestsDuringMaintenance{},
			middleware.SpoofMethods{},
			middleware.TrimStrings{},
			middleware.ConvertEmptyStrings{},
		},
		Web: web.Stack{
			middleware.EncryptCookies{},
			middleware.StartSession{Store: store},
			middleware.ValidateCSRFToken{},
		},
	}
	if cfg.App.Cloud {
		m.Proxies = []string{"*"}
	}

	for _, change := range packages {
		change(m)
	}
	if change != nil {
		change(m, cfg)
	}
	// An unknown driver is fine once the app has replaced StartSession
	// with one that has its own store.
	if !keepsCookieSessions(m) {
		err = nil
	}

	return m, err
}

// storeConnection returns the database that a session or cache store keeps
// its data in: the connection that variable names, or the default database
// when it names none. A nil conn means the application has no database.
func storeConnection(conn *db.DB, connections map[string]*db.DB, variable, name string) (*db.DB, error) {
	if name == "" {
		return conn, nil
	}
	if named, ok := connections[name]; ok {
		return named, nil
	}

	return conn, fmt.Errorf("laravel: %s is set to %q, which isn't a connection in config.Database.Connections", variable, name)
}

// newFeatures returns the application's features, in its own store or else
// the one FEATURE_STORE names, which may be one of packages. A nil conn
// means the application has no database.
func newFeatures(cfg *config.Config, conn *db.DB, flags []feature.Definition, packages map[string]feature.Store, store feature.Store) (*feature.Features, error) {
	switch name := cfg.Features.Store; {
	case store != nil:
	case packages[name] != nil:
		store = packages[name]
	case name == "memory" || name == "" && conn == nil:
		store = feature.NewMemoryStore()
	case name == "database" && conn == nil:
		return nil, errors.New("laravel: FEATURE_STORE is set to database, but the application has no database: set DATABASE_URL")
	case name == "database" || name == "":
		store = feature.NewDatabaseStore(conn, cfg.Features.Table)
	default:
		return nil, fmt.Errorf("laravel: FEATURE_STORE is set to %q, which isn't a feature store: use %s, or set Options.FeatureStore to a store of your own", name, storeNames([]string{"database", "memory"}, packages))
	}

	return feature.New(store, flags...)
}

// sessionStore returns the store SESSION_DRIVER names, which may be one of
// packages. Nil is the cookie driver, which keeps each session in its own
// cookie. A nil conn means the application has no database.
func sessionStore(cfg *config.Config, conn *db.DB, redisConnections *redis.Connections, packages map[string]session.Store) (session.Store, error) {
	if store, ok := packages[cfg.Session.Driver]; ok {
		return store, nil
	}
	switch driver := cfg.Session.Driver; driver {
	case "cookie":
		return nil, nil
	case "database":
		if conn == nil {
			return nil, errors.New("laravel: SESSION_DRIVER is set to database, but the application has no database: set DATABASE_URL")
		}

		return session.NewDatabaseStore(conn, cfg.Session.Table, cfg.Session.Lifetime), nil
	case "file":
		dir := cfg.App.StoragePath("framework", "sessions")

		return session.NewFileStore(dir, cfg.Session.Lifetime), nil
	case "memory":
		return session.NewMemoryStore(cfg.Session.Lifetime), nil
	case "redis":
		client, err := redisConnections.Client(cmp.Or(cfg.Session.Connection, "default"))
		if err != nil {
			return nil, fmt.Errorf("laravel: SESSION_DRIVER is set to redis, but SESSION_CONNECTION can't be used: %w", err)
		}

		return redis.NewSessionStore(client, cfg.Cache.Prefix, cfg.Session.Lifetime), nil
	default:
		return nil, fmt.Errorf("laravel: SESSION_DRIVER is set to %q, which isn't a session driver: use %s, or replace the StartSession middleware with one that has your store", driver, storeNames([]string{"cookie", "file", "database", "redis", "memory"}, packages))
	}
}

// keepsCookieSessions reports whether the middleware still has a
// StartSession without a store, which keeps each session in a cookie.
func keepsCookieSessions(m *Middleware) bool {
	return slices.ContainsFunc(slices.Concat(m.Global, m.Web, m.API), func(mw web.Middleware) bool {
		switch start := mw.(type) {
		case middleware.StartSession:
			return start.Store == nil
		case *middleware.StartSession:
			return start.Store == nil
		}

		return false
	})
}
