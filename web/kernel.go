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

	"github.com/laravel/go-framework/broadcast"
	"github.com/laravel/go-framework/cache"
	"github.com/laravel/go-framework/config"
	"github.com/laravel/go-framework/cookie"
	"github.com/laravel/go-framework/crypt"
	"github.com/laravel/go-framework/db"
	"github.com/laravel/go-framework/event"
	"github.com/laravel/go-framework/feature"
	"github.com/laravel/go-framework/hash"
	"github.com/laravel/go-framework/head"
	"github.com/laravel/go-framework/httpclient"
	"github.com/laravel/go-framework/internal/authguard"
	"github.com/laravel/go-framework/internal/cloud"
	"github.com/laravel/go-framework/internal/scope"
	"github.com/laravel/go-framework/internal/values"
	"github.com/laravel/go-framework/lottery"
	"github.com/laravel/go-framework/mail"
	"github.com/laravel/go-framework/notification"
	"github.com/laravel/go-framework/process"
	"github.com/laravel/go-framework/queue"
	"github.com/laravel/go-framework/redis"
	"github.com/laravel/go-framework/slack"
	"github.com/laravel/go-framework/sms"
	"github.com/laravel/go-framework/storage"
	"github.com/laravel/go-framework/urls"
	"github.com/laravel/go-framework/vite"
)

// A Kernel is the outermost layer of an application: an [http.Handler] that
// turns each standard request into a [Request], runs Handler, and writes the
// [Response] that comes back.
//
// Around the handler, it works out the visitor's address and scheme from
// trusted proxies, drops a trailing slash from the path, gives the request an
// ID, recovers panics, renders errors, and logs one line for the request.
//
// The laravel package builds the application's kernel. Build one yourself to
// test a handler or middleware on its own. The zero Kernel answers every
// request with a 404.
type Kernel struct {
	// Config is the application's configuration. Nil means the defaults.
	Config *config.Config
	// Handler answers requests: the global middleware around the router.
	Handler Handler
	// Errors customizes how errors are reported and rendered.
	Errors Errors
	// Head is the head metadata every page starts from.
	Head head.Config
	// Logger receives the request log and reported errors. Nil means
	// [slog.Default].
	Logger *slog.Logger
	// Proxies are the proxies whose forwarded headers are believed.
	Proxies Proxies
	// Health is the path of the health check, such as /up, which answers
	// without running Handler. Empty means there is none.
	Health string
	// Routes finds a route by name, for URL generation.
	Routes func(name string) (urls.NamedRoute, bool)
	// RouteKey returns what a URL holds for a route parameter's value, as
	// [urls.Generator.RouteKey] does. Nil leaves every value as it is.
	RouteKey func(value any, column string) (any, error)
	// AssetHash returns a hash of a package's file that the application
	// serves at /vendor/<namespace>/<name>, for view.VendorAsset.
	AssetHash func(namespace, name string) (string, bool)
	// Views are the application's views, which [View] renders by name.
	// Nil means the kernel has none.
	Views Views
	// Public is the directory of static files. A path that names one of its
	// directories keeps its trailing slash.
	Public string
	// Stop is closed when the server begins to shut down, which ends event
	// streams.
	Stop <-chan struct{}
	// Tracer starts the spans of requests, and of the work they do. Nil
	// starts none.
	Tracer trace.Tracer
	// Background runs the work that [Request.Background] starts, and
	// tracks it so shutdown waits for it. Nil runs it in a goroutine that
	// nothing waits for.
	Background func(ctx context.Context, work func(ctx context.Context))
	// DB is the application's database. Nil means it has none.
	DB *db.DB
	// Connections are the application's other databases, by name.
	Connections map[string]*db.DB
	// Events is the application's event dispatcher. Nil dispatches to no
	// listener.
	Events *event.Dispatcher
	// Cache is the application's cache. Nil means a memory cache of the
	// kernel's own.
	Cache *cache.Cache
	// NamedCache returns the application's cache in the store called name,
	// for cache.Named. Nil knows only Cache, under CACHE_STORE's name.
	NamedCache func(name string) (*cache.Cache, error)
	// Redis are the application's Redis connections. Nil means those that
	// Config describes.
	Redis *redis.Connections

	// Features are the application's feature flags. Nil means none, in a
	// memory store of the kernel's own.
	Features *feature.Features
	// Broadcast publishes the application's broadcasts. Nil means a
	// broadcaster that discards them.
	Broadcast *broadcast.Broadcaster
	// Storage is the application's default disk, from which the others are
	// reached. Nil means the disks that Config describes.
	Storage *storage.Disk
	// Mailer is the application's mailer. Nil means one of the kernel's own
	// that logs each email.
	Mailer *mail.Mailer
	// SMS is the application's texter. Nil means one of the kernel's own
	// that logs each text message.
	SMS *sms.Texter
	// Slack is the application's Slack app. Nil means one of the
	// kernel's own.
	Slack *slack.Bot
	// Queue is the application's queue. Nil means a queue whose jobs run
	// as they're dispatched.
	Queue *queue.Queue

	// Notifier sends the application's notifications. Nil means one that
	// sends email through Mailer and has no other channels.
	Notifier *notification.Notifier
	// HTTP is the application's HTTP client. Nil means one with Laravel's
	// defaults.
	HTTP *httpclient.Client
	// Process is the application's process runner. Nil means one with
	// Laravel's defaults.
	Process *process.Runner
	// Lottery decides the application's lottery draws. Nil leaves them to
	// chance.
	Lottery lottery.Results

	// Users are the application's auth.Users, by the user type each finds.
	// A user type without one uses auth.ModelUsers.
	Users map[reflect.Type]any

	// Services are the services that the application's packages registered,
	// then the application's own, which laravel.ServicesOf finds by type.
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

// Encrypter returns the application's encrypter. It fails when the
// application has no APP_KEY, or one that isn't valid for its cipher.
func (k *Kernel) Encrypter() (*crypt.Encrypter, error) {
	k.init()

	return k.appEncrypter, k.encrypterErr
}

// Context returns a copy of ctx that carries the kernel's application, so
// the framework's packages find it, as in config.From(ctx). Each request's
// context carries it already. The copy starts a unit of work, with fresh
// features and cache memos that remember the values they read.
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

// ServeHTTP answers a standard request.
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

// RequestIDHeader is the header a request's ID arrives in, and is returned
// in.
const RequestIDHeader = "X-Request-Id"

type requestIDKey struct{}

// RequestID returns the ID of the request that ctx belongs to, or "".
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

// Captured is what the kernel leaves for a test once it has answered a
// request that [Capture] marked.
type Captured struct {
	// Request is the request as the application saw it, with its route
	// and session.
	Request *Request
	// Cause is the error the response was rendered from, or nil.
	Cause error
	// Reported holds the errors the request reported, in order.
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

// Capture returns a copy of hr that makes the kernel fill in *into as it
// answers, so a test can inspect the request's session and route, and the
// errors it failed with and reported, once the response is back. The
// cookies named in plainCookies reach handlers as they were sent, though
// they aren't encrypted. The webtest package uses it.
func Capture(hr *http.Request, into *Captured, plainCookies ...string) *http.Request {
	return hr.WithContext(context.WithValue(hr.Context(), captureKey{}, capture{into, plainCookies}))
}

// Connection returns the kernel's database connection named name. It panics
// when the kernel has none by that name.
func (k *Kernel) Connection(name string) *db.DB {
	if conn, ok := k.Connections[name]; ok {
		return conn
	}
	if len(k.Connections) == 0 {
		panic(fmt.Sprintf("web: the application has no database connection named %q: add it to config.Database.Connections", name))
	}

	panic(fmt.Sprintf("web: the application has no database connection named %q: its connections are %s", name, strings.Join(slices.Sorted(maps.Keys(k.Connections)), ", ")))
}
