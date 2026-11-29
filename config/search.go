package config

import (
	"errors"
	"fmt"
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
	// Embedder is the embedder that embeds the documents and the terms of
	// semantic and hybrid searches of models without an embedding field: a
	// [HuggingFaceEmbedder] or an [OpenAIEmbedder], which search:index sets
	// up in each index's settings, or a [NamedEmbedder] that the application
	// set up itself. It's nil without one.
	//
	// MEILISEARCH_EMBEDDING_SOURCE, huggingFace or openAi, selects the first
	// two, with the model that MEILISEARCH_EMBEDDING_MODEL names and, for
	// OpenAI, the key that MEILISEARCH_EMBEDDING_API_KEY holds, which are
	// both required. MEILISEARCH_EMBEDDER names the third. Setting both
	// MEILISEARCH_EMBEDDER and MEILISEARCH_EMBEDDING_SOURCE is an error.
	Embedder MeilisearchEmbedder
}

// MeilisearchEmbedder is an embedder that Meilisearch embeds with: a
// [HuggingFaceEmbedder], an [OpenAIEmbedder], or a [NamedEmbedder].
type MeilisearchEmbedder interface {
	meilisearchEmbedder()
}

// HuggingFaceEmbedder embeds with a Hugging Face model that Meilisearch
// downloads and runs itself, such as BAAI/bge-small-en-v1.5.
type HuggingFaceEmbedder struct {
	// Model is the model's name on Hugging Face, which decides the
	// embeddings' dimensions.
	Model string
}

// OpenAIEmbedder embeds with an OpenAI model, which Meilisearch calls with
// the API key.
type OpenAIEmbedder struct {
	// Model is the model's name, such as text-embedding-3-small, which
	// decides the embeddings' dimensions and cost.
	Model string
	// APIKey is the OpenAI API key that Meilisearch calls OpenAI with.
	APIKey string
}

// NamedEmbedder is an embedder that the application set up in each index's
// settings itself, which Laravel uses by its name and leaves as it is.
type NamedEmbedder struct {
	Name string
}

func (HuggingFaceEmbedder) meilisearchEmbedder() {}
func (OpenAIEmbedder) meilisearchEmbedder()      {}
func (NamedEmbedder) meilisearchEmbedder()       {}

// meilisearchEmbedderFromEnv reads the Meilisearch embedder, and records an
// error when both kinds of variable are set.
func meilisearchEmbedderFromEnv(env *Env) MeilisearchEmbedder {
	name := env.String("MEILISEARCH_EMBEDDER", "")
	source := Value(env, "MEILISEARCH_EMBEDDING_SOURCE", "", func(value string) (string, error) {
		if value != "huggingFace" && value != "openAi" {
			return "", errors.New("isn't an embedding source: use huggingFace or openAi")
		}

		return value, nil
	})
	model := env.String("MEILISEARCH_EMBEDDING_MODEL", "")
	apiKey := env.String("MEILISEARCH_EMBEDDING_API_KEY", "")
	switch {
	case name != "" && source != "":
		env.record("MEILISEARCH_EMBEDDING_SOURCE", errors.New("config: MEILISEARCH_EMBEDDER and MEILISEARCH_EMBEDDING_SOURCE are both set, but Meilisearch embeds with one embedder: set MEILISEARCH_EMBEDDER to use an embedder you set up in each index's settings, or MEILISEARCH_EMBEDDING_SOURCE to have search:index set one up"))
	case name != "":
		return NamedEmbedder{Name: name}
	case source != "" && model == "":
		example := map[string]string{"huggingFace": "BAAI/bge-small-en-v1.5", "openAi": "text-embedding-3-small"}[source]
		env.record("MEILISEARCH_EMBEDDING_MODEL", fmt.Errorf("config: MEILISEARCH_EMBEDDING_SOURCE is set to %q, but MEILISEARCH_EMBEDDING_MODEL isn't set: name the model to embed with, such as %s", source, example))
	case source == "huggingFace":
		return HuggingFaceEmbedder{Model: model}
	case source == "openAi" && apiKey == "":
		env.record("MEILISEARCH_EMBEDDING_API_KEY", errors.New(`config: MEILISEARCH_EMBEDDING_SOURCE is set to "openAi", but MEILISEARCH_EMBEDDING_API_KEY isn't set: set it to the OpenAI API key that Meilisearch embeds with`))
	case source == "openAi":
		return OpenAIEmbedder{Model: model, APIKey: apiKey}
	}

	return nil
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
			Embedder: meilisearchEmbedderFromEnv(env),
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
