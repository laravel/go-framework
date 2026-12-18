package config

import (
	"cmp"
	"strings"
)

// AI holds the AI SDK configuration read from environment variables.
type AI struct {
	// Default names the provider used when an agent or prompt does not pick
	// one, read from AI_PROVIDER. Defaults to "anthropic".
	Default string

	// Anthropic configures the Anthropic Messages API provider ("anthropic").
	Anthropic AIAnthropic
	// OpenAI configures the OpenAI Responses API provider ("openai").
	OpenAI AIOpenAI
	// Gemini configures the Google Gemini Interactions API provider ("gemini").
	Gemini AIGemini
	// LaravelCloud configures the Laravel Cloud Model Gateway provider ("laravel-cloud").
	LaravelCloud AILaravelCloud
	// XAI configures the xAI Grok Responses API provider ("xai").
	XAI AIXAI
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
	// GEMINI_MODEL. Defaults to "gemini-4-neon".
	DefaultModel string
	// CheapestModel is used for ai.Cheapest, read from GEMINI_CHEAPEST_MODEL.
	// Defaults to "gemini-4-hydrogen".
	CheapestModel string
	// SmartestModel is used for ai.Smartest, read from GEMINI_SMARTEST_MODEL.
	// Defaults to "gemini-4-neon".
	SmartestModel string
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
	// Headers are extra HTTP headers sent on every request.
	Headers map[string]string
}

// AIOpenAICompatible holds settings for an OpenAI-compatible Chat Completions
// provider, such as Ollama, OpenRouter, Groq, or vLLM.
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
	// Headers are extra HTTP headers sent on every request.
	Headers map[string]string
}

func aiFromEnv(env *Env) AI {
	ollamaModel := env.String("OLLAMA_MODEL", "llama3.2")

	return AI{
		Default: strings.ToLower(env.String("AI_PROVIDER", "anthropic")),
		Anthropic: AIAnthropic{
			APIKey:        env.String("ANTHROPIC_API_KEY", ""),
			BaseURL:       strings.TrimRight(cmp.Or(env.String("ANTHROPIC_URL", ""), env.String("ANTHROPIC_BASE_URL", ""), "https://api.anthropic.com"), "/"),
			Version:       env.String("ANTHROPIC_VERSION", "2023-06-01"),
			DefaultModel:  env.String("ANTHROPIC_MODEL", "claude-sonnet-5-5"),
			CheapestModel: env.String("ANTHROPIC_CHEAPEST_MODEL", "claude-haiku-5-5"),
			SmartestModel: env.String("ANTHROPIC_SMARTEST_MODEL", "claude-fable-5-2"),
		},
		OpenAI: AIOpenAI{
			APIKey:        env.String("OPENAI_API_KEY", ""),
			BaseURL:       strings.TrimRight(cmp.Or(env.String("OPENAI_URL", ""), env.String("OPENAI_BASE_URL", ""), "https://api.openai.com/v1"), "/"),
			Organization:  env.String("OPENAI_ORGANIZATION", ""),
			Project:       env.String("OPENAI_PROJECT", ""),
			DefaultModel:  env.String("OPENAI_MODEL", "gpt-6.2-sol"),
			CheapestModel: env.String("OPENAI_CHEAPEST_MODEL", "gpt-6-luna"),
			SmartestModel: env.String("OPENAI_SMARTEST_MODEL", "gpt-6.3-astra"),
		},
		Gemini: AIGemini{
			APIKey:        env.String("GEMINI_API_KEY", ""),
			BaseURL:       strings.TrimRight(cmp.Or(env.String("GEMINI_URL", ""), env.String("GEMINI_BASE_URL", ""), "https://generativelanguage.googleapis.com"), "/"),
			DefaultModel:  env.String("GEMINI_MODEL", "gemini-4-neon"),
			CheapestModel: env.String("GEMINI_CHEAPEST_MODEL", "gemini-4-hydrogen"),
			SmartestModel: env.String("GEMINI_SMARTEST_MODEL", "gemini-4-neon"),
		},
		LaravelCloud: AILaravelCloud{
			APIKey:        env.String("LARAVEL_CLOUD_MODEL_GATEWAY_API_KEY", ""),
			BaseURL:       strings.TrimRight(cmp.Or(env.String("LARAVEL_CLOUD_MODEL_GATEWAY_URL", ""), env.String("LARAVEL_CLOUD_MODEL_GATEWAY_BASE_URL", ""), "https://gateway.laravel.cloud"), "/"),
			DefaultModel:  cmp.Or(env.String("LARAVEL_CLOUD_MODEL", ""), env.String("LARAVEL_CLOUD_MODEL_GATEWAY_MODEL", ""), "anthropic/claude-sonnet-5-5"),
			CheapestModel: cmp.Or(env.String("LARAVEL_CLOUD_CHEAPEST_MODEL", ""), env.String("LARAVEL_CLOUD_MODEL_GATEWAY_CHEAPEST_MODEL", ""), "anthropic/claude-haiku-5-5"),
			SmartestModel: cmp.Or(env.String("LARAVEL_CLOUD_SMARTEST_MODEL", ""), env.String("LARAVEL_CLOUD_MODEL_GATEWAY_SMARTEST_MODEL", ""), "anthropic/claude-fable-5-2"),
		},
		XAI: AIXAI{
			APIKey:        env.String("XAI_API_KEY", ""),
			BaseURL:       strings.TrimRight(cmp.Or(env.String("XAI_URL", ""), env.String("XAI_BASE_URL", ""), "https://api.x.ai/v1"), "/"),
			DefaultModel:  env.String("XAI_MODEL", "grok-4.7"),
			CheapestModel: env.String("XAI_CHEAPEST_MODEL", "grok-4.20-non-reasoning"),
			SmartestModel: env.String("XAI_SMARTEST_MODEL", "grok-4.7"),
		},
		Ollama: AIOpenAICompatible{
			APIKey:        env.String("OLLAMA_API_KEY", ""),
			BaseURL:       strings.TrimRight(cmp.Or(env.String("OLLAMA_URL", ""), env.String("OLLAMA_BASE_URL", ""), "http://localhost:11434/v1"), "/"),
			DefaultModel:  ollamaModel,
			CheapestModel: env.String("OLLAMA_CHEAPEST_MODEL", ollamaModel),
			SmartestModel: env.String("OLLAMA_SMARTEST_MODEL", ollamaModel),
		},
	}
}
