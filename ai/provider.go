package ai

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"iter"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/internal/fake"
	"go.laravel.com/internal/scope"
)

// TextRequest is the normalized single-step request handed to a [TextProvider].
type TextRequest struct {
	Model           string
	Instructions    string
	Messages        []Message
	Tools           []ToolSpec
	ToolChoice      ToolChoice
	OutputSchema    *Schema
	Temperature     *float64
	TopP            *float64
	MaxOutputTokens *int
	StopSequences   []string
	Seed            *int64
	Reasoning       ReasoningEffort
	ProviderOptions map[string]any
	Headers         map[string]string
	Timeout         time.Duration
}

// TextStep is the normalized output of a single model turn.
type TextStep struct {
	Text         string
	Reasoning    string
	ToolCalls    []ToolCall
	ReplayBlocks []ReplayBlock
	Citations    []Citation
	Usage        Usage
	FinishReason FinishReason
	ResponseID   string
	Model        string
	Provider     string
	Raw          jsontext.Value
}

// StreamChunkKind identifies the variant emitted by a [TextProvider.StreamText]
// sequence.
type StreamChunkKind string

const (
	ChunkTextDelta      StreamChunkKind = "text_delta"
	ChunkReasoningDelta StreamChunkKind = "reasoning_delta"
	ChunkToolCallDelta  StreamChunkKind = "tool_call_delta"
	ChunkToolCall       StreamChunkKind = "tool_call"
	ChunkCitation       StreamChunkKind = "citation"
	ChunkReplayBlock    StreamChunkKind = "replay_block"
	ChunkUsage          StreamChunkKind = "usage"
	ChunkFinish         StreamChunkKind = "finish"
)

// StreamChunk is one normalized incremental chunk from a [TextProvider].
type StreamChunk struct {
	Kind         StreamChunkKind
	Delta        string
	CallID       string
	ToolName     string
	ToolCall     *ToolCall
	Citation     *Citation
	ReplayBlock  *ReplayBlock
	Usage        *Usage
	FinishReason FinishReason
	ResponseID   string
	Model        string
}

// TextProvider is the minimal adapter interface implemented by built-in and
// custom AI text providers.
type TextProvider interface {
	// Name returns the provider identifier, such as "anthropic" or "openai".
	Name() string
	// DefaultModel resolves a tier (Cheapest, Balanced, Smartest, or default)
	// to a concrete model ID.
	DefaultModel(model Model) string
	// GenerateText executes a single non-streaming model step.
	GenerateText(ctx context.Context, req TextRequest) (TextStep, error)
	// StreamText executes a single streaming model step.
	StreamText(ctx context.Context, req TextRequest) iter.Seq2[StreamChunk, error]
}

// DriverFactory constructs a [TextProvider] from arbitrary configuration when
// registered via Options.AIDrivers or Registrar.AIDriver.
type DriverFactory func(cfg map[string]any) (TextProvider, error)

// ProviderTarget specifies which provider(s) a prompt or agent should run
// against: a registered name, a runtime BYOK provider, a custom implementation,
// or an ordered failover chain.
type ProviderTarget struct {
	kind     targetKind
	name     string
	model    Model
	apiKey   string
	baseURL  string
	headers  map[string]string
	options  map[string]any
	custom   TextProvider
	failover []ProviderTarget
}

type targetKind uint8

const (
	targetDefault targetKind = iota
	targetNamed
	targetAnthropic
	targetOpenAI
	targetGemini
	targetLaravelCloud
	targetXAI
	targetOllama
	targetOpenAICompatible
	targetDriver
	targetCustom
	targetFailover
)

// Provider selects a registered provider by name (such as "anthropic",
// "openai", "gemini", "laravel-cloud", "xai", or "ollama").
func Provider(name string) ProviderTarget {
	return ProviderTarget{kind: targetNamed, name: name}
}

// Anthropic creates a runtime bring-your-own-key Anthropic provider target.
func Anthropic(apiKey string) ProviderTarget {
	return ProviderTarget{kind: targetAnthropic, name: "anthropic", apiKey: apiKey}
}

// OpenAI creates a runtime bring-your-own-key OpenAI provider target.
func OpenAI(apiKey string) ProviderTarget {
	return ProviderTarget{kind: targetOpenAI, name: "openai", apiKey: apiKey}
}

// Gemini creates a runtime bring-your-own-key Google Gemini provider target.
func Gemini(apiKey string) ProviderTarget {
	return ProviderTarget{kind: targetGemini, name: "gemini", apiKey: apiKey}
}

// LaravelCloud creates a runtime bring-your-own-key Laravel Cloud Model Gateway
// provider target.
func LaravelCloud(apiKey string) ProviderTarget {
	return ProviderTarget{kind: targetLaravelCloud, name: "laravel-cloud", apiKey: apiKey}
}

// XAI creates a runtime bring-your-own-key xAI provider target.
func XAI(apiKey string) ProviderTarget {
	return ProviderTarget{kind: targetXAI, name: "xai", apiKey: apiKey}
}

// Ollama creates a runtime Ollama provider target pointing at baseURL (default
// "http://127.0.0.1:11434/v1").
func Ollama(baseURL string) ProviderTarget {
	if baseURL == "" {
		baseURL = "http://127.0.0.1:11434/v1"
	}
	return ProviderTarget{kind: targetOllama, name: "ollama", baseURL: baseURL}
}

// OpenAICompatible creates a runtime OpenAI Chat Completions-compatible
// provider target (for vLLM, Groq, OpenRouter, Together, or self-hosted models).
func OpenAICompatible(baseURL, apiKey string) ProviderTarget {
	return ProviderTarget{
		kind:    targetOpenAICompatible,
		name:    "openai-compatible",
		baseURL: baseURL,
		apiKey:  apiKey,
	}
}

// Driver selects a registered custom driver factory by name with runtime config.
func Driver(driverName string, cfg map[string]any) ProviderTarget {
	return ProviderTarget{
		kind:    targetDriver,
		name:    driverName,
		options: maps.Clone(cfg),
	}
}

// Custom wraps any [TextProvider] implementation directly as a target.
func Custom(provider TextProvider) ProviderTarget {
	name := ""
	if provider != nil {
		name = provider.Name()
	}
	return ProviderTarget{kind: targetCustom, name: name, custom: provider}
}

// Failover creates an ordered failover chain of provider targets.
func Failover(targets ...ProviderTarget) ProviderTarget {
	return ProviderTarget{kind: targetFailover, failover: append([]ProviderTarget(nil), targets...)}
}

// WithModel binds a specific model tier or ID to this provider target.
func (t ProviderTarget) WithModel(model Model) ProviderTarget {
	t.model = model
	return t
}

// BaseURL overrides the base HTTP endpoint for a runtime BYOK provider target.
func (t ProviderTarget) BaseURL(url string) ProviderTarget {
	t.baseURL = url
	return t
}

// Header attaches a custom HTTP header to requests made through this target.
func (t ProviderTarget) Header(key, value string) ProviderTarget {
	t.headers = maps.Clone(t.headers)
	if t.headers == nil {
		t.headers = map[string]string{}
	}
	t.headers[key] = value
	return t
}

// Option attaches a driver-specific option to this target.
func (t ProviderTarget) Option(key string, value any) ProviderTarget {
	t.options = maps.Clone(t.options)
	if t.options == nil {
		t.options = map[string]any{}
	}
	t.options[key] = value
	return t
}

// IsZero reports whether t uses the application's default provider.
func (t ProviderTarget) IsZero() bool { return t.kind == targetDefault }

type resolvedCandidate struct {
	provider TextProvider
	model    Model
	headers  map[string]string
}

// FakeHook is implemented by aitest to intercept model calls during tests
// without creating an import cycle between ai and aitest.
type FakeHook interface {
	GenerateText(ctx context.Context, agentName string, providerName string, req TextRequest) (TextStep, bool, error)
	StreamText(ctx context.Context, agentName string, providerName string, req TextRequest) (iter.Seq2[StreamChunk, error], bool)
}

// Registry holds configured AI providers, custom drivers, HTTP client, and
// application configuration for one Laravel application.
type Registry struct {
	mu          sync.RWMutex
	cfg         config.AI
	basePath    string
	httpClient  *http.Client
	defaultName string
	providers   map[string]TextProvider
	drivers     map[string]DriverFactory
	fakeHook    fake.Slot[FakeHook]
}

// NewRegistry creates an AI [Registry] wired from cfg and basePath.
func NewRegistry(cfg config.AI, basePath string) *Registry {
	r := &Registry{
		cfg:         cfg,
		basePath:    basePath,
		httpClient:  &http.Client{Timeout: 0},
		defaultName: cfg.Default,
		providers:   map[string]TextProvider{},
		drivers:     map[string]DriverFactory{},
	}
	if r.defaultName == "" {
		r.defaultName = "anthropic"
	}

	r.providers["anthropic"] = newAnthropicProvider("anthropic", cfg.Anthropic, r.httpClient)
	r.providers["openai"] = newOpenAIProvider("openai", cfg.OpenAI, r.httpClient)
	r.providers["gemini"] = newGeminiProvider("gemini", cfg.Gemini, r.httpClient)
	r.providers["laravel-cloud"] = newLaravelCloudProvider("laravel-cloud", cfg.LaravelCloud, r.httpClient)
	r.providers["xai"] = newXAIProvider("xai", cfg.XAI, r.httpClient)
	r.providers["ollama"] = newOpenAICompatibleProvider("ollama", cfg.Ollama, r.httpClient)

	return r
}

// RegisterProvider adds or replaces a named [TextProvider].
func (r *Registry) RegisterProvider(name string, provider TextProvider) {
	if name == "" || provider == nil {
		return
	}
	r.mu.Lock()
	r.providers[name] = provider
	r.mu.Unlock()
}

// RegisterDriver registers a named [DriverFactory] for runtime [Driver] targets.
func (r *Registry) RegisterDriver(name string, factory DriverFactory) {
	if name == "" || factory == nil {
		return
	}
	r.mu.Lock()
	r.drivers[name] = factory
	r.mu.Unlock()
}

// Fake installs a test fake hook once per application (used by aitest).
// Returns false if a fake is already installed.
func (r *Registry) Fake(hook FakeHook) bool {
	return r.fakeHook.Set(hook)
}

// FakeHook returns the active test fake hook, if any.
func (r *Registry) FakeHook() FakeHook {
	h, _ := r.fakeHook.Get()
	return h
}

// SetDefault changes the default provider name.
func (r *Registry) SetDefault(name string) {
	r.mu.Lock()
	r.defaultName = name
	r.mu.Unlock()
}

// Default returns the default provider name.
func (r *Registry) Default() string {
	r.mu.RLock()
	name := r.defaultName
	r.mu.RUnlock()
	return name
}

// Config returns the AI configuration snapshot.
func (r *Registry) Config() config.AI {
	r.mu.RLock()
	cfg := r.cfg
	r.mu.RUnlock()
	return cfg
}

// Provider returns a registered provider by name.
func (r *Registry) Provider(name string) (TextProvider, bool) {
	r.mu.RLock()
	p, ok := r.providers[name]
	r.mu.RUnlock()
	return p, ok
}

// From returns the [*Registry] attached to ctx. It panics if ctx does not carry
// an application scope.
func From(ctx context.Context) *Registry {
	app := scope.Get[interface{ AI() *Registry }](ctx, "ai.From")
	return app.AI()
}

func (r *Registry) resolveTargets(target ProviderTarget, fallbackModel Model) ([]resolvedCandidate, error) {
	if target.IsZero() {
		name := r.Default()
		target = Provider(name)
	}

	var out []resolvedCandidate
	if err := r.expandTarget(target, fallbackModel, &out, 0); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("ai: no providers configured")
	}

	return out, nil
}

func (r *Registry) expandTarget(target ProviderTarget, fallbackModel Model, out *[]resolvedCandidate, depth int) error {
	if depth > 8 {
		return fmt.Errorf("ai: failover target nesting exceeds limit")
	}
	model := target.model
	if model.IsZero() {
		model = fallbackModel
	}

	switch target.kind {
	case targetDefault:
		return r.expandTarget(Provider(r.Default()), model, out, depth+1)
	case targetFailover:
		if len(target.failover) == 0 {
			return fmt.Errorf("ai: Failover requires at least one provider target")
		}
		for _, child := range target.failover {
			if err := r.expandTarget(child, model, out, depth+1); err != nil {
				return err
			}
		}
		return nil
	case targetNamed:
		r.mu.RLock()
		p, ok := r.providers[target.name]
		r.mu.RUnlock()
		if !ok {
			return fmt.Errorf("ai: unknown provider %q", target.name)
		}
		*out = append(*out, resolvedCandidate{provider: p, model: model, headers: maps.Clone(target.headers)})
		return nil
	case targetCustom:
		if target.custom == nil {
			return fmt.Errorf("ai: Custom provider is nil")
		}
		*out = append(*out, resolvedCandidate{provider: target.custom, model: model, headers: maps.Clone(target.headers)})
		return nil
	case targetAnthropic:
		cfg := r.cfg.Anthropic
		cfg.APIKey = target.apiKey
		if target.baseURL != "" {
			cfg.BaseURL = target.baseURL
		}
		*out = append(*out, resolvedCandidate{
			provider: newAnthropicProvider("anthropic", cfg, r.httpClient),
			model:    model,
			headers:  maps.Clone(target.headers),
		})
		return nil
	case targetOpenAI:
		cfg := r.cfg.OpenAI
		cfg.APIKey = target.apiKey
		if target.baseURL != "" {
			cfg.BaseURL = target.baseURL
		}
		*out = append(*out, resolvedCandidate{
			provider: newOpenAIProvider("openai", cfg, r.httpClient),
			model:    model,
			headers:  maps.Clone(target.headers),
		})
		return nil
	case targetGemini:
		cfg := r.cfg.Gemini
		cfg.APIKey = target.apiKey
		if target.baseURL != "" {
			cfg.BaseURL = target.baseURL
		}
		*out = append(*out, resolvedCandidate{
			provider: newGeminiProvider("gemini", cfg, r.httpClient),
			model:    model,
			headers:  maps.Clone(target.headers),
		})
		return nil
	case targetLaravelCloud:
		cfg := r.cfg.LaravelCloud
		cfg.APIKey = target.apiKey
		if target.baseURL != "" {
			cfg.BaseURL = target.baseURL
		}
		*out = append(*out, resolvedCandidate{
			provider: newLaravelCloudProvider("laravel-cloud", cfg, r.httpClient),
			model:    model,
			headers:  maps.Clone(target.headers),
		})
		return nil
	case targetXAI:
		cfg := r.cfg.XAI
		cfg.APIKey = target.apiKey
		if target.baseURL != "" {
			cfg.BaseURL = target.baseURL
		}
		*out = append(*out, resolvedCandidate{
			provider: newXAIProvider("xai", cfg, r.httpClient),
			model:    model,
			headers:  maps.Clone(target.headers),
		})
		return nil
	case targetOllama:
		cfg := r.cfg.Ollama
		if target.baseURL != "" {
			cfg.BaseURL = target.baseURL
		}
		*out = append(*out, resolvedCandidate{
			provider: newOpenAICompatibleProvider("ollama", cfg, r.httpClient),
			model:    model,
			headers:  maps.Clone(target.headers),
		})
		return nil
	case targetOpenAICompatible:
		cfg := config.AIOpenAICompatible{
			APIKey:       target.apiKey,
			BaseURL:      target.baseURL,
			DefaultModel: model.id,
		}
		if name, ok := target.options["name"].(string); ok && name != "" {
			target.name = name
		}
		*out = append(*out, resolvedCandidate{
			provider: newOpenAICompatibleProvider(target.name, cfg, r.httpClient),
			model:    model,
			headers:  maps.Clone(target.headers),
		})
		return nil
	case targetDriver:
		r.mu.RLock()
		factory, ok := r.drivers[target.name]
		r.mu.RUnlock()
		if !ok {
			return fmt.Errorf("ai: unknown provider driver %q", target.name)
		}
		p, err := factory(maps.Clone(target.options))
		if err != nil {
			return fmt.Errorf("ai: driver %q failed: %w", target.name, err)
		}
		*out = append(*out, resolvedCandidate{provider: p, model: model, headers: maps.Clone(target.headers)})
		return nil
	default:
		return fmt.Errorf("ai: unsupported provider target")
	}
}

func resolveModelString(p TextProvider, model Model) string {
	if model.tier == modelTierNamed && model.id != "" {
		return model.id
	}
	return p.DefaultModel(model)
}

func trimTrailingSlash(u string) string {
	return strings.TrimRight(strings.TrimSpace(u), "/")
}
