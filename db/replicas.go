package db

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"net/url"
	"regexp"
	"strings"
	"sync"
)

// openReaders opens a pool for each of cfg.ReadHosts: cfg.URL with its host
// replaced, so a replica keeps the writer's credentials, database, and
// options.
func openReaders(cfg Config, driver Driver) ([]*sql.DB, error) {
	if len(cfg.ReadHosts) == 0 {
		return nil, nil
	}
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("db: read hosts need a database server's URL, such as postgres://user@primary/app, but the URL is %s", redact(cfg.URL))
	}

	var readers []*sql.DB
	for _, host := range cfg.ReadHosts {
		u.Host = host
		replica := cfg
		replica.URL = u.String()
		pool, _, err := driver.Open(replica)
		if err != nil {
			for _, reader := range readers {
				_ = reader.Close()
			}
			return nil, fmt.Errorf("db: the read host %s: %w", host, err)
		}
		readers = append(readers, pool)
	}

	return readers, nil
}

// Writer returns a shallow copy of d that routes all reads to the primary
// writer instead of read replicas, which is useful when reading a row that
// another request just wrote:
//
//	err := db.Table("orders").On(db.From(r).Writer()).Find(r, &order, id)
//
// When d has no configured [Config.ReadHosts], Writer returns d unchanged.
func (d *DB) Writer() *DB {
	if len(d.readers) == 0 {
		return d
	}
	return d.with(func(c *database) { c.readers = nil })
}

// TrackWrites returns a copy of ctx that records which sticky connections have
// written during the current unit of work so subsequent reads on those
// connections route to the writer. Prior writes are not carried over.
//
// HTTP requests, console commands, and queued jobs already run with write
// tracking enabled, so call TrackWrites only for custom long-lived loops such
// as a message consumer.
func TrackWrites(ctx context.Context) context.Context {
	return context.WithValue(ctx, writesKey{}, &writes{pools: map[*sql.DB]bool{}})
}

// ReadFromWriter forces all subsequent reads on every connection in ctx's
// request, command, or job to use the writer instead of read replicas:
//
//	db.ReadFromWriter(r)
//
// Outside a request, command, or job that already tracks writes, pass the
// returned context to subsequent queries.
func ReadFromWriter(ctx context.Context) context.Context {
	w := writesIn(ctx)
	if w == nil {
		ctx = TrackWrites(ctx)
		w = writesIn(ctx)
	}
	w.mu.Lock()
	w.all = true
	w.mu.Unlock()

	return ctx
}

type writesKey struct{}

// writes records the connections that a request or command wrote to, by
// their writer's pool.
type writes struct {
	mu    sync.Mutex
	pools map[*sql.DB]bool
	all   bool
}

func writesIn(ctx context.Context) *writes {
	w, _ := ctx.Value(writesKey{}).(*writes)

	return w
}

// reader returns the pool that runs query: a read replica for a select
// outside a transaction, unless the context reads from the writer, and the
// writer otherwise. A statement that the writer runs counts as a write for
// a sticky connection.
func (d *DB) reader(ctx context.Context, query string) *sql.DB {
	if len(d.readers) == 0 {
		return d.pool
	}
	if !isSelect(query) {
		d.wrote(ctx)
		return d.pool
	}
	if w := writesIn(ctx); w != nil {
		w.mu.Lock()
		writer := w.all || d.sticky && w.pools[d.pool]
		w.mu.Unlock()
		if writer {
			return d.pool
		}
	}

	return d.readers[rand.IntN(len(d.readers))]
}

// wrote records a write to a sticky connection in the context.
func (d *DB) wrote(ctx context.Context) {
	if !d.sticky {
		return
	}
	if w := writesIn(ctx); w != nil {
		w.mu.Lock()
		w.pools[d.pool] = true
		w.mu.Unlock()
	}
}

// isSelect reports whether a statement only reads, so a replica may run
// it. A statement that may write, such as insert ... returning, or a with
// clause, which may hold one on PostgreSQL, runs on the writer. So does a
// locking read, since a replica can't lock the writer's rows.
func isSelect(query string) bool {
	query = strings.TrimLeft(query, " \t\r\n(")
	if len(query) < 6 || !strings.EqualFold(query[:6], "select") {
		return false
	}

	return !locking.MatchString(query)
}

// locking matches the lock clauses of PostgreSQL, MySQL, and MariaDB. A
// match inside a string literal sends a read to the writer, which is safe.
var locking = regexp.MustCompile(`(?i)\bfor\s+(update|share|no\s+key\s+update|key\s+share)\b|\block\s+in\s+share\s+mode\b`)
