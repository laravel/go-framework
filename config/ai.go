package config

import (
	"cmp"
	"strings"
	"time"
)

// AI holds the AI SDK configuration read from environment variables.
type AI struct {
	// Default names the provider used when an agent or prompt does not pick
	// one, read from AI_PROVIDER. Defaults to "laravel-cloud".
	Default string
	// EmbeddingsProvider names the default provider for ai.Embed and
	// ai.Embeddings, read from AI_EMBEDDINGS_PROVIDER. Defaults to "laravel-cloud".
	EmbeddingsProvider string
	// ImagesProvider names the default provider for ai.Image, read from
	// AI_IMAGES_PROVIDER. Defaults to "gemini".
	ImagesProvider string
	// AudioProvider names the default provider for ai.Audio, read from
	// AI_AUDIO_PROVIDER. Defaults to "openai".
	AudioProvider string
	// TranscriptionProvider names the default provider for ai.Transcribe, read
	// from AI_TRANSCRIPTION_PROVIDER. Defaults to "openai".
	TranscriptionProvider string
	// ClassificationProvider names the default provider for ai.Classify, read
	// from AI_CLASSIFICATION_PROVIDER. Defaults to "laravel-cloud".
	ClassificationProvider string
	// RerankingProvider names the default provider for ai.Rerank, read from
	// AI_RERANKING_PROVIDER. Defaults to "cohere".
	RerankingProvider string

	// EmbeddingsCache enables global embedding caching when true, read from
	// AI_EMBEDDINGS_CACHE.
	EmbeddingsCache bool
	// EmbeddingsCacheStore selects a named cache store for cached embeddings,
	// read from AI_EMBEDDINGS_CACHE_STORE. Empty uses the default cache store.
	EmbeddingsCacheStore string
	// EmbeddingsCacheIndividually caches each batch input under its own key
	// when true, read from AI_EMBEDDINGS_CACHE_INDIVIDUALLY. Defaults to true.
	EmbeddingsCacheIndividually bool
	// EmbeddingsCacheTTL sets the default TTL for cached embeddings. Defaults
	// to 30 days.
	EmbeddingsCacheTTL time.Duration

	// Anthropic configures the Anthropic Messages API provider ("anthropic").
	Anthropic AIAnthropic
	// OpenAI configures the OpenAI Responses API provider ("openai").
	OpenAI AIOpenAI
	// Gemini configures the Google Gemini Interactions API provider ("gemini").
	Gemini AIGemini
	// LaravelCloud configures the Laravel Cloud Model Gateway provider ("laravel-cloud").
	LaravelCloud AILaravelCloud
	// XAI configures the xAI Grok provider ("xai").
	XAI AIXAI
	// ElevenLabs configures the ElevenLabs audio and transcription provider ("eleven").
	ElevenLabs AIElevenLabs
	// TypeSafe configures the TypeSafe Jev classification provider ("typesafe").
	TypeSafe AITypeSafe
	// Cohere configures the Cohere reranking provider ("cohere").
	Cohere AICohere
	// VoyageAI configures the Voyage AI reranking provider ("voyageai").
	VoyageAI AIVoyageAI
	// Jina configures the Jina reranking provider ("jina").
	Jina AIJina
	// Ollama configures the local Ollama OpenAI-compatible provider ("ollama").
	Ollama AIOpenAICompatible
}

// AIAnthropic holds settings for the built-in Anthropic Messages provider.
type AIAnthropic struct {
	// APIKey is sent in the x-api-key header, read from ANTHROPIC_API_KEY.
	APIKey string
	// BaseURL overrides the API origin, read from ANTHROPIC_URL or
	// ANTHROPIC_BASE_URL. Defaults to "https://api.anthropic.com".
	BaseURL string
	// Version is sent in the anthropic-version header, read from
	// ANTHROPIC_VERSION. Defaults to "2023-06-01".
	Version string
	// DefaultModel is used for balanced and unspecified model tiers, read from
	// ANTHROPIC_MODEL. Defaults to "claude-sonnet-5-5".
	DefaultModel string
	// CheapestModel is used for ai.Cheapest, read from ANTHROPIC_CHEAPEST_MODEL.
	// Defaults to "claude-haiku-5-5".
	CheapestModel string
	// SmartestModel is used for ai.Smartest, read from ANTHROPIC_SMARTEST_MODEL.
	// Defaults to "claude-fable-5-2".
	SmartestModel string
	// Headers are extra HTTP headers sent on every request.
	Headers map[string]string
}

// AIOpenAI holds settings for the built-in OpenAI Responses provider.
type AIOpenAI struct {
	// APIKey is sent as a bearer token, read from OPENAI_API_KEY.
	APIKey string
	// BaseURL overrides the API base URL, read from OPENAI_URL or
	// OPENAI_BASE_URL. Defaults to "https://api.openai.com/v1".
	BaseURL string
	// Organization is sent in OpenAI-Organization, read from OPENAI_ORGANIZATION.
	Organization string
	// Project is sent in OpenAI-Project, read from OPENAI_PROJECT.
	Project string
	// DefaultModel is used for balanced and unspecified model tiers, read from
	// OPENAI_MODEL. Defaults to "gpt-6.2-sol".
	DefaultModel string
	// CheapestModel is used for ai.Cheapest, read from OPENAI_CHEAPEST_MODEL.
	// Defaults to "gpt-6-luna".
	CheapestModel string
	// SmartestModel is used for ai.Smartest, read from OPENAI_SMARTEST_MODEL.
	// Defaults to "gpt-6.3-astra".
	SmartestModel string
	// EmbeddingModel is the default embedding model, read from
	// OPENAI_EMBEDDING_MODEL. Defaults to "text-embedding-3-small".
	EmbeddingModel string
	// EmbeddingDimensions optionally sets default embedding dimensions, read
	// from OPENAI_EMBEDDING_DIMENSIONS.
	EmbeddingDimensions int
	// ImageModel is the default image generation model, read from
	// OPENAI_IMAGE_MODEL. Defaults to "gpt-image-2.6-flare".
	ImageModel string
	// AudioModel is the default TTS model, read from OPENAI_AUDIO_MODEL.
	// Defaults to "gpt-4o-mini-tts".
	AudioModel string
	// TranscriptionModel is the default STT model, read from
	// OPENAI_TRANSCRIPTION_MODEL. Defaults to "gpt-transcribe".
	TranscriptionModel string
	// Headers are extra HTTP headers sent on every request.
	Headers map[string]string
}

// AIGemini holds settings for the built-in Google Gemini Interactions provider.
type AIGemini struct {
	// APIKey is sent in x-goog-api-key, read from GEMINI_API_KEY.
	APIKey string
	// BaseURL overrides the API origin, read from GEMINI_URL or
	// GEMINI_BASE_URL. Defaults to "https://generativelanguage.googleapis.com".
	BaseURL string
	// DefaultModel is used for balanced and unspecified model tiers, read from
	// GEMINI_MODEL. Defaults to "gemini-4-hydrogen".
	DefaultModel string
	// CheapestModel is used for ai.Cheapest, read from GEMINI_CHEAPEST_MODEL.
	// Defaults to "gemini-3.5-flash-lite".
	CheapestModel string
	// SmartestModel is used for ai.Smartest, read from GEMINI_SMARTEST_MODEL.
	// Defaults to "gemini-4-carbon".
	SmartestModel string
	// EmbeddingModel is the default embedding model, read from
	// GEMINI_EMBEDDING_MODEL. Defaults to "gemini-embedding-2".
	EmbeddingModel string
	// EmbeddingDimensions optionally sets default embedding dimensions, read
	// from GEMINI_EMBEDDING_DIMENSIONS.
	EmbeddingDimensions int
	// ClassificationModel is the default classification model, read from
	// GEMINI_CLASSIFICATION_MODEL. Defaults to "gemini-decision-2".
	ClassificationModel string
	// ImageModel is the default image generation model, read from
	// GEMINI_IMAGE_MODEL. Defaults to "gemini-nano-banana-3".
	ImageModel string
	// AudioModel is the default TTS model, read from GEMINI_AUDIO_MODEL.
	// Defaults to "gemini-3.8-flash-lite-tts".
	AudioModel string
	// TranscriptionModel is the default STT model, read from
	// GEMINI_TRANSCRIPTION_MODEL. Defaults to "gemini-3.5-transcribe".
	TranscriptionModel string
	// Headers are extra HTTP headers sent on every request.
	Headers map[string]string
}

// AILaravelCloud holds settings for the Laravel Cloud Model Gateway provider.
type AILaravelCloud struct {
	// APIKey is sent as a bearer token, read from
	// LARAVEL_CLOUD_MODEL_GATEWAY_API_KEY.
	APIKey string
	// BaseURL overrides the gateway origin, read from
	// LARAVEL_CLOUD_MODEL_GATEWAY_URL or LARAVEL_CLOUD_MODEL_GATEWAY_BASE_URL.
	// Defaults to "https://gateway.laravel.cloud".
	BaseURL string
	// DefaultModel is used for balanced and unspecified model tiers, read from
	// LARAVEL_CLOUD_MODEL. Defaults to "anthropic/claude-sonnet-5-5".
	DefaultModel string
	// CheapestModel is used for ai.Cheapest, read from
	// LARAVEL_CLOUD_CHEAPEST_MODEL. Defaults to "anthropic/claude-haiku-5-5".
	CheapestModel string
	// SmartestModel is used for ai.Smartest, read from
	// LARAVEL_CLOUD_SMARTEST_MODEL. Defaults to "anthropic/claude-fable-5-2".
	SmartestModel string
	// EmbeddingModel is the default embedding model, read from
	// LARAVEL_CLOUD_EMBEDDING_MODEL. Defaults to "amazon/nova-2-multimodal-embeddings".
	EmbeddingModel string
	// EmbeddingDimensions optionally sets default embedding dimensions.
	EmbeddingDimensions int
	// ClassificationModel is the default classification model, read from
	// LARAVEL_CLOUD_CLASSIFICATION_MODEL. Defaults to "cloudflare/clef-2".
	ClassificationModel string
	// Headers are extra HTTP headers sent on every request.
	Headers map[string]string
}

// AIXAI holds settings for the built-in xAI Grok provider.
type AIXAI struct {
	// APIKey is sent as a bearer token, read from XAI_API_KEY.
	APIKey string
	// BaseURL overrides the API base URL, read from XAI_URL or XAI_BASE_URL.
	// Defaults to "https://api.x.ai/v1".
	BaseURL string
	// DefaultModel is used for balanced and unspecified model tiers, read from
	// XAI_MODEL. Defaults to "grok-4.7".
	DefaultModel string
	// CheapestModel is used for ai.Cheapest, read from XAI_CHEAPEST_MODEL.
	// Defaults to "grok-4.20-non-reasoning".
	CheapestModel string
	// SmartestModel is used for ai.Smartest, read from XAI_SMARTEST_MODEL.
	// Defaults to "grok-4.7".
	SmartestModel string
	// ImageModel is the default image generation model, read from
	// XAI_IMAGE_MODEL. Defaults to "grok-imagine-image-2.0".
	ImageModel string
	// Headers are extra HTTP headers sent on every request.
	Headers map[string]string
}

// AIElevenLabs holds settings for the ElevenLabs audio and transcription
// provider ("eleven").
type AIElevenLabs struct {
	// APIKey is sent in the xi-api-key header, read from ELEVENLABS_API_KEY.
	APIKey string
	// BaseURL overrides the API base URL, read from ELEVENLABS_URL or
	// ELEVENLABS_BASE_URL. Defaults to "https://api.elevenlabs.io/v1".
	BaseURL string
	// AudioModel is the default TTS model, read from ELEVENLABS_AUDIO_MODEL.
	// Defaults to "eleven_multilingual_v2".
	AudioModel string
	// TranscriptionModel is the default STT model, read from
	// ELEVENLABS_TRANSCRIPTION_MODEL. Defaults to "scribe_v2".
	TranscriptionModel string
	// Headers are extra HTTP headers sent on every request.
	Headers map[string]string
}

// AITypeSafe holds settings for the TypeSafe Jev classification provider
// ("typesafe").
type AITypeSafe struct {
	// APIKey is sent as a bearer token, read from TYPESAFE_API_KEY.
	APIKey string
	// BaseURL overrides the API base URL, read from TYPESAFE_URL or
	// TYPESAFE_BASE_URL. Defaults to "https://api.typesafe.ai/v1".
	BaseURL string
	// ClassificationModel is the default classification model, read from
	// TYPESAFE_CLASSIFICATION_MODEL. Defaults to "jev-1.14.0".
	ClassificationModel string
	// Headers are extra HTTP headers sent on every request.
	Headers map[string]string
}

// AICohere holds settings for the Cohere reranking provider ("cohere").
type AICohere struct {
	// APIKey is sent as a bearer token, read from COHERE_API_KEY.
	APIKey string
	// BaseURL overrides the API base URL, read from COHERE_URL. Defaults to
	// "https://api.cohere.com/v2".
	BaseURL string
	// RerankingModel is the default reranking model, read from
	// COHERE_RERANKING_MODEL. Defaults to "rerank-v5.0-pro".
	RerankingModel string
	// Headers are extra HTTP headers sent on every request.
	Headers map[string]string
}

// AIVoyageAI holds settings for the Voyage AI reranking provider ("voyageai").
type AIVoyageAI struct {
	// APIKey is sent as a bearer token, read from VOYAGEAI_API_KEY.
	APIKey string
	// BaseURL overrides the API base URL, read from VOYAGEAI_URL. Defaults to
	// "https://api.voyageai.com/v1".
	BaseURL string
	// RerankingModel is the default reranking model, read from
	// VOYAGEAI_RERANKING_MODEL. Defaults to "rerank-3".
	RerankingModel string
	// Headers are extra HTTP headers sent on every request.
	Headers map[string]string
}

// AIJina holds settings for the Jina reranking provider ("jina").
type AIJina struct {
	// APIKey is sent as a bearer token, read from JINA_API_KEY.
	APIKey string
	// BaseURL overrides the API base URL, read from JINA_URL. Defaults to
	// "https://api.jina.ai/v1".
	BaseURL string
	// RerankingModel is the default reranking model, read from
	// JINA_RERANKING_MODEL. Defaults to "jina-reranker-v3.5".
	RerankingModel string
	// Headers are extra HTTP headers sent on every request.
	Headers map[string]string
}

// AIOpenAICompatible holds settings for an OpenAI-compatible provider, such as
// Ollama, OpenRouter, Groq, or vLLM.
type AIOpenAICompatible struct {
	// APIKey is sent as a bearer token when non-empty.
	APIKey string
	// BaseURL is the OpenAI-compatible base URL (typically ending in /v1).
	BaseURL string
	// DefaultModel is used for balanced and unspecified model tiers.
	DefaultModel string
	// CheapestModel is used for ai.Cheapest.
	CheapestModel string
	// SmartestModel is used for ai.Smartest.
	SmartestModel string
	// EmbeddingModel is the default embedding model.
	EmbeddingModel string
	// EmbeddingDimensions optionally sets default embedding dimensions.
	EmbeddingDimensions int
	// ImageModel is the default image generation model.
	ImageModel string
	// AudioModel is the default TTS model.
	AudioModel string
	// TranscriptionModel is the default STT model.
	TranscriptionModel string
	// Headers are extra HTTP headers sent on every request.
	Headers map[string]string
}

func aiFromEnv(env *Env) AI {
	ollamaModel := env.String("OLLAMA_MODEL", "llama3.2")

	return AI{
		Default:                     strings.ToLower(env.String("AI_PROVIDER", "laravel-cloud")),
		EmbeddingsProvider:          strings.ToLower(env.String("AI_EMBEDDINGS_PROVIDER", "laravel-cloud")),
		ImagesProvider:              strings.ToLower(env.String("AI_IMAGES_PROVIDER", "gemini")),
		AudioProvider:               strings.ToLower(env.String("AI_AUDIO_PROVIDER", "openai")),
		TranscriptionProvider:       strings.ToLower(env.String("AI_TRANSCRIPTION_PROVIDER", "openai")),
		ClassificationProvider:      strings.ToLower(env.String("AI_CLASSIFICATION_PROVIDER", "laravel-cloud")),
		RerankingProvider:           strings.ToLower(env.String("AI_RERANKING_PROVIDER", "cohere")),
		EmbeddingsCache:             env.Bool("AI_EMBEDDINGS_CACHE", false),
		EmbeddingsCacheStore:        env.String("AI_EMBEDDINGS_CACHE_STORE", ""),
		EmbeddingsCacheIndividually: env.Bool("AI_EMBEDDINGS_CACHE_INDIVIDUALLY", true),
		EmbeddingsCacheTTL:          30 * 24 * time.Hour,
		Anthropic: AIAnthropic{
			APIKey:        env.String("ANTHROPIC_API_KEY", ""),
			BaseURL:       strings.TrimRight(cmp.Or(env.String("ANTHROPIC_URL", ""), env.String("ANTHROPIC_BASE_URL", ""), "https://api.anthropic.com"), "/"),
			Version:       env.String("ANTHROPIC_VERSION", "2023-06-01"),
			DefaultModel:  env.String("ANTHROPIC_MODEL", "claude-sonnet-5-5"),
			CheapestModel: env.String("ANTHROPIC_CHEAPEST_MODEL", "claude-haiku-5-5"),
			SmartestModel: env.String("ANTHROPIC_SMARTEST_MODEL", "claude-fable-5-2"),
		},
		OpenAI: AIOpenAI{
			APIKey:              env.String("OPENAI_API_KEY", ""),
			BaseURL:             strings.TrimRight(cmp.Or(env.String("OPENAI_URL", ""), env.String("OPENAI_BASE_URL", ""), "https://api.openai.com/v1"), "/"),
			Organization:        env.String("OPENAI_ORGANIZATION", ""),
			Project:             env.String("OPENAI_PROJECT", ""),
			DefaultModel:        env.String("OPENAI_MODEL", "gpt-6.2-sol"),
			CheapestModel:       env.String("OPENAI_CHEAPEST_MODEL", "gpt-6-luna"),
			SmartestModel:       env.String("OPENAI_SMARTEST_MODEL", "gpt-6.3-astra"),
			EmbeddingModel:      env.String("OPENAI_EMBEDDING_MODEL", "text-embedding-3-small"),
			EmbeddingDimensions: env.Int("OPENAI_EMBEDDING_DIMENSIONS", 0),
			ImageModel:          env.String("OPENAI_IMAGE_MODEL", "gpt-image-2.6-flare"),
			AudioModel:          env.String("OPENAI_AUDIO_MODEL", "gpt-4o-mini-tts"),
			TranscriptionModel:  env.String("OPENAI_TRANSCRIPTION_MODEL", "gpt-transcribe"),
		},
		Gemini: AIGemini{
			APIKey:              env.String("GEMINI_API_KEY", ""),
			BaseURL:             strings.TrimRight(cmp.Or(env.String("GEMINI_URL", ""), env.String("GEMINI_BASE_URL", ""), "https://generativelanguage.googleapis.com"), "/"),
			DefaultModel:        env.String("GEMINI_MODEL", "gemini-4-hydrogen"),
			CheapestModel:       env.String("GEMINI_CHEAPEST_MODEL", "gemini-3.5-flash-lite"),
			SmartestModel:       env.String("GEMINI_SMARTEST_MODEL", "gemini-4-carbon"),
			EmbeddingModel:      env.String("GEMINI_EMBEDDING_MODEL", "gemini-embedding-2"),
			EmbeddingDimensions: env.Int("GEMINI_EMBEDDING_DIMENSIONS", 0),
			ClassificationModel: env.String("GEMINI_CLASSIFICATION_MODEL", "gemini-decision-2"),
			ImageModel:          env.String("GEMINI_IMAGE_MODEL", "gemini-nano-banana-3"),
			AudioModel:          env.String("GEMINI_AUDIO_MODEL", "gemini-3.8-flash-lite-tts"),
			TranscriptionModel:  env.String("GEMINI_TRANSCRIPTION_MODEL", "gemini-3.5-transcribe"),
		},
		LaravelCloud: AILaravelCloud{
			APIKey:              env.String("LARAVEL_CLOUD_MODEL_GATEWAY_API_KEY", ""),
			BaseURL:             strings.TrimRight(cmp.Or(env.String("LARAVEL_CLOUD_MODEL_GATEWAY_URL", ""), env.String("LARAVEL_CLOUD_MODEL_GATEWAY_BASE_URL", ""), "https://gateway.laravel.cloud"), "/"),
			DefaultModel:        cmp.Or(env.String("LARAVEL_CLOUD_MODEL", ""), env.String("LARAVEL_CLOUD_MODEL_GATEWAY_MODEL", ""), "anthropic/claude-sonnet-5-5"),
			CheapestModel:       cmp.Or(env.String("LARAVEL_CLOUD_CHEAPEST_MODEL", ""), env.String("LARAVEL_CLOUD_MODEL_GATEWAY_CHEAPEST_MODEL", ""), "anthropic/claude-haiku-5-5"),
			SmartestModel:       cmp.Or(env.String("LARAVEL_CLOUD_SMARTEST_MODEL", ""), env.String("LARAVEL_CLOUD_MODEL_GATEWAY_SMARTEST_MODEL", ""), "anthropic/claude-fable-5-2"),
			EmbeddingModel:      cmp.Or(env.String("LARAVEL_CLOUD_EMBEDDING_MODEL", ""), "amazon/nova-2-multimodal-embeddings"),
			EmbeddingDimensions: env.Int("LARAVEL_CLOUD_EMBEDDING_DIMENSIONS", 0),
			ClassificationModel: cmp.Or(env.String("LARAVEL_CLOUD_CLASSIFICATION_MODEL", ""), "cloudflare/clef-2"),
		},
		XAI: AIXAI{
			APIKey:        env.String("XAI_API_KEY", ""),
			BaseURL:       strings.TrimRight(cmp.Or(env.String("XAI_URL", ""), env.String("XAI_BASE_URL", ""), "https://api.x.ai/v1"), "/"),
			DefaultModel:  env.String("XAI_MODEL", "grok-4.7"),
			CheapestModel: env.String("XAI_CHEAPEST_MODEL", "grok-4.20-non-reasoning"),
			SmartestModel: env.String("XAI_SMARTEST_MODEL", "grok-4.7"),
			ImageModel:    env.String("XAI_IMAGE_MODEL", "grok-imagine-image-2.0"),
		},
		ElevenLabs: AIElevenLabs{
			APIKey:             env.String("ELEVENLABS_API_KEY", ""),
			BaseURL:            strings.TrimRight(cmp.Or(env.String("ELEVENLABS_URL", ""), env.String("ELEVENLABS_BASE_URL", ""), "https://api.elevenlabs.io/v1"), "/"),
			AudioModel:         env.String("ELEVENLABS_AUDIO_MODEL", "eleven_multilingual_v2"),
			TranscriptionModel: env.String("ELEVENLABS_TRANSCRIPTION_MODEL", "scribe_v2"),
		},
		TypeSafe: AITypeSafe{
			APIKey:              env.String("TYPESAFE_API_KEY", ""),
			BaseURL:             strings.TrimRight(cmp.Or(env.String("TYPESAFE_URL", ""), env.String("TYPESAFE_BASE_URL", ""), "https://api.typesafe.ai/v1"), "/"),
			ClassificationModel: env.String("TYPESAFE_CLASSIFICATION_MODEL", "jev-1.14.0"),
		},
		Cohere: AICohere{
			APIKey:         env.String("COHERE_API_KEY", ""),
			BaseURL:        strings.TrimRight(env.String("COHERE_URL", "https://api.cohere.com/v2"), "/"),
			RerankingModel: env.String("COHERE_RERANKING_MODEL", "rerank-v5.0-pro"),
		},
		VoyageAI: AIVoyageAI{
			APIKey:         env.String("VOYAGEAI_API_KEY", ""),
			BaseURL:        strings.TrimRight(env.String("VOYAGEAI_URL", "https://api.voyageai.com/v1"), "/"),
			RerankingModel: env.String("VOYAGEAI_RERANKING_MODEL", "rerank-3"),
		},
		Jina: AIJina{
			APIKey:         env.String("JINA_API_KEY", ""),
			BaseURL:        strings.TrimRight(env.String("JINA_URL", "https://api.jina.ai/v1"), "/"),
			RerankingModel: env.String("JINA_RERANKING_MODEL", "jina-reranker-v3.5"),
		},
		Ollama: AIOpenAICompatible{
			APIKey:         env.String("OLLAMA_API_KEY", ""),
			BaseURL:        strings.TrimRight(cmp.Or(env.String("OLLAMA_URL", ""), env.String("OLLAMA_BASE_URL", ""), "http://localhost:11434/v1"), "/"),
			DefaultModel:   ollamaModel,
			CheapestModel:  env.String("OLLAMA_CHEAPEST_MODEL", ollamaModel),
			SmartestModel:  env.String("OLLAMA_SMARTEST_MODEL", ollamaModel),
			EmbeddingModel: env.String("OLLAMA_EMBEDDING_MODEL", "nomic-embed-text"),
		},
	}
}
