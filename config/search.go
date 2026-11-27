package config

import (
	"strings"
	"time"
)

// Search holds the settings of model search, which package search reads.
type Search struct {
	// Engine names the engine that answers searches, read from
	// SEARCH_ENGINE. The database engine, the default, searches each model's
	// table directly.
	Engine string
	// Prefix is prepended to every index name, read from SEARCH_PREFIX, so
	// applications that share a search service don't share indexes.
	Prefix string
	// Queue syncs indexes with queued jobs instead of during the request
	// that writes the model, read from SEARCH_QUEUE.
	Queue bool
	// DebounceFor is how long a queued sync of one row waits for more writes
	// to the row before it runs. It defaults to 5 seconds.
	DebounceFor time.Duration
	// MaxWait is the longest a queued sync of one row waits while writes to
	// the row keep arriving. It defaults to 1 minute.
	MaxWait time.Duration
}

func searchFromEnv(env *Env) Search {
	return Search{
		Engine:      strings.ToLower(env.String("SEARCH_ENGINE", "database")),
		Prefix:      env.String("SEARCH_PREFIX", ""),
		Queue:       env.Bool("SEARCH_QUEUE", false),
		DebounceFor: 5 * time.Second,
		MaxWait:     time.Minute,
	}
}
