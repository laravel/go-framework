package config

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// Database holds the application's database connection settings.
type Database struct {
	// URL is the primary database connection string, read from DATABASE_URL,
	// such as postgres://postgres@127.0.0.1/laravel. Its scheme selects the
	// driver. When empty, the application runs without a default database.
	URL string
	// MaxConnections limits how many open connections the pool maintains, read
	// from DB_MAX_CONNECTIONS.
	MaxConnections int
	// WriteURL is the writer's connection string, read from DB_WRITE_URL,
	// such as postgres://app:secret@primary/app. When set, writes and
	// transactions use WriteURL, and URL remains the base that host-only
	// ReadHosts entries reuse. When empty, URL is the writer.
	WriteURL string
	// ReadHosts lists read replicas, read from DB_READ_HOSTS, such as
	// replica-1:5432,postgres://reader:secret@replica-2/app. Laravel routes
	// SELECT statements outside a transaction to a replica and sends all other
	// statements to the writer. A full URL entry is used as written, and a host
	// entry reuses URL's credentials, database name, and options with only the
	// host changed, and URL's port when the entry names none. When empty, every query uses the writer.
	ReadHosts []string
	// Sticky routes a request's or command's subsequent reads to the writer
	// once it has executed a write, read from DB_STICKY, so code reads its own
	// writes while replicas catch up.
	Sticky bool
	// TimePrecision controls how finely the database stores timestamps, read
	// from DB_TIME_PRECISION as fractional digits of a second from 0 to 6 (for
	// example, 0 for [time.Second]). Queries truncate written times to this
	// precision, and schema builder time columns keep the same number of
	// digits. Zero defaults to [time.Microsecond].
	TimePrecision time.Duration
	// MaxLifetime sets how long a pooled connection stays open before the pool
	// replaces it. Zero keeps connections open indefinitely.
	MaxLifetime time.Duration
	// Default names the entry in [Database.Connections] to use as the default
	// database instead of URL and the top-level fields, read from
	// DB_CONNECTION. When empty, Laravel uses URL.
	Default string
	// Connections holds additional named database connections that
	// db.Connection(ctx, name) resolves. [FromEnv] leaves this map empty so
	// your application can populate it from its own environment variables:
	//
	//	cfg.Database.Connections = map[string]config.Connection{
	//		"reporting": {URL: env.String("REPORTING_DATABASE_URL", "")},
	//	}
	Connections map[string]Connection
}

// Connection holds the settings for a named database connection in
// [Database.Connections].
type Connection struct {
	// URL is the connection string, following the same format as
	// [Database.URL]. When empty, every query on this connection returns an
	// error.
	URL string
	// MaxConnections limits how many open connections the pool maintains. Zero
	// defaults to 10.
	MaxConnections int
	// WriteURL is the writer's connection string, matching
	// [Database.WriteURL].
	WriteURL string
	// ReadHosts lists read replicas, matching [Database.ReadHosts].
	ReadHosts []string
	// Sticky routes reads to the writer after a write, matching
	// [Database.Sticky].
	Sticky bool
	// TimePrecision sets timestamp truncation precision, matching
	// [Database.TimePrecision].
	TimePrecision time.Duration
	// MaxLifetime sets how long a pooled connection stays open, matching
	// [Database.MaxLifetime].
	MaxLifetime time.Duration
}

func databaseFromEnv(env *Env, cloud bool) Database {
	url := env.String("DATABASE_URL", "")
	if cloud {
		url = cloudDatabaseURL(url)
	}

	return Database{
		Default:        env.String("DB_CONNECTION", ""),
		URL:            url,
		MaxConnections: Value(env, "DB_MAX_CONNECTIONS", 10, parseCount),
		WriteURL:       env.String("DB_WRITE_URL", ""),
		ReadHosts:      env.List("DB_READ_HOSTS"),
		Sticky:         env.Bool("DB_STICKY", false),
		TimePrecision:  Value(env, "DB_TIME_PRECISION", time.Microsecond, parseTimePrecision),
	}
}

func cloudDatabaseURL(url string) string {
	scheme, rest, ok := strings.Cut(url, "://")
	if !ok {
		return url
	}
	switch strings.ToLower(scheme) {
	case "postgres", "postgresql", "mysql", "mariadb":
	default:
		return url
	}

	authorityEnd := strings.IndexAny(rest, "/?#")
	if authorityEnd < 0 {
		authorityEnd = len(rest)
	}
	at := strings.LastIndexByte(rest[:authorityEnd], '@')
	if at < 0 || !strings.Contains(rest[:at], "+") {
		return url
	}

	return scheme + "://" + strings.ReplaceAll(rest[:at], "+", "%20") + rest[at:]
}

// parseTimePrecision reads fractional digits of seconds, such as 3 for
// time.Millisecond.
func parseTimePrecision(value string) (time.Duration, error) {
	digits, err := strconv.Atoi(value)
	if err != nil || digits < 0 || digits > 6 {
		return 0, errors.New("isn't a number of fractional digits from 0 to 6")
	}
	precision := time.Second
	for range digits {
		precision /= 10
	}

	return precision, nil
}
