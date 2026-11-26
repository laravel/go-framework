package web

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/broadcast"
	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/cookie"
	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/feature"
	"go.laravel.com/hash"
	"go.laravel.com/head"
	"go.laravel.com/httpclient"
	"go.laravel.com/internal/authguard"
	"go.laravel.com/internal/cloud"
	"go.laravel.com/internal/scope"
	"go.laravel.com/internal/values"
	"go.laravel.com/lottery"
	"go.laravel.com/mail"
	"go.laravel.com/notification"
	"go.laravel.com/process"
	"go.laravel.com/queue"
	"go.laravel.com/redis"
	"go.laravel.com/slack"
	"go.laravel.com/sms"
	"go.laravel.com/storage"
	"go.laravel.com/urls"
	"go.laravel.com/vite"
)

// Kernel is the outermost HTTP layer of a Laravel application. It implements
// [http.Handler], wrapping each incoming [*http.Request] into a [*Request],
// invoking Handler, and writing the returned [*Response].
//
// Around Handler, Kernel resolves client IP and scheme from trusted [Proxies],
// trims trailing path slashes, assigns a request ID, recovers panics, renders
// and reports errors, and logs each completed request.
//
// Package laravel constructs the application's Kernel automatically. Construct
// a Kernel directly when unit-testing a [Handler] or [Middleware] in
// isolation; the zero Kernel responds with 404 Not Found.
type Kernel struct {
	// Config holds the application configuration. When nil, [config.Default]
	// is used.
	Config *config.Config
	// Handler handles incoming requests, typically the global middleware stack
	// wrapping the router.
	Handler Handler
	// Errors configures error ignoring, reporting, and custom rendering.
	Errors Errors
	// Head sets the default HTML head metadata for rendered pages.
	Head head.Config
	// Logger receives request logs and reported errors. When nil,
	// [slog.Default] is used.
	Logger *slog.Logger
	// Proxies lists reverse proxies trusted for X-Forwarded-* headers.
	Proxies Proxies
	// Health is the GET/HEAD path (such as "/up") answered with a 200 OK
	// health page without running Handler. Empty disables the health check.
	Health string
	// Routes resolves named routes for URL generation.
	Routes func(name string) (urls.NamedRoute, bool)
	// RouteKey extracts URL parameter values for models, matching
	// [urls.Generator.RouteKey]. When nil, values are used as given.
	RouteKey func(value any, column string) (any, error)
	// AssetHash returns the content hash for a mounted package asset at
	// /vendor/<namespace>/<name>.
	AssetHash func(namespace, name string) (string, bool)
	// Views renders HTML templates for [View]. When nil, view rendering fails.
	Views Views
	// Public is the directory containing static files. Requests targeting a
	// directory inside Public preserve their trailing slash.
	Public string
	// Stop is closed when the server begins shutting down, terminating active
	// server-sent event streams.
	Stop <-chan struct{}
	// Tracer creates OpenTelemetry server spans for requests. When nil,
	// tracing is disabled.
	Tracer trace.Tracer
	// Background runs tasks scheduled with [Request.Background] and tracks
	// them for graceful shutdown. When nil, tasks run in untracked goroutines.
	Background func(ctx context.Context, work func(ctx context.Context))
	// DB is the default database connection. When nil, database queries return
	// an unavailable error.
	DB *db.DB
	// Connections holds additional named database connections.
	Connections map[string]*db.DB
	// Events is the application event dispatcher.
	Events *event.Dispatcher
	// Cache is the default cache instance. When nil, an in-memory cache is
	// created automatically.
	Cache *cache.Cache
	// NamedCache resolves cache stores by name. When nil, only the default
	// CACHE_STORE name is recognized.
	NamedCache func(name string) (*cache.Cache, error)
	// Redis holds configured Redis connections. When nil, connections are
	// built from Config.
	Redis *redis.Connections

	// Features holds the application's feature flags. When nil, an empty
	// in-memory flag store is used.
	Features *feature.Features
	// Broadcast publishes broadcast events. When nil, events are discarded.
	Broadcast *broadcast.Broadcaster
	// Storage is the default filesystem disk. When nil, disks are built from
	// Config.
	Storage *storage.Disk
	// Mailer sends application emails. When nil, a logging mailer is used.
	Mailer *mail.Mailer
	// SMS sends SMS messages. When nil, a logging texter is used.
	SMS *sms.Texter
	// Slack sends Slack messages. When nil, a default bot is used.
	Slack *slack.Bot
	// Queue dispatches queued jobs. When nil, jobs execute synchronously.
	Queue *queue.Queue

	// Notifier sends application notifications. When nil, a notifier backed
	// only by Mailer is used.
	Notifier *notification.Notifier
	// HTTP is the outbound HTTP client. When nil, a default client is used.
	HTTP *httpclient.Client
	// Process runs external processes. When nil, a default runner is used.
	Process *process.Runner
	// Lottery controls deterministic lottery outcomes for tests. When nil,
	// draws are random.
	Lottery lottery.Results

	// Users maps user types to their auth.Users loaders. Unregistered user
	// types default to auth.ModelUsers.
	Users map[reflect.Type]any

	// Services holds registered package and application service instances
	// resolved by type.
	Services []any

	// clock is the application's clock, which a test may stop.
	clock scope.Clock

	once         sync.Once
	appEncrypter *crypt.Encrypter
	encrypterErr error
	generator    *urls.Generator
	assets       *vite.Vite
	storageErr   error
	// cloud sends reported errors to Laravel Cloud, or is nil.
	cloud *cloud.Reporter
}

func (k *Kernel) config() *config.Config {
	k.init()

	return k.Config
}

// Encrypter returns the application's [*crypt.Encrypter]. It returns
// [crypt.ErrMissingKey] if APP_KEY is empty, or an error if the key does not
// match the configured cipher.
func (k *Kernel) Encrypter() (*crypt.Encrypter, error) {
	k.init()

	return k.appEncrypter, k.encrypterErr
}

// Context returns a derived [context.Context] carrying k's application scope
// so framework packages (such as [config.From]) can resolve services outside
// an HTTP request. Each call starts a fresh unit of work with isolated feature
// flag and cache memoization.
func (k *Kernel) Context(ctx context.Context) context.Context {
	k.init()

	return scope.With(ctx, k.application())
}

// application returns the application for one unit of work, with fresh
// features and cache memos. It needs k initialized.
func (k *Kernel) application() application {
	return application{k: k, features: k.Features.Fresh(), memos: &cache.Memos{}}
}

// application is what a context carries for the framework's packages to
// read, each through an interface of its own. Its kernel is initialized, so
// its methods read the kernel's fields as they are.
type application struct {
	k        *Kernel
	features *feature.Features
	memos    *cache.Memos
}

func (a application) Config() *config.Config {
	return a.k.Config
}

func (a application) Clock() *scope.Clock {
	return &a.k.clock
}

func (a application) Users(user reflect.Type) (any, bool) {
	users, ok := a.k.Users[user]

	return users, ok
}

func (a application) Services() []any {
	return a.k.Services
}

func (a application) Cache() *cache.Cache {
	return a.k.Cache
}

func (a application) CacheMemos() *cache.Memos {
	return a.memos
}

func (a application) NamedCache(name string) (*cache.Cache, error) {
	if a.k.NamedCache != nil {
		return a.k.NamedCache(name)
	}
	if name == a.k.Config.Cache.Store {
		return a.k.Cache, nil
	}

	return nil, fmt.Errorf("laravel: cache.Named is given %q, which isn't a cache store", name)
}

func (a application) Lottery() lottery.Results {
	return a.k.Lottery
}

func (a application) Redis() *redis.Connections {
	return a.k.Redis
}

func (a application) Features() *feature.Features {
	return a.features
}

func (a application) DB() *db.DB {
	if a.k.DB == nil {
		return db.Unavailable(errors.New("web: the application has no database: set DATABASE_URL"))
	}

	return a.k.DB
}

func (a application) Connection(name string) *db.DB {
	return a.k.Connection(name)
}

func (a application) Events() *event.Dispatcher {
	return a.k.Events
}

func (a application) HTTP() *httpclient.Client {
	return a.k.HTTP
}

func (a application) Process() *process.Runner {
	return a.k.Process
}

func (a application) Hasher() hash.Hasher {
	return hash.Hasher{Rounds: a.k.Config.Hashing.Rounds}
}

func (a application) Encrypter() (*crypt.Encrypter, error) {
	return a.k.Encrypter()
}

func (a application) Vite() *vite.Vite {
	return a.k.assets
}

func (a application) Views() Views {
	return a.k.views()
}

func (a application) AssetHash(namespace, name string) (string, bool) {
	if a.k.AssetHash == nil {
		return "", false
	}

	return a.k.AssetHash(namespace, name)
}

// URLs returns a generator for URLs on APP_URL.
func (a application) URLs() *urls.Generator {
	return a.k.generator
}

// Storage returns the application's default disk, whose local disks' URLs
// start at APP_URL.
func (a application) Storage() *storage.Disk {
	return a.k.storage().WithURLs(a.URLs())
}

func (a application) Mailer() *mail.Mailer {
	return a.k.Mailer
}

func (a application) Slack() *slack.Bot {
	return a.k.Slack
}

func (a application) SMS() *sms.Texter {
	return a.k.SMS
}

// requestApplication is the application in a request's context, whose URLs
// start at root, the scheme and host the request arrived at.
type requestApplication struct {
	application
	root string
	// request is the request whose context carries this application.
	request *Request
}

func (a requestApplication) URLs() *urls.Generator {
	return a.k.generator.WithRoot(a.root)
}

func (a requestApplication) Storage() *storage.Disk {
	return a.k.storage().WithURLs(a.URLs())
}

func (a application) Queue() *queue.Queue {
	return a.k.Queue
}

func (a application) Broadcast() *broadcast.Broadcaster {
	return a.k.Broadcast
}

func (a application) Notifier() *notification.Notifier {
	return a.k.Notifier
}

func (a application) Background(ctx context.Context, work func(ctx context.Context) error) {
	a.k.background(ctx, work, func(err error) { a.ReportFailure(ctx, err) })
}

// Logger returns the application's logger, which a test points at the
// test's own output.
func (a application) Logger() *slog.Logger {
	return a.k.logger()
}

// Report reports err as a server error that a handler returned is, for code
// outside a request, such as a job or a command.
func (a application) Report(ctx context.Context, err error) {
	if isFault(err) {
		a.k.report(ctx, err, true, nil)
	}
}

// ReportFailure reports err as Report does, as the error that failed the
// work ctx runs, such as a job, a scheduled task, or a command, rather than
// one the application reported itself.
func (a application) ReportFailure(ctx context.Context, err error, attrs ...any) {
	if isFault(err) {
		a.k.report(ctx, err, false, nil, attrs...)
	}
}

func (a requestApplication) Background(ctx context.Context, work func(ctx context.Context) error) {
	a.k.background(ctx, work, func(err error) { a.ReportFailure(ctx, err) })
}

// Report reports err as r.Report does, for code that has the request's
// context but not the request.
func (a requestApplication) Report(ctx context.Context, err error) {
	if isFault(err) {
		a.k.report(a.request.WithContext(ctx), err, true, nil)
	}
}

// CloudContext returns ctx carrying what Laravel Cloud ties the errors of
// the jobs it dispatches to, as hidden values: the trace ID of the command
// that dispatched them, unless ctx carries one already, and the logged-in
// user.
func (a application) CloudContext(ctx context.Context) context.Context {
	cfg := a.k.config()

	return cloudContext(ctx, cfg, cloud.CommandTraceID(cfg.Cloud.CommandUUID))
}

// CloudContext returns ctx as application.CloudContext does, with the
// request's Cloud-Request-ID as the trace ID.
func (a requestApplication) CloudContext(ctx context.Context) context.Context {
	return cloudContext(ctx, a.k.config(), cloud.RequestID(ctx))
}

func cloudContext(ctx context.Context, cfg *config.Config, traceID string) context.Context {
	if cfg.Cloud.Exceptions == nil {
		return ctx
	}
	if _, ok := values.Hidden[string](ctx, cloud.TraceID); !ok && traceID != "" {
		ctx = values.WithHidden(ctx, cloud.TraceID, traceID)
	}
	if guard := authguard.Find(ctx); guard != nil {
		if id := guard.UserID(); id != "" {
			ctx = values.WithHidden(ctx, cloud.UserID, id)
		}
	}

	return ctx
}

// ReportFailure reports err as application.ReportFailure does, during the
// request.
func (a requestApplication) ReportFailure(ctx context.Context, err error, attrs ...any) {
	if isFault(err) {
		a.k.report(a.request.WithContext(ctx), err, false, nil, attrs...)
	}
}

func (k *Kernel) logger() *slog.Logger {
	if k.Logger != nil {
		return k.Logger
	}

	return slog.Default()
}

func (k *Kernel) init() {
	k.once.Do(func() {
		if k.Config == nil {
			k.Config = config.Default()
		}
		k.cloud = cloud.NewReporter(k.Config)
		if k.Cache == nil {
			k.Cache = cache.New(cache.NewMemoryStore(), "")
		}
		if k.Redis == nil {
			k.Redis = redis.New(k.Config.Redis)
		}
		if k.Features == nil {
			k.Features, _ = feature.New(feature.NewMemoryStore())
		}
		if k.Broadcast == nil {
			k.Broadcast = broadcast.New(broadcast.Options{Default: "discard", Connections: map[string]broadcast.Connection{"discard": broadcast.Discard{}}})
		}
		if k.Queue == nil {
			k.Queue, _ = queue.New(queue.Config{Default: "sync", Connections: map[string]queue.Connection{"sync": {Driver: queue.SyncDriver}}})
		}

		app := k.Config.App
		if app.Key == "" {
			k.encrypterErr = crypt.ErrMissingKey
		} else {
			k.appEncrypter, k.encrypterErr = crypt.New(app.Key, app.Cipher, app.PreviousKeys...)
		}

		k.generator = &urls.Generator{
			Root:         app.URL,
			Key:          app.Key,
			PreviousKeys: app.PreviousKeys,
			Ignore:       app.SignedURLIgnore,
			Lookup:       k.Routes,
			RouteKey:     k.RouteKey,
			Now:          k.clock.Now,
		}

		k.assets = vite.New(cmp.Or(k.Public, "public"))
		k.assets.Cache = !app.Debug

		if k.Storage == nil {
			k.Storage, k.storageErr = storage.New(k.Config.Filesystems, app.BasePath, k.Logger)
		}
		if k.Mailer == nil {
			k.Mailer, _ = mail.New(mail.Options{
				Config:      k.Config,
				Transports:  map[string]mail.Transport{k.Config.Mail.Mailer: mail.LogTransport{Logger: k.logger()}},
				ViewContext: k.Context,
				Logger:      k.logger(),
			})
		}
		if k.Slack == nil {
			k.Slack, _ = slack.New(slack.Options{Logger: k.logger()})
		}
		if k.SMS == nil {
			k.SMS, _ = sms.New(sms.Options{Logger: k.logger()})
		}
		if k.HTTP == nil {
			k.HTTP = httpclient.New(httpclient.Options{BasePath: app.BasePath, Logger: k.logger()})
		}
		if k.Process == nil {
			k.Process = process.New(process.Options{BasePath: app.BasePath, Logger: k.logger()})
		}
		if k.Notifier == nil {
			// A notifier without package channels can't fail to build...
			k.Notifier, _ = notification.New(notification.Options{Mailer: k.Mailer})
		}
	})
}

// storage returns the application's default disk. It panics when the
// configuration's disks are invalid, which the laravel package reports
// before the application starts.
func (k *Kernel) storage() *storage.Disk {
	if k.storageErr != nil {
		panic(k.storageErr)
	}

	return k.Storage
}

// ServeHTTP implements [http.Handler], wrapping hr into a [*Request], running
// k.Handler, writing the response, and running registered [Request.OnFinish]
// cleanup callbacks.
func (k *Kernel) ServeHTTP(w http.ResponseWriter, hr *http.Request) {
	started := time.Now()
	hr, span := k.startSpan(hr)
	r := k.request(hr)
	status := http.StatusInternalServerError
	// Outside local development, the platform's access logs already record
	// each request.
	level := slog.LevelDebug
	if k.config().App.Env == config.Local {
		level = slog.LevelInfo
	}

	defer func() {
		// Cleanup happens after the visitor has the response, so it stays
		// out of the duration.
		elapsed := time.Since(started)
		r.state.cancel()
		r.state.finish(w)
		r.state.captured.record(func() { r.state.captured.answered = true })

		k.logger().Log(r.Context(), level, fmt.Sprintf("%s %s %d", r.Method, r.URL.Path, status),
			"status", status,
			"duration_ms", float64(elapsed.Microseconds())/1000,
		)
		endSpan(span, r, status)
	}()

	if capture, ok := hr.Context().Value(captureKey{}).(capture); ok {
		capture.into.Request = r
		r.state.plainCookies = capture.plainCookies
		r.state.captured = capture.into
	}

	var res *Response
	switch {
	case k.isHealthCheck(r):
		res, level = HTML(healthy), slog.LevelDebug
	case k.isReloadStream(r):
		res, level = k.reloadStream(r), slog.LevelDebug
	case k.Handler == nil:
		res = k.renderError(r, &Error{Status: http.StatusNotFound}, nil)
	default:
		res = k.Handler.Respond(r)
	}
	if err := r.ensureBrowsersKeep(res.cookies); err != nil {
		res = k.renderError(r, err, nil)
	}

	if res.Header.Get(RequestIDHeader) == "" {
		res.Header.Set(RequestIDHeader, r.ID())
	}

	written := &statusWriter{ResponseWriter: w}
	res.write(written, r)
	status = cmp.Or(written.status, res.status())
}

// statusWriter records the status that was sent, which only the writer
// knows for a file, a range request, or a standard handler.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 && status >= 200 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}

	return w.ResponseWriter.Write(p)
}

// ReadFrom keeps the connection's fast path for sending a file.
func (w *statusWriter) ReadFrom(src io.Reader) (int64, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}

	return io.Copy(w.ResponseWriter, src)
}

// Flush supports handlers that ask the writer itself to flush.
func (w *statusWriter) Flush() {
	http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap lets [http.ResponseController] reach the connection, to hijack it
// or set its deadlines.
func (w *statusWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (k *Kernel) isHealthCheck(r *Request) bool {
	return k.Health != "" && r.URL.Path == k.Health && (r.Method == http.MethodGet || r.Method == http.MethodHead)
}

const healthy = `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><title>Application up</title>
<style>html{min-height:100%;background:linear-gradient(oklch(84.5% 0.143 164.978),#fff)}</style></head><body></body></html>`

// request wraps a standard request in the state the pipeline shares.
func (k *Kernel) request(hr *http.Request) *Request {
	cfg := k.config()
	id := requestID(hr.Header)
	ctx, cancel := context.WithCancel(db.TrackWrites(hr.Context()))
	hr = hr.WithContext(context.WithValue(ctx, requestIDKey{}, id))
	if cloudID := hr.Header.Get("Cloud-Request-ID"); cloudID != "" {
		hr = hr.WithContext(cloud.WithRequestID(hr.Context(), cloudID))
	}
	ip, secure := k.Proxies.apply(hr)
	k.trimTrailingSlashes(hr)
	r := &Request{}
	root := scheme(secure) + "://" + hr.Host
	hr = hr.WithContext(scope.With(hr.Context(), requestApplication{k.application(), root, r}))
	hr = hr.WithContext(head.NewContext(hr.Context(), k.Head, head.Page{Name: cfg.App.Name, Root: root, URL: hr.URL}))
	if socket := hr.Header.Get(broadcast.SocketHeader); socket != "" {
		hr = hr.WithContext(broadcast.WithRequestSocket(hr.Context(), socket))
	}

	cookies := hr.Cookies()
	for _, c := range cookies {
		c.Value = cookie.Unescape(c.Value)
	}

	st := &state{
		kernel:   k,
		received: time.Now(),
		id:       id,
		ip:       ip,
		secure:   secure,
		cookies:  cookies,
		cancel:   cancel,
		cleanup:  &cleanup{},

		limits: &Limits{
			Body:    2 << 20,
			Uploads: 16 << 20,
			Fields:  cfg.Server.MaxInputVars,
			Files:   cfg.Server.MaxFileUploads,
		},
	}

	if hr.Body != nil && hr.Body != http.NoBody {
		mediaType, _, _ := mime.ParseMediaType(hr.Header.Get("Content-Type"))
		hr.Body = &limitedBody{body: hr.Body, limits: st.limits, form: mediaType == "multipart/form-data"}
	}

	*r = Request{Request: hr, state: st}

	return r
}

// trimTrailingSlashes routes /users/ as /users, so routing and everything
// after it sees the path without the slash. A directory of static files
// keeps its slash: the file server redirects /docs to /docs/ to serve its
// index.html, so trimming it would loop.
//
// The slashes are trimmed from the path as it was sent, so an encoded slash
// that ends a parameter, as in /users/a%2F, stays part of its value.
func (k *Kernel) trimTrailingSlashes(hr *http.Request) {
	escaped := hr.URL.EscapedPath()
	if len(escaped) <= 1 || !strings.HasSuffix(escaped, "/") {
		return
	}

	path := hr.URL.Path
	if k.Public != "" && !strings.Contains(path, "..") {
		if info, err := os.Stat(filepath.Join(k.Public, filepath.FromSlash(path))); err == nil && info.IsDir() {
			return
		}
	}

	trimmed := *hr.URL
	trimmed.RawPath = trimSlashes(escaped)
	trimmed.Path, _ = url.PathUnescape(trimmed.RawPath)
	hr.URL = &trimmed
}

func trimSlashes(path string) string {
	if trimmed := strings.TrimRight(path, "/"); trimmed != "" {
		return trimmed
	}

	return "/"
}

// RequestIDHeader is the HTTP header used to read an incoming request ID and
// return the active request ID on responses.
const RequestIDHeader = "X-Request-Id"

type requestIDKey struct{}

// RequestID returns the request ID carried by ctx, or "" if ctx is not
// associated with an HTTP request.
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)

	return id
}

// requestID keeps the ID a load balancer gave the request, so one ID follows
// it through every service, and makes a new one otherwise.
func requestID(header http.Header) string {
	if id := header.Get(RequestIDHeader); isReasonableID(id) {
		return id
	}

	var id [16]byte
	rand.Read(id[:])

	return hex.EncodeToString(id[:])
}

// isReasonableID reports whether a client's ID is safe to log. An ID with
// spaces or line breaks could forge a log line.
func isReasonableID(id string) bool {
	if len(id) < 1 || len(id) > 128 {
		return false
	}
	for _, char := range []byte(id) {
		if !isAlphanumeric(char) && !strings.ContainsRune("-_.:", rune(char)) {
			return false
		}
	}

	return true
}

type captureKey struct{}

type capture struct {
	into         *Captured
	plainCookies []string
}

// Captured holds request and error state recorded by [Kernel.ServeHTTP] for a
// request tagged with [Capture].
type Captured struct {
	// Request is the [*Request] observed by the application, including its
	// matched route and session.
	Request *Request
	// Cause is the error that produced the response, or nil.
	Cause error
	// Reported holds all errors reported during the request, in order.
	Reported []error

	mu sync.Mutex
	// answered stops what a handler past its deadline does from changing
	// the record once the kernel has returned.
	answered bool
}

// record changes the record, unless the kernel has answered.
func (c *Captured) record(change func()) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.answered {
		change()
	}
}

// Capture returns a shallow copy of hr that instructs [Kernel.ServeHTTP] to
// populate into with the processed [*Request], error cause, and reported
// errors for test assertions. Cookie names listed in plainCookies bypass
// decryption in [go.laravel.com/middleware.EncryptCookies].
func Capture(hr *http.Request, into *Captured, plainCookies ...string) *http.Request {
	return hr.WithContext(context.WithValue(hr.Context(), captureKey{}, capture{into, plainCookies}))
}

// Connection returns the named [*db.DB] from k.Connections. It panics if no
// connection with that name is configured.
func (k *Kernel) Connection(name string) *db.DB {
	if conn, ok := k.Connections[name]; ok {
		return conn
	}
	if len(k.Connections) == 0 {
		panic(fmt.Sprintf("web: the application has no database connection named %q: add it to config.Database.Connections", name))
	}

	panic(fmt.Sprintf("web: the application has no database connection named %q: its connections are %s", name, strings.Join(slices.Sorted(maps.Keys(k.Connections)), ", ")))
}
