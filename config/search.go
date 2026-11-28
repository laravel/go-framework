package config

import (
	"strings"
	"time"
)

// Search holds the settings of model search, which package search reads.
type Search struct {
	// Engine names the engine that answers searches, read from
	// SEARCH_ENGINE: database, the default, which searches each model's
	// table directly; meilisearch, typesense, or turbopuffer; discard, which
	// keeps nothing; or an engine in laravel.Options.SearchEngines.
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

	// Meilisearch configures the meilisearch engine.
	Meilisearch Meilisearch
	// Typesense configures the typesense engine.
	Typesense Typesense
	// Turbopuffer configures the turbopuffer engine.
	Turbopuffer Turbopuffer
}

// Meilisearch holds the settings of the meilisearch search engine.
type Meilisearch struct {
	// Host is the server's URL, read from MEILISEARCH_HOST. It defaults to
	// http://localhost:7700.
	Host string
	// Key is the API key, read from MEILISEARCH_KEY. A server without a
	// master key needs none.
	Key string
	// Embedder names an embedder in each index's settings, read from
	// MEILISEARCH_EMBEDDER, which embeds the documents and the terms of
	// semantic and hybrid searches of models without an embedding field.
	Embedder string
}

// Typesense holds the settings of the typesense search engine.
type Typesense struct {
	// Host is the server's host name, read from TYPESENSE_HOST. It defaults
	// to localhost.
	Host string
	// Port is the server's port, read from TYPESENSE_PORT. It defaults to
	// 8108.
	Port int
	// Protocol is http or https, read from TYPESENSE_PROTOCOL. It defaults
	// to http.
	Protocol string
	// APIKey is the API key, read from TYPESENSE_API_KEY.
	APIKey string
	// EmbeddingModel names a model that Typesense embeds with, read from
	// TYPESENSE_EMBEDDING_MODEL, such as ts/all-MiniLM-L12-v2. Collections
	// of models without an embedding field then hold an embedding of their
	// text fields, which semantic and hybrid searches compare.
	EmbeddingModel string
}

// Turbopuffer holds the settings of the turbopuffer search engine.
type Turbopuffer struct {
	// APIKey is the API key, read from TURBOPUFFER_API_KEY.
	APIKey string
	// Region is the region of the key's organization, read from
	// TURBOPUFFER_REGION. It defaults to gcp-us-central1.
	Region string
	// EmbeddingModel names a model that Turbopuffer embeds with, read from
	// TURBOPUFFER_EMBEDDING_MODEL. Namespaces of models without an embedding
	// field then hold an embedding of their text fields, which semantic and
	// hybrid searches compare.
	EmbeddingModel string
}

func searchFromEnv(env *Env) Search {
	return Search{
		Engine:      strings.ToLower(env.String("SEARCH_ENGINE", "database")),
		Prefix:      env.String("SEARCH_PREFIX", ""),
		Queue:       env.Bool("SEARCH_QUEUE", false),
		DebounceFor: 5 * time.Second,
		MaxWait:     time.Minute,
		Meilisearch: Meilisearch{
			Host:     env.String("MEILISEARCH_HOST", "http://localhost:7700"),
			Key:      env.String("MEILISEARCH_KEY", ""),
			Embedder: env.String("MEILISEARCH_EMBEDDER", ""),
		},
		Typesense: Typesense{
			Host:           env.String("TYPESENSE_HOST", "localhost"),
			Port:           env.Int("TYPESENSE_PORT", 8108),
			Protocol:       env.String("TYPESENSE_PROTOCOL", "http"),
			APIKey:         env.String("TYPESENSE_API_KEY", ""),
			EmbeddingModel: env.String("TYPESENSE_EMBEDDING_MODEL", ""),
		},
		Turbopuffer: Turbopuffer{
			APIKey:         env.String("TURBOPUFFER_API_KEY", ""),
			Region:         env.String("TURBOPUFFER_REGION", "gcp-us-central1"),
			EmbeddingModel: env.String("TURBOPUFFER_EMBEDDING_MODEL", ""),
		},
	}
}
