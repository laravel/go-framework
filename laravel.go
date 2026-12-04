// Package laravel builds and runs a Laravel application.
//
// An [App] implements [http.Handler], combining your routes, Laravel's default
// middleware, and your configuration. Describe the application in [Options]
// and pass it to [Run] from main:
//
//	func main() {
//		laravel.Run(laravel.Options{
//			Routes: laravel.Routes{Web: routes.Web, API: routes.API, Health: "/up"},
//		})
//	}
//
// [Run] parses the command line and executes the requested command, defaulting
// to serve when none is given, alongside built-in commands such as migrate and
// any custom [Command] values you register. Because [App] is an [http.Handler],
// you can also construct one with [New] and pass it directly to [http.Server]
// or [net/http/httptest].
package laravel

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"html/template"
	"io"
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

	"go.laravel.com/auth/social"
	"go.laravel.com/broadcast"
	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/feature"
	"go.laravel.com/head"
	"go.laravel.com/httpclient"
	"go.laravel.com/internal/authguard"
	"go.laravel.com/internal/scope"
	"go.laravel.com/internal/socialdrivers"
	"go.laravel.com/internal/telemetry"
	"go.laravel.com/internal/version"
	"go.laravel.com/lottery"
	"go.laravel.com/mail"
	"go.laravel.com/middleware"
	"go.laravel.com/model"
	"go.laravel.com/notification"
	"go.laravel.com/process"
	"go.laravel.com/queue"
	"go.laravel.com/redis"
	"go.laravel.com/routing"
	"go.laravel.com/schedule"
	"go.laravel.com/search"
	"go.laravel.com/search/meilisearch"
	"go.laravel.com/search/turbopuffer"
	"go.laravel.com/search/typesense"
	"go.laravel.com/session"
	"go.laravel.com/slack"
	"go.laravel.com/sms"
	"go.laravel.com/storage"
	"go.laravel.com/urls"
	"go.laravel.com/validation/rule"
	"go.laravel.com/vite"
	"go.laravel.com/web"
	"go.laravel.com/workflow"
)

// Version is the current framework release version.
const Version = version.Version

// Options configures a Laravel application passed to [New] or [Run]. Every
// field is optional.
type Options struct {
	// Config supplies a prebuilt application configuration. When nil, [New]
	// builds one from [Options.Env] with [config.FromEnv].
	Config *config.Config
	// Configure adjusts Laravel's configuration for settings that do not fit
	// neatly into environment variables, such as extra database connections or
	// custom storage disks. It runs on the configuration built by Laravel (or
	// by laraveltest in tests) before packages register, receiving the same
	// [config.Env] used to read application settings:
	//
	//	Configure: func(cfg *config.Config, env *config.Env) {
	//		cfg.Database.Connections = map[string]config.Connection{
	//			"reporting": {URL: env.String("REPORTING_DATABASE_URL", "")},
	//		}
	//	},
	//
	// Any invalid variable read from env stops [New] from starting the
	// application.
	Configure func(cfg *config.Config, env *config.Env)
	// Env provides the environment variables that Laravel reads when
	// [Options.Config] is nil and that packages and services read for their
	// own settings. When nil, Laravel reads the process environment and the
	// .env file in the application's root directory.
	Env *config.Env
	// Packages lists the [Package] values installed in the application. Each
	// package registers its routes, middleware, assets, migrations, and
	// commands in order before your own options apply, so your application
	// settings take precedence.
	Packages []Package
	// Routes registers the application's HTTP routes and broadcast channels.
	Routes Routes
	// Middleware customizes the application's middleware stacks. It receives
	// Laravel's default [Middleware] after packages have made their changes.
	Middleware func(m *Middleware, cfg *config.Config)
	// Users registers custom [go.laravel.com/auth.Users] implementations for
	// user types that need custom lookups, such as excluding suspended
	// accounts:
	//
	//	Users: []laravel.UserProvider{laravel.Users[models.User](models.Users{})},
	//
	// Laravel uses the registered provider across session logins, request
	// guards, password resets, and email verification. User types without a
	// custom provider use [go.laravel.com/auth.ModelUsers]. Registering two
	// providers for the same user type causes [New] to return an error.
	Users []UserProvider
	// Views supplies the application's html/template files from
	// resources/views (typically embedded as resources.Views). A view's name
	// is its path without the file extension, using dots instead of slashes,
	// such as posts.show. Files under vendor/mail override Laravel's built-in
	// mail components. When [config.App.Debug] is true, Laravel reads views
	// from resources/views on disk so template edits appear without a restart.
	Views fs.FS
	// ViewFuncs returns custom template functions made available to every
	// view. The closure receives a context that carries each render's scope
	// when the returned functions are called; read from ctx inside the
	// returned functions rather than before returning the map, because
	// Laravel also invokes the closure at startup with an empty context to
	// discover function names:
	//
	//	ViewFuncs: func(ctx context.Context) template.FuncMap {
	//		return template.FuncMap{"team": func() *models.Team { return shared.Team(ctx) }}
	//	},
	//
	// A function with the same name as a built-in or package function replaces
	// it.
	ViewFuncs func(ctx context.Context) template.FuncMap
	// Errors customizes how Laravel reports and renders errors.
	Errors web.Errors
	// Password sets the application's default password complexity rules used by
	// [rule.Password], such as rule.Password.Min(8).Letters().MixedCase().Numbers().
	// When left at its zero value, [rule.Password] requires at least 8
	// characters.
	Password rule.PasswordRule
	// Head sets the default HTML head metadata for every page, such as
	// descriptions and social tags.
	Head head.Config
	// Logger receives request logs and reported errors. When nil, Laravel
	// builds a logger from the channels listed in LOG_CHANNEL as [config.Log]
	// describes.
	//
	// The request log emits one info entry per request with its status code
	// and duration. If a client disconnects before the response completes, the
	// entry records status 499.
	Logger *slog.Logger
	// LogHandler wraps the application's [slog.Handler] so you can forward log
	// records to a custom destination, such as an error tracker, alongside the
	// configured channels or [Options.Logger]. It receives the existing
	// handler and returns the outer handler that sees every record first:
	//
	//	LogHandler: func(next slog.Handler, env *config.Env) (slog.Handler, error) {
	//		return slog.NewMultiHandler(next, web.LogHandler(tracker.Handler(slog.LevelError))), nil
	//	},
	//
	// It runs once before [Options.Services] and wraps any handlers registered
	// by packages. Returning an error stops [New] from starting the
	// application.
	LogHandler func(next slog.Handler, env *config.Env) (slog.Handler, error)
	// Drivers registers the database drivers available to the application,
	// such as postgres.Driver. Laravel selects the driver from the scheme of
	// DATABASE_URL and each named connection URL.
	Drivers []db.Driver
	// QueryListener runs after every successful database query across all
	// connections, for example to log slow queries.
	QueryListener db.Listener
	// Cache overrides the application's default cache store with a custom
	// [cache.Store]. When nil, Laravel uses the store named by CACHE_STORE.
	Cache cache.Store
	// CacheStores registers additional named cache stores, such as a Memcached
	// store. CACHE_STORE, CACHE_FAILOVER_STORES, and [cache.Use] can select
	// them, and a store using a built-in name such as redis replaces the
	// built-in store.
	CacheStores map[string]cache.Store
	// SessionStores registers additional named session stores, such as a
	// Memcached store. SESSION_DRIVER can select them, and a store using a
	// built-in driver name such as file replaces the built-in driver.
	SessionStores map[string]session.Store
	// Migrations lists the application's database migrations (typically
	// defined in database/migrations) that the migrate commands run alongside
	// package migrations.
	Migrations []db.Migration
	// Schema holds the application's schema dumps that schema:dump writes,
	// typically embedded from database/schema as schema.Dumps. A dump is
	// named for its connection, such as default-schema.sql, and a .dump
	// file takes the place of a .sql file for the same connection. migrate
	// loads a connection's dump into a database that has run no migrations,
	// before the migrations that are still pending. A connection without a
	// dump in Schema reads its dump from database/schema on disk.
	Schema fs.FS
	// Seeders lists the application's database seeders (typically defined in
	// database/seeders) that db:seed runs in order.
	Seeders []Seeder
	// Commands registers custom CLI [Command] implementations invoked by name,
	// like migrate. A command with the same name as a package command replaces
	// it.
	Commands []Command
	// DB overrides the application's default database handle, which
	// [App.Close] closes. When nil, [New] opens the database configured by
	// DATABASE_URL. laraveltest.RefreshDatabase sets this to the test's
	// transaction.
	//
	// New takes ownership of the database it is given: it closes it when New
	// returns an error, just as [App.Close] closes it after a successful
	// start.
	DB *db.DB
	// Morphs registers a zero value of each model type that a polymorphic
	// relationship's type column may reference, such as models.Post{}, so
	// morph_to queries can resolve a model type from its morph name.
	Morphs []any
	// Searchable registers a zero value of each model type that
	// [go.laravel.com/search.Query] searches, such as models.Post{}. Laravel
	// reads each model's search struct tags and keeps its index in sync after
	// model writes. A listed type without search tags, or with a tag Laravel
	// doesn't know, causes [New] to return an error that names the field.
	Searchable []any
	// SearchEngines registers custom search engines by name. SEARCH_ENGINE
	// can select one, and an engine named like one of Laravel's or a
	// package's replaces it.
	SearchEngines map[string]search.Engine
	// SearchEmbedder embeds the text of searchable models with an embedding
	// field when they sync, and the terms of semantic and hybrid searches.
	// Set it to a [go.laravel.com/search.Embedder] that calls your embedding
	// provider.
	SearchEmbedder search.Embedder

	// Listeners registers the application's event listeners (typically defined
	// in listeners.All). They run after any listeners registered by packages.
	Listeners []Listener
	// Features registers the application's feature flag definitions so
	// [feature.Active] can evaluate them and feature:purge --except-defined
	// preserves them.
	Features []feature.Definition
	// FeatureStore overrides the storage backend for feature flags with a
	// custom [feature.Store]. When nil, Laravel uses the store named by
	// FEATURE_STORE.
	FeatureStore feature.Store
	// Mailers registers custom mail transports by name. MAIL_MAILER can select
	// them, and a mailer using a built-in name such as ses replaces the
	// built-in mailer.
	Mailers map[string]mail.Transport
	// SlackActions registers a zero value of each [slack.Action] type handled
	// by your Slack buttons and menus, such as actions.Refund{}, so
	// [slack.Interactions] and queue workers can resolve an action by name.
	// Packages register theirs through [Registrar.SlackActions].
	SlackActions []slack.Action
	// Jobs registers a zero value of each queued job and callback type the
	// application dispatches (typically defined in jobs.All), such as
	// jobs.ProcessPodcast{}, so queue workers can resolve a job by name.
	Jobs []any
	// Workflows registers a zero value of each workflow type the application
	// starts, such as workflows.OnboardUser{}, so workers can resolve a
	// workflow run by name.
	Workflows []any
	// WorkflowStore overrides the storage backend for durable workflows with a
	// custom [workflow.Store]. When nil, Laravel uses the store named by
	// WORKFLOW_STORE.
	WorkflowStore workflow.Store
	// Register registers application components that depend on the resolved
	// [config.Env] or [config.Config], such as custom mailers, OAuth providers,
	// queue connections, or stores. It runs after all [Options.Packages] so the
	// application can override package and built-in registrations, and receives
	// the test environment in tests:
	//
	//	Register: func(app *laravel.Registrar) error {
	//		app.Mailer("marketing", &resend.Transport{
	//			Key: app.Env().String("RESEND_MARKETING_KEY", ""),
	//		})
	//
	//		return nil
	//	},
	Register func(app *Registrar) error
	// Services constructs the application's own services, such as third-party
	// API clients. [New] calls it once after building the framework's own
	// services and starting tracing. A service may hold a client created with
	// package httpclient, which dispatches requests through the application in
	// each call's context so test fakes intercept them. Pass your constructor
	// through [BuildServices] and expose it with [ServicesOf] (for example,
	// services.From(r) in handlers or services.From(ctx) in jobs and
	// commands). Tests build the same services from the test environment and
	// can swap individual fields directly.
	Services func(env *config.Env, app *App) any
	// QueueConnections adds custom queue connections or replaces entries in
	// [config.Queue.Connections] by name.
	QueueConnections map[string]queue.Connection

	// NotificationChannels registers custom notification channels, such as
	// Discord, alongside channels registered by packages. Build one with
	// [notification.NewChannel].
	NotificationChannels []notification.Channel

	// SocialProviders adds [social.OAuth2] login providers under the names
	// that [social.Redirect] and [social.User] accept, such as gitlab:
	//
	//	SocialProviders: map[social.Provider]social.OAuth2{
	//		"gitlab": {
	//			AuthorizeURL: "https://gitlab.com/oauth/authorize",
	//			TokenURL:     "https://gitlab.com/oauth/token",
	//			Scopes:       []string{"openid", "profile", "email"},
	//			ClientID:     env.String("GITLAB_CLIENT_ID", ""),
	//			ClientSecret: env.String("GITLAB_CLIENT_SECRET", ""),
	//			User:         social.UserInfo("https://gitlab.com/oauth/userinfo"),
	//		},
	//	},
	//
	// A provider with the name of a package's replaces the package's, and one
	// named google, github, or microsoft replaces Laravel's. A provider
	// without a User function causes [New] to return an error.
	SocialProviders map[social.Provider]social.OAuth2

	// HTTP customizes the application's HTTP client used by package
	// httpclient. It receives Laravel's default client and returns the client
	// to use, for example with a custom timeout or hooks. Build on the client
	// passed in so test fakes continue to intercept requests.
	HTTP func(client *httpclient.Client) *httpclient.Client
	// Lottery overrides random lottery draws, such as with lottery.AlwaysWin
	// in tests. laraveltest.Lottery sets this field.
	Lottery lottery.Results

	// Ticks registers periodic [Tick] tasks that run inside each server
	// process, queue worker, and long-running command with WithTicks()
	// alongside package ticks.
	Ticks []Tick
	// Schedule registers the application's scheduled tasks (typically defined
	// in commands.Schedule) after package schedules. The context carries the
	// application scope so tasks can read settings with [config.From].
	Schedule func(ctx context.Context, s *schedule.Schedule)

	// TracerProvider exports traces instead of the default OTLP exporter
	// configured by OTEL_* variables. If the provider implements a Shutdown
	// method, [App.Close] calls it when shutting down.
	TracerProvider trace.TracerProvider
}

// Routes registers an application's HTTP routes and broadcast channel
// authorizers.
type Routes struct {
	// Web registers browser routes. They run with the web middleware stack
	// (encrypted cookies, sessions, and CSRF protection) and receive the
	// application's [config.Config] so you can register routes conditionally
	// by environment.
	Web func(route *routing.Router, cfg *config.Config)
	// API registers stateless routes mounted under [Routes.APIPrefix]. They
	// run with the API middleware stack and render errors as JSON, including a
	// JSON 404 for unmatched paths under the prefix.
	API func(route *routing.Router, cfg *config.Config)
	// APIPrefix sets the URL path prefix for [Routes.API], such as /api/v1.
	// When empty, it defaults to /api.
	APIPrefix string
	// Bare registers routes with no URL prefix and without the web or API
	// middleware stacks, such as webhooks that do not use sessions or CSRF
	// tokens.
	Bare func(route *routing.Router, cfg *config.Config)
	// Health sets the health-check endpoint path, such as /up. It responds to
	// GET requests with 200 OK on any host before middleware runs and logs
	// them at debug level. Registering another GET route at the same path
	// causes [New] to return an error. When empty, no health endpoint is
	// registered.
	Health string

	// Channels registers authorization callbacks for private and presence
	// broadcast channels. Browsers authenticate at POST /broadcasting/auth
	// using the web middleware stack.
	Channels func(channel *routing.Channels)
}

// App is a configured Laravel application. It implements [http.Handler] to
// serve HTTP requests, and [App.Run] executes its CLI commands.
type App struct {
	kernel *web.Kernel
	router *routing.Router
	// root is the directory that holds the .env file.
	root string

	db           *db.DB
	connections  map[string]*db.DB
	events       *event.Dispatcher
	redis        *redis.Connections
	cache        *cache.Cache
	namedCache   func(name string) (*cache.Cache, error)
	features     *feature.Features
	broadcast    *broadcast.Broadcaster
	storage      *storage.Disk
	mailer       *mail.Mailer
	sms          *sms.Texter
	slack        *slack.Bot
	queue        *queue.Queue
	notifier     *notification.Notifier
	http         *httpclient.Client
	process      *process.Runner
	lottery      lottery.Results
	passwordRule rule.PasswordRule
	users        map[reflect.Type]any
	services     []any
	searcher     *search.Searcher

	cipher    *crypt.Encrypter
	cipherErr error
	urls      *urls.Generator
	vite      *vite.Vite
	// clock is the application's clock, which a test may stop.
	clock scope.Clock

	migrations  []db.Migration
	schema      fs.FS
	seeders     []Seeder
	drivers     []db.Driver
	ownCommands []Command
	// viewNamespaces are the views of Laravel and its packages, which
	// vendor:publish copies.
	viewNamespaces map[string]fs.FS

	stop func()
	// logs are the channel outputs that Close closes (the daily log files and
	// Laravel Cloud's log writer), or nil for a custom Options.Logger.
	logs io.Closer

	ticks    []Tick
	schedule *schedule.Schedule
	// background is the work that Background and r.Background start.
	background group

	// stopTracing exports the spans still waiting, or is nil when the
	// tracer provider has no Shutdown.
	stopTracing func(ctx context.Context) error

	// closeOnce runs Close's cleanup once, so a caller may close the
	// application more than once. closeErr is what that cleanup returned.
	closeOnce sync.Once
	closeErr  error
}

// New builds an [App] from options. It returns an error joining every startup
// problem when the configuration is invalid, a package fails to register, or
// route definitions conflict.
func New(options Options) (*App, error) {
	options = normalizeOptions(options)
	if err := validateOptions(options); err != nil {
		// New owns the database it is given, even when it rejects the options
		// before building anything.
		if !isNil(options.DB) {
			err = errors.Join(err, options.DB.Close())
		}
		return nil, err
	}

	// The queue and the broadcaster hold the application for the jobs and
	// broadcasts they run later, so it exists before they're built.
	app := new(App)
	root := config.Root()
	cfg, env, packages, prepareErr := prepare(options, root)

	logger, logs, loggerErr := newAppLogger(options, cfg, env, packages, prepareErr)
	conn, dbErr := options.DB, error(nil)
	if isNil(conn) && cfg.Database.URL != "" {
		if conn, dbErr = openDatabase(cfg, cmp.Or(cfg.Database.Default, "default"), cfg.Database.Connection, logger, options.Drivers, options.QueryListener); dbErr != nil {
			conn = db.Unavailable(dbErr)
		}
	}
	connections, connectionsErr := openConnections(cfg, logger, options.Drivers, options.QueryListener)

	cacheConn, cacheConnErr := storeConnection(conn, connections, "DB_CACHE_CONNECTION", cfg.Cache.Connection)
	cacheLockConn, cacheLockConnErr := storeConnection(cacheConn, connections, "DB_CACHE_LOCK_CONNECTION", cfg.Cache.LockConnection)
	redisConnections := redis.New(cfg.Redis)
	cacheStores := merged(packages.cacheStores, options.CacheStores)
	appCache, cacheErr := cacheStore(cfg, cacheConn, cacheLockConn, redisConnections, cacheStores, options.Cache)
	namedCache := namedCaches(cfg, cacheConn, cacheLockConn, redisConnections, cacheStores, appCache)
	m, sessionsErr := newMiddleware(cfg, conn, connections, redisConnections, merged(packages.sessionStores, options.SessionStores), packages.middleware, options.Middleware)
	featureConn, featureConnErr := storeConnection(conn, connections, "DB_FEATURE_CONNECTION", cfg.Features.Connection)
	appFeatures, featuresErr := newFeatures(cfg, featureConn, slices.Concat(packages.features, options.Features), packages.featureStores, options.FeatureStore)
	disks, storageErr := storage.New(cfg.Filesystems, cfg.App.BasePath, logger)
	if isNil(conn) {
		conn = db.Unavailable(errNoDatabase)
	}
	// Broadcasting listens first, so browsers hear of an event before slow
	// listeners run. A failed broadcast doesn't stop them: a WebSocket push
	// mustn't cost the email another listener sends.
	broadcaster, broadcastErr := newBroadcaster(cfg, logger, app)
	listeners := slices.Concat(packages.listeners, options.Listeners)
	searcher, searchErr := search.New(search.Config{
		Models: options.Searchable,
		Engine: cfg.Search.Engine,
		Engines: merged(map[string]search.Engine{
			"discard":     search.Discard{},
			"meilisearch": meilisearch.New(cfg.Search.Meilisearch),
			"turbopuffer": turbopuffer.New(cfg.Search.Turbopuffer),
			"typesense":   typesense.New(cfg.Search.Typesense),
		}, packages.searchEngines, options.SearchEngines),
		Prefix:      cfg.Search.Prefix,
		Queue:       cfg.Search.Queue,
		DebounceFor: cfg.Search.DebounceFor,
		MaxWait:     cfg.Search.MaxWait,
		Embedder:    options.SearchEmbedder,
	})
	events := event.New(append([]event.Listener{event.Listen(broadcaster.Event).ContinueOnError(), searcher.Listener()}, bind(listeners)...))
	encrypter, encrypterErr := crypt.New(cfg.App.Key, cfg.App.Cipher, cfg.App.PreviousKeys...)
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
		search.Jobs(),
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
	texter, smsErr := sms.New(sms.Options{Config: cfg.SMS, Queue: app.queueSMS, Logger: logger})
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
	socialProviders, socialErr := socialDrivers(packages.socialProviders, options.SocialProviders)
	err := errors.Join(
		ticksErr,
		usersErr,
		socialErr,
		searchErr,
		prepareErr,
		loggerErr,
		dbErr,
		connectionsErr,
		cacheConnErr,
		cacheLockConnErr,
		cacheErr,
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
		return nil, errors.Join(err, closeResources(jobQueue, conn, connections, redisConnections, logs))
	}

	stop := make(chan struct{})
	assets := vite.New(cmp.Or(public, "public"))
	assets.Cache = !cfg.App.Debug

	*app = App{
		kernel: &web.Kernel{
			Config:     cfg,
			Handler:    handler.Through(m.Global...),
			Errors:     packages.errors(options.Errors),
			Head:       options.Head,
			Logger:     logger,
			Proxies:    proxies,
			Health:     health,
			Views:      appViews,
			Public:     public,
			Stop:       stop,
			Background: app.background.start,
			Scope:      app.requestContext,
		},
		router: router,
		root:   root,

		db:           conn,
		connections:  connections,
		events:       events,
		redis:        redisConnections,
		cache:        appCache,
		namedCache:   namedCache,
		features:     appFeatures,
		broadcast:    broadcaster,
		storage:      disks,
		mailer:       mailer,
		sms:          texter,
		slack:        bot,
		queue:        jobQueue,
		notifier:     notifier,
		http:         httpClient,
		process:      process.New(process.Options{BasePath: cfg.App.BasePath, Logger: logger}),
		lottery:      options.Lottery,
		passwordRule: options.Password,
		users:        users,
		services:     slices.Concat(packages.services, []any{workflows, socialProviders, searcher}),
		searcher:     searcher,

		cipher:    encrypter,
		cipherErr: encrypterErr,
		vite:      assets,

		migrations:     slices.Concat(packages.migrations, options.Migrations),
		schema:         options.Schema,
		seeders:        seeders(packages.seeders, options.Seeders),
		drivers:        options.Drivers,
		viewNamespaces: namespaces,
		ownCommands:    ownCommands,

		stop: sync.OnceFunc(func() { close(stop) }),
		logs: logs,

		ticks: ticks,
	}
	app.urls = &urls.Generator{
		Root:         cfg.App.URL,
		Key:          cfg.App.Key,
		PreviousKeys: cfg.App.PreviousKeys,
		Ignore:       cfg.App.SignedURLIgnore,
		Lookup:       router.Lookup,
		RouteKey:     model.RouteKey,
		Now:          app.clock.Now,
	}
	if err := app.startTracing(cfg, logger, options.TracerProvider); err != nil {
		_ = app.Close()
		return nil, err
	}
	if options.Services != nil {
		// The environment's problems before now stopped New above, so any
		// problem now is a variable that the services read.
		services := options.Services(env, app)
		if isNil(services) {
			_ = app.Close()
			return nil, errors.New("laravel: Options.Services returned nil: return the application's services value, such as one built by laravel.BuildServices")
		}
		app.services = append(app.services, services)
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

// isNil reports whether v is nil, including a typed nil pointer, interface,
// map, slice, function, or channel stored in an interface. A typed nil isn't
// == nil, so it would otherwise reach a builder and panic when used.
func isNil(v any) bool {
	if v == nil {
		return true
	}
	value := reflect.ValueOf(v)
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return value.IsNil()
	}

	return false
}

// normalizeOptions turns a typed nil in an optional pointer or interface into
// the nil that asks Laravel for its default, so a builder never calls a method
// on a value that only looks present.
func normalizeOptions(options Options) Options {
	if isNil(options.DB) {
		options.DB = nil
	}
	if isNil(options.Config) {
		options.Config = nil
	}
	if isNil(options.Env) {
		options.Env = nil
	}
	if isNil(options.Logger) {
		options.Logger = nil
	}
	if isNil(options.Cache) {
		options.Cache = nil
	}
	if isNil(options.Lottery) {
		options.Lottery = nil
	}
	if isNil(options.FeatureStore) {
		options.FeatureStore = nil
	}
	if isNil(options.TracerProvider) {
		options.TracerProvider = nil
	}

	return options
}

// validateOptions reports nil entries that can't be defaulted, such as a nil
// driver or listener. Laravel checks them before it builds anything, so a
// mistake names the option instead of panicking when a builder uses it.
func validateOptions(options Options) error {
	var errs []error
	add := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("laravel: "+format, args...))
	}
	for i, driver := range options.Drivers {
		if isNil(driver) {
			add("Options.Drivers[%d] is nil: give it a db.Driver, such as sqlite.Driver", i)
		}
	}
	for i, provider := range options.Users {
		if provider.user == nil || isNil(provider.users) {
			add("Options.Users[%d] has no users: build it with laravel.Users[models.User](models.Users{})", i)
		}
	}
	for i, listener := range options.Listeners {
		if isNil(listener) {
			add("Options.Listeners[%d] is nil: build it with laravel.Listen, laravel.ListenAtDispatch, or laravel.ListenQueued", i)
		}
	}
	for i, seeder := range options.Seeders {
		if seeder.Run == nil {
			add("Options.Seeders[%d] has no Run function: give it the function that seeds the database", i)
		}
	}
	for i, model := range options.Morphs {
		if isNil(model) {
			add("Options.Morphs[%d] is nil: give the model's zero value, such as models.Post{}", i)
		}
	}
	for i, model := range options.Searchable {
		if isNil(model) {
			add("Options.Searchable[%d] is nil: give the model's zero value, such as models.Post{}", i)
		}
	}
	for i, job := range options.Jobs {
		if isNil(job) {
			add("Options.Jobs[%d] is nil: give the job's zero value, such as jobs.ProcessPodcast{}", i)
		}
	}
	for i, flag := range options.Features {
		if isNil(flag) {
			add("Options.Features[%d] is nil: define it with feature.Define", i)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(options.Mailers)) {
		switch {
		case name == "":
			add("Options.Mailers has a mailer with no name: give it a name, such as postmark")
		case isNil(options.Mailers[name]):
			add("Options.Mailers[%q] is nil: give it a mail.Transport value", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(options.SearchEngines)) {
		switch {
		case name == "":
			add("Options.SearchEngines has an engine with no name: give it a name, such as algolia")
		case isNil(options.SearchEngines[name]):
			add("Options.SearchEngines[%q] is nil: give it a search.Engine value", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(options.QueueConnections)) {
		switch {
		case name == "":
			add("Options.QueueConnections has a connection with no name: give it a name, such as cloudflare")
		case isNil(options.QueueConnections[name].Driver):
			add("Options.QueueConnections[%q] has no driver: set its Driver", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(options.CacheStores)) {
		switch {
		case name == "":
			add("Options.CacheStores has a store with no name: give it a name, such as vault")
		case isNil(options.CacheStores[name]):
			add("Options.CacheStores[%q] is nil: give it a cache.Store value", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(options.SessionStores)) {
		switch {
		case name == "":
			add("Options.SessionStores has a store with no name: give it a name, such as vault")
		case isNil(options.SessionStores[name]):
			add("Options.SessionStores[%q] is nil: give it a session.Store value", name)
		}
	}

	return errors.Join(errs...)
}

// ServeHTTP dispatches an HTTP request through the application's middleware
// and router.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.kernel.ServeHTTP(w, r)
}

// Config returns the application's [config.Config]. Code that already has a
// scoped context, such as a handler, job, or command, should call
// [config.From] instead.
func (a *App) Config() *config.Config {
	return a.kernel.Config
}

// encrypter returns the application's [*crypt.Encrypter], or the error from
// building it (such as [crypt.ErrMissingKey]).
func (a *App) encrypter() (*crypt.Encrypter, error) {
	return a.cipher, a.cipherErr
}

// Context returns a copy of ctx carrying the application scope. Use this when
// you hold an [*App] outside a framework entry point, such as in a custom
// main function:
//
//	ctx := app.Context(context.Background())
//	name := config.From(ctx).App.Name
//
// Requests, jobs, listeners, commands, scheduled tasks, ticks, and seeders
// already receive a scoped context.
func (a *App) Context(ctx context.Context) context.Context {
	ctx = scope.With(ctx, a.scope())
	if a.kernel.Tracer != nil && telemetry.Tracer(ctx) == nil {
		ctx = telemetry.WithTracer(ctx, a.kernel.Tracer)
	}

	return ctx
}

// Close flushes pending trace spans (up to five seconds), waits up to five
// seconds for buffered Laravel Cloud log lines, and closes the application's
// queue connections, database pools, Redis clients, and daily log files, in
// that order so the work that uses a resource stops before the resource does.
// It returns any errors joined with [errors.Join]. Calling Close more than
// once returns the same result and closes nothing twice.
func (a *App) Close() error {
	a.closeOnce.Do(func() {
		a.closeErr = errors.Join(a.shutDownTracing(), closeResources(a.queue, a.db, a.connections, a.redis, a.logs))
	})

	return a.closeErr
}

// closeResources closes the application's queue, databases, Redis clients,
// named connections, and log outputs in that order. It tolerates a nil
// resource, so New's failure path can use it before the application exists.
func closeResources(q *queue.Queue, database *db.DB, connections map[string]*db.DB, redisConnections *redis.Connections, logs io.Closer) error {
	var errs []error
	if q != nil {
		errs = append(errs, q.Close())
	}
	if database != nil {
		errs = append(errs, database.Close())
	}
	if redisConnections != nil {
		errs = append(errs, redisConnections.Close())
	}
	for _, name := range slices.Sorted(maps.Keys(connections)) {
		errs = append(errs, connections[name].Close())
	}
	if logs != nil {
		errs = append(errs, logs.Close())
	}

	return errors.Join(errs...)
}

// Routes returns the registered HTTP routes in registration order, followed by
// any fallback routes.
func (a *App) Routes() []web.Route {
	return a.router.Routes()
}

// BuildServices adapts a typed services constructor for [Options.Services].
// When build returns a pointer or an interface, the application stores that
// value as it is. When build returns any other value, the application stores a
// pointer to it, so a constructor that returns Services is reached with
// [ServicesOf][*Services]:
//
//	Services: laravel.BuildServices(services.New),
func BuildServices[S any](build func(env *config.Env, app *App) S) func(env *config.Env, app *App) any {
	return func(env *config.Env, app *App) any {
		s := build(env, app)
		switch reflect.TypeFor[S]().Kind() {
		case reflect.Pointer, reflect.Interface:
			return s
		default:
			return &s
		}
	}
}

// ServicesOf returns the registered services value of type T from the
// application attached to ctx, whether created by [Options.Services] or
// registered by a package with [Registrar.Services]. The application's own
// services take precedence over a package's of the same type. Wrap it in a
// helper function for your application or package:
//
//	func From(ctx context.Context) *Services {
//		return laravel.ServicesOf[*Services](ctx)
//	}
//
// It panics when ctx does not carry an application scope or when no services
// of type T are registered.
func ServicesOf[T any](ctx context.Context) T {
	services := scope.Get[interface{ Services() []any }](ctx, "laravel.ServicesOf").Services()
	for _, s := range slices.Backward(services) {
		if found, ok := s.(T); ok && !isNil(found) {
			return found
		}
	}
	panic(fmt.Sprintf("laravel: the application has no services of type %s: build them in laravel.Options.Services, or install the package that registers them in laravel.Options.Packages", reflect.TypeFor[T]()))
}

// newAppLogger returns the application's logger: [Options.Logger] or the
// configured channels', wrapped by the packages' log handlers, then
// [Options.LogHandler], then the span events of every record. The closer
// is the channels' outputs, or nil for Options.Logger.
func newAppLogger(options Options, cfg *config.Config, env *config.Env, packages *Registrar, prepareErr error) (*slog.Logger, io.Closer, error) {
	logger, logs, err := options.Logger, io.Closer(nil), error(nil)
	if logger == nil {
		logger, logs, err = newLogger(cfg)
	}
	logger = packages.logger(logger)
	if options.LogHandler != nil && prepareErr == nil {
		handler, handlerErr := options.LogHandler(logger.Handler(), env)
		if handlerErr != nil {
			err = errors.Join(err, fmt.Errorf("laravel: Options.LogHandler: %w", handlerErr))
		} else {
			logger = slog.New(handler)
		}
		err = errors.Join(err, env.Err())
	}
	events := spanEvents{Handler: logger.Handler()}
	if options.Logger == nil && len(cfg.Log.Levels) > 0 {
		events.base, events.overrides = minBaseLevel(cfg), cfg.Log.Levels
	}

	return slog.New(events), logs, err
}

// merged returns one map of the entries of each of all, in order, so a
// later map's entry replaces an earlier one's.
func merged[V any](all ...map[string]V) map[string]V {
	into := map[string]V{}
	for _, m := range all {
		maps.Copy(into, m)
	}

	return into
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

// openDatabase opens connection under name. It doesn't connect until its
// first query.
func openDatabase(cfg *config.Config, name string, connection config.Connection, logger *slog.Logger, drivers []db.Driver, listener db.Listener) (*db.DB, error) {
	return db.Open(db.Config{
		URL:            connection.URL,
		BasePath:       cfg.App.BasePath,
		MaxConnections: connection.MaxConnections,
		WriteURL:       connection.WriteURL,
		ReadHosts:      connection.ReadHosts,
		Sticky:         connection.Sticky,
		TimePrecision:  connection.TimePrecision,
		MaxLifetime:    connection.MaxLifetime,
		Init:           connection.Init,
		Name:           name,
		Logger:         logger,
		Listener:       listener,
	}, drivers...)
}

// openConnections opens the named connections in config.Database.Connections.
func openConnections(cfg *config.Config, logger *slog.Logger, drivers []db.Driver, listener db.Listener) (map[string]*db.DB, error) {
	connections := map[string]*db.DB{}
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(cfg.Database.Connections)) {
		connection := cfg.Database.Connections[name]
		if connection.URL == "" {
			connections[name] = db.Unavailable(fmt.Errorf("laravel: the database connection %s has no URL: set it in config.Database.Connections", name))
			continue
		}

		conn, err := openDatabase(cfg, name, connection, logger, drivers, listener)
		if err != nil {
			errs = append(errs, fmt.Errorf("the database connection %s: %w", name, err))
			continue
		}
		connections[name] = conn
	}

	return connections, errors.Join(errs...)
}

// Migrations returns all database migrations for options, combining package
// migrations with [Options.Migrations]. It registers packages just as [New]
// does, and returns an error if configuration or package registration fails.
// laraveltest.RefreshDatabase calls this to prepare the test database before
// constructing the application.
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
	if isNil(env) && (isNil(options.Config) || len(options.Packages) > 0 || options.Register != nil || options.Services != nil || options.Configure != nil || options.LogHandler != nil) {
		env = config.ReadEnv(root)
	}

	cfg := options.Config
	if isNil(cfg) {
		cfg = config.FromEnv(env)
	}
	own := *cfg
	if !filepath.IsAbs(own.App.BasePath) {
		own.App.BasePath = filepath.Join(root, own.App.BasePath)
	}

	if options.Configure != nil {
		options.Configure(&own, env)
	}
	defaultErr := useDefaultConnection(&own.Database)
	packages, packagesErr := register(options.Packages, options.Register, env, &own)
	var envErr error
	if env != nil {
		envErr = env.Err()
	}

	return &own, env, packages, errors.Join(envErr, packagesErr, defaultErr)
}

// socialDrivers returns the social login providers that packages and then
// the application add, so the application's replace the packages'.
func socialDrivers(packages, own map[social.Provider]social.OAuth2) (socialdrivers.Drivers, error) {
	drivers := socialdrivers.Drivers{}
	for name, driver := range packages {
		drivers[string(name)] = driver
	}
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(own)) {
		if own[name].User == nil {
			errs = append(errs, fmt.Errorf("laravel: Options.SocialProviders[%q] has no User function: set User, such as to social.UserInfo with the provider's user info URL", name))
			continue
		}
		drivers[string(name)] = own[name]
	}

	return drivers, errors.Join(errs...)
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
	// Keep the whole connection, including Init, which the default database
	// runs when it opens one. Default stays set so commands still name it.
	database.Connection = connection

	return nil
}

// Middleware holds the application's global, web, and API middleware stacks
// along with trusted proxy rules. [Options.Middleware] receives Laravel's
// default stacks so you can append, prepend, replace, or remove entries:
//
//	Middleware: func(m *laravel.Middleware, cfg *config.Config) {
//		m.Web.Append(web.MiddlewareFunc(shareLocale))
//		m.Replace(middleware.ValidateCSRFToken{Except: []string{"webhooks/*"}})
//		m.Proxies = []string{"10.0.0.0/8"}
//	},
type Middleware struct {
	// Global runs on every incoming request before routing.
	Global web.Stack
	// Web runs on routes registered in [Routes.Web].
	Web web.Stack
	// API runs on routes registered in [Routes.API].
	API web.Stack
	// Proxies lists IP addresses and CIDR networks whose X-Forwarded-* headers
	// Laravel trusts, such as 10.0.0.0/8. Use "*" to trust the calling proxy. On
	// Laravel Cloud, Proxies defaults to "*".
	Proxies []string
}

// Replace substitutes replacement for every middleware of the same type across
// [Middleware.Global], [Middleware.Web], and [Middleware.API], preserving its
// position in each stack.
func (m *Middleware) Replace(replacement web.Middleware) {
	m.Global.Replace(replacement)
	m.Web.Replace(replacement)
	m.API.Replace(replacement)
}

// Remove deletes every middleware matching the type of any argument from
// [Middleware.Global], [Middleware.Web], and [Middleware.API].
func (m *Middleware) Remove(middleware ...web.Middleware) {
	m.Global.Remove(middleware...)
	m.Web.Remove(middleware...)
	m.API.Remove(middleware...)
}

// newMiddleware returns Laravel's default middleware as the packages, then
// the Middleware option, change it.
func newMiddleware(cfg *config.Config, conn *db.DB, connections map[string]*db.DB, redisConnections *redis.Connections, sessionStores map[string]session.Store, packages []func(m *Middleware), change func(m *Middleware, cfg *config.Config)) (*Middleware, error) {
	store, err := sessionStore(cfg, conn, connections, redisConnections, sessionStores)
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
func sessionStore(cfg *config.Config, conn *db.DB, connections map[string]*db.DB, redisConnections *redis.Connections, packages map[string]session.Store) (session.Store, error) {
	if store, ok := packages[cfg.Session.Driver]; ok {
		return store, nil
	}
	switch driver := cfg.Session.Driver; driver {
	case "cookie":
		return nil, nil
	case "database":
		sessionConn, err := storeConnection(conn, connections, "SESSION_CONNECTION", cfg.Session.Connection)
		if err != nil {
			return nil, err
		}
		if sessionConn == nil {
			return nil, errors.New("laravel: SESSION_DRIVER is set to database, but the application has no database: set DATABASE_URL")
		}

		return session.NewDatabaseStore(sessionConn, cfg.Session.Table, cfg.Session.Lifetime), nil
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
