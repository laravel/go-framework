// Package config holds an application's configuration.
//
// A [Config] has a section for each part of the framework. Laravel builds it
// once, from environment variables and the application's .env file, when it
// builds the application, and code reads it with [From] from the context it
// receives:
//
//	debug := config.From(ctx).App.Debug
//
// An application reads settings of its own from the [Env] that Laravel passes
// to the constructor of its services. The application doesn't start when one
// of those variables holds a value that Env can't read:
//
//	func New(env *config.Env, app *laravel.App) Services {
//		return Services{Billing: billing.NewClient(env.String("STRIPE_KEY", ""))}
//	}
package config

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/laravel/go-framework/crypt"
	"github.com/laravel/go-framework/internal/scope"
	"github.com/laravel/go-framework/lottery"
)

// Config is an application's configuration. Every request shares it, so
// treat it as read-only once the application is built.
type Config struct {
	App      App
	Server   Server
	Session  Session
	Database Database
	Cache    Cache
	Log      Log
	Inertia  Inertia
	Features Features

	Broadcasting Broadcasting

	Filesystems Filesystems
	Mail        Mail
	SMS         SMS
	Slack       Slack
	Hashing     Hashing
	Social      Social
	Queue       Queue
	Redis       Redis
	Tracing     Tracing
	Workflow    Workflow

	// Cloud is where the application sends Laravel Cloud its log lines and
	// errors.
	Cloud LaravelCloud
}

// Cache holds the cache's settings.
type Cache struct {
	// Store is where cached values are kept, from CACHE_STORE: memory,
	// database, redis, failover, discard, or a store that a package added.
	Store string
	// Connection names the database store's connection in
	// [Database.Connections], from DB_CACHE_CONNECTION. Empty means the
	// default database.
	Connection string
	// Prefix goes in front of every key, from CACHE_PREFIX, so applications
	// that share a store don't read each other's values. The default comes
	// from the application's name, such as laravel_cache_.
	Prefix string
	// Table is the database store's table, from DB_CACHE_TABLE.
	Table string
	// LockTable is the database store's table for locks, from
	// DB_CACHE_LOCK_TABLE.
	LockTable string
	// RedisConnection names the redis store's connection in
	// [Redis.Connections], from REDIS_CACHE_CONNECTION. The default is
	// cache, which keeps values in their own database, so flushing the
	// cache leaves the application's other keys alone.
	RedisConnection string
	// RedisLockConnection names the connection that the redis store keeps
	// locks on, from REDIS_CACHE_LOCK_CONNECTION. The default is default,
	// so flushing the cache doesn't release locks.
	RedisLockConnection string
	// FailoverStores are the stores that the failover store tries in
	// order, from CACHE_FAILOVER_STORES, such as redis,database. The
	// default is database,memory.
	FailoverStores []string
}

// App holds the settings that describe the application itself.
type App struct {
	// Name is the application's name, from APP_NAME.
	Name string
	// Env is where the application runs, from APP_ENV.
	Env Environment
	// Debug shows error details in responses, from APP_DEBUG. Keep it off in
	// production.
	Debug bool
	// URL is where the application is served, from APP_URL, without a
	// trailing slash.
	URL string
	// Key is the encryption key, from APP_KEY.
	Key string
	// PreviousKeys are keys the application used before, from the
	// comma-separated APP_PREVIOUS_KEYS. They decrypt, but never encrypt.
	PreviousKeys []string
	// Cipher is the encryption algorithm, from APP_CIPHER.
	Cipher crypt.Cipher
	// SignedURLIgnore names query parameters that signed URLs ignore, from
	// the comma-separated APP_SIGNED_URL_IGNORE.
	SignedURLIgnore []string
	// BasePath is the application's root directory, from APP_BASE_PATH.
	// Relative paths, such as public, resolve against it.
	BasePath string
	// Cloud says the application runs on Laravel Cloud, which sets
	// LARAVEL_CLOUD. The application then trusts Cloud's proxies.
	Cloud bool
}

// StoragePath returns the path of elem in the storage directory beneath
// the base path, where the application keeps the files it writes:
//
//	invoice := cfg.App.StoragePath("app", "invoices", "1234.pdf")
func (a App) StoragePath(elem ...string) string {
	return filepath.Join(append([]string{a.BasePath, "storage"}, elem...)...)
}

// PublicPath returns the path of elem in the public directory beneath the
// base path, which the application serves as static files:
//
//	logo := cfg.App.PublicPath("images", "logo.svg")
func (a App) PublicPath(elem ...string) string {
	return filepath.Join(append([]string{a.BasePath, "public"}, elem...)...)
}

// An Environment names where the application runs. Any name is an
// environment; these are the ones the framework knows.
type Environment string

const (
	Local      Environment = "local"
	Testing    Environment = "testing"
	Staging    Environment = "staging"
	Production Environment = "production"
)

// Server holds the HTTP server's settings.
type Server struct {
	// Host is the address to listen on, from SERVER_HOST.
	Host string
	// Port is the port to listen on, from SERVER_PORT.
	Port int
	// ShutdownTimeout is how long requests in flight get to finish once the
	// server is told to stop, from SERVER_SHUTDOWN_TIMEOUT in seconds.
	ShutdownTimeout time.Duration
	// MaxFileUploads is how many files one request may upload, from
	// SERVER_MAX_FILE_UPLOADS.
	MaxFileUploads int
	// MaxInputVars is how many fields one request may send, from
	// SERVER_MAX_INPUT_VARS.
	MaxInputVars int
	// MaxConnections is how many concurrent TCP connections the server
	// accepts at once, from SERVER_MAX_CONNECTIONS. Zero disables the limit.
	MaxConnections int
}

// Session holds the session's settings. Cookies the application sets copy
// Path, Domain, Secure, and SameSite.
type Session struct {
	// Driver is where session data is kept, from SESSION_DRIVER: cookie,
	// file, database, redis, memory, or a store that a package added.
	Driver string
	// Connection names the database driver's connection in
	// [Database.Connections], or the redis driver's in
	// [Redis.Connections], from SESSION_CONNECTION. Empty means the default
	// database, or the default Redis connection.
	Connection string
	// Table is the database driver's table, from SESSION_TABLE.
	Table string
	// Lottery is the odds that a request also deletes the sessions that
	// have been idle longer than Lifetime, for a store that keeps them
	// until then, such as the database driver's. The default is 2 in 100.
	Lottery lottery.Lottery
	// Lifetime is how long an idle session lasts, from SESSION_LIFETIME in
	// minutes.
	Lifetime time.Duration
	// ExpireOnClose ends the session when the browser closes, from
	// SESSION_EXPIRE_ON_CLOSE.
	ExpireOnClose bool
	// Encrypt encrypts session data before it is stored, from
	// SESSION_ENCRYPT. The cookie driver always encrypts.
	Encrypt bool
	// Cookie is the session cookie's name, from SESSION_COOKIE. The default
	// comes from the application's name, such as laravel_session.
	Cookie string
	// Path is the cookie's path, from SESSION_PATH.
	Path string
	// Domain is the cookie's domain, from SESSION_DOMAIN.
	Domain string
	// Secure says when the cookie is sent only over HTTPS, from
	// SESSION_SECURE_COOKIE.
	Secure Secure
	// HTTPOnly hides the cookie from JavaScript, from SESSION_HTTP_ONLY.
	HTTPOnly bool
	// SameSite is the cookie's SameSite attribute, from SESSION_SAME_SITE:
	// lax, strict, or none.
	SameSite http.SameSite
}

// Secure says when a cookie is sent only over HTTPS. The zero value,
// [SecureAuto], follows the request.
type Secure int

const (
	SecureAuto   Secure = iota // when the request arrived over HTTPS
	SecureAlways               // always
	SecureNever                // never
)

// Inertia holds the settings of Inertia's server-side rendering.
type Inertia struct {
	// SSR renders Inertia pages on the server first, from INERTIA_SSR.
	SSR bool
	// SSRURL is where the server-side rendering server listens, from
	// INERTIA_SSR_URL.
	SSRURL string
}

// From returns the configuration of the application that ctx belongs to,
// such as a request, a job, or a command:
//
//	name := config.From(ctx).App.Name
//
// It panics when ctx doesn't carry the application, such as
// context.Background().
func From(ctx context.Context) *Config {
	return scope.Get[interface{ Config() *Config }](ctx, "config.From").Config()
}

// Default returns the configuration of an application with no environment
// variables set.
func Default() *Config {
	return FromEnv(NewEnv(nil))
}

// FromEnv returns the configuration that env describes. Check [Env.Err]
// afterward for the settings that are invalid.
func FromEnv(env *Env) *Config {
	name := env.String("APP_NAME", "Laravel")
	cloud := env.Bool("LARAVEL_CLOUD", false)

	return &Config{
		App: App{
			Name:            name,
			Env:             Environment(env.String("APP_ENV", string(Production))),
			Debug:           env.Bool("APP_DEBUG", false),
			URL:             strings.TrimRight(env.String("APP_URL", "http://localhost"), "/"),
			Key:             env.String("APP_KEY", ""),
			PreviousKeys:    env.List("APP_PREVIOUS_KEYS"),
			Cipher:          Value(env, "APP_CIPHER", crypt.AES256CBC, parseCipher),
			SignedURLIgnore: env.List("APP_SIGNED_URL_IGNORE"),
			BasePath:        env.String("APP_BASE_PATH", "."),
			Cloud:           cloud,
		},
		Server: serverFromEnv(env, cloud),
		Session: Session{
			Driver:        strings.ToLower(env.String("SESSION_DRIVER", "cookie")),
			Connection:    env.String("SESSION_CONNECTION", ""),
			Table:         env.String("SESSION_TABLE", "sessions"),
			Lottery:       lottery.Odds(2, 100),
			Lifetime:      time.Duration(Value(env, "SESSION_LIFETIME", 120, parseCount)) * time.Minute,
			ExpireOnClose: env.Bool("SESSION_EXPIRE_ON_CLOSE", false),
			Encrypt:       env.Bool("SESSION_ENCRYPT", false),
			Cookie:        env.String("SESSION_COOKIE", slug(name)+"_session"),
			Path:          env.String("SESSION_PATH", "/"),
			Domain:        env.String("SESSION_DOMAIN", ""),
			Secure:        Value(env, "SESSION_SECURE_COOKIE", SecureAuto, parseSecure),
			HTTPOnly:      env.Bool("SESSION_HTTP_ONLY", true),
			SameSite:      Value(env, "SESSION_SAME_SITE", http.SameSiteLaxMode, parseSameSite),
		},
		Database: databaseFromEnv(env),
		Cache: Cache{
			Store:      strings.ToLower(env.String("CACHE_STORE", "memory")),
			Connection: env.String("DB_CACHE_CONNECTION", ""),
			Prefix:     env.String("CACHE_PREFIX", slug(name)+"_cache_"),
			Table:      env.String("DB_CACHE_TABLE", "cache"),
			LockTable:  env.String("DB_CACHE_LOCK_TABLE", "cache_locks"),

			RedisConnection:     env.String("REDIS_CACHE_CONNECTION", "cache"),
			RedisLockConnection: env.String("REDIS_CACHE_LOCK_CONNECTION", "default"),
			FailoverStores:      failoverStores(env),
		},
		Log: logFromEnv(env),
		Inertia: Inertia{
			SSR:    env.Bool("INERTIA_SSR", false),
			SSRURL: strings.TrimRight(env.String("INERTIA_SSR_URL", "http://127.0.0.1:13714"), "/"),
		},
		Features: featuresFromEnv(env),

		Broadcasting: broadcastingFromEnv(env),

		Filesystems: filesystemsFromEnv(env),
		Mail:        mailFromEnv(env, name),
		SMS:         smsFromEnv(env),
		Slack:       slackFromEnv(env),
		Hashing:     hashingFromEnv(env),
		Social:      socialFromEnv(env),
		Queue:       queueFromEnv(env),
		Redis:       redisFromEnv(env),
		Tracing:     tracingFromEnv(env),
		Workflow:    workflowFromEnv(env),

		Cloud: cloudFromEnv(env),
	}
}

// serverFromEnv listens where Laravel Cloud expects, on every interface and
// Cloud's PORT, unless SERVER_HOST or SERVER_PORT say otherwise.
func serverFromEnv(env *Env, cloud bool) Server {
	host, port := "127.0.0.1", 8000
	if cloud {
		host = "::"
		// PORT is Cloud's to set, not the application's, so an invalid one
		// keeps the default instead of stopping the application.
		if cloud, err := parsePort(env.String("PORT", "")); err == nil {
			port = cloud
		}
	}

	return Server{
		Host:            env.String("SERVER_HOST", host),
		Port:            Value(env, "SERVER_PORT", port, parsePort),
		ShutdownTimeout: time.Duration(Value(env, "SERVER_SHUTDOWN_TIMEOUT", 20, parseCount)) * time.Second,
		MaxFileUploads:  Value(env, "SERVER_MAX_FILE_UPLOADS", 20, parseCount),
		MaxInputVars:    Value(env, "SERVER_MAX_INPUT_VARS", 1000, parseCount),
		MaxConnections:  Value(env, "SERVER_MAX_CONNECTIONS", 8192, parseCount),
	}
}

func parseCipher(value string) (crypt.Cipher, error) {
	cipher, err := crypt.ParseCipher(value)
	if err != nil {
		return 0, errors.New("isn't a supported cipher: aes-128-cbc, aes-256-cbc, aes-128-gcm, or aes-256-gcm")
	}

	return cipher, nil
}

func parsePort(value string) (int, error) {
	port, err := strconv.ParseUint(value, 10, 16)
	if err != nil || port == 0 {
		return 0, errors.New("isn't a port from 1 to 65535")
	}

	return int(port), nil
}

func parseCount(value string) (int, error) {
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		return 0, errors.New("isn't a whole number of zero or more")
	}

	return n, nil
}

func parseSecure(value string) (Secure, error) {
	secure, err := parseBool(value)
	if err != nil {
		return SecureAuto, err
	}
	if secure {
		return SecureAlways, nil
	}

	return SecureNever, nil
}

func parseSameSite(value string) (http.SameSite, error) {
	switch strings.ToLower(value) {
	case "lax":
		return http.SameSiteLaxMode, nil
	case "strict":
		return http.SameSiteStrictMode, nil
	case "none":
		return http.SameSiteNoneMode, nil
	}

	return 0, errors.New("isn't lax, strict, or none")
}

// slug returns name's ASCII letters and digits in lower case, with each run of
// other characters as one underscore: "My App" is "my_app".
func slug(name string) string {
	ascii := strings.Map(func(r rune) rune {
		if r > unicode.MaxASCII {
			return -1
		}

		return unicode.ToLower(r)
	}, name)

	words := strings.FieldsFunc(ascii, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})

	return strings.Join(words, "_")
}

// failoverStores returns the stores in CACHE_FAILOVER_STORES, in lower case,
// or database then memory.
func failoverStores(env *Env) []string {
	stores := env.List("CACHE_FAILOVER_STORES")
	if len(stores) == 0 {
		return []string{"database", "memory"}
	}
	for i, store := range stores {
		stores[i] = strings.ToLower(store)
	}

	return stores
}
