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
	Model                string
	Instructions         string
	Messages             []Message
	Tools                []ToolSpec
	ToolChoice           ToolChoice
	OutputSchema         *Schema
	Temperature          *float64
	TopP                 *float64
	MaxOutputTokens      *int
	StopSequences        []string
	Seed                 *int64
	Reasoning            ReasoningEffort
	CacheInstructions    bool
	CacheToolDefinitions bool
	ProviderOptions      map[string]any
	Headers              map[string]string
	Timeout              time.Duration
}

// TextStep is the normalized output of a single model turn.
type TextStep struct {
	Text         string
	Reasoning    string
	ToolCalls    []ToolCall
	ReplayBlocks []ReplayBlock
	Citations    []Citation
	Usage        Usage
	RawUsage     jsontext.Value
	FinishReason FinishReason
	ResponseID   string
	Model        string
	Provider     string
	Raw          jsontext.Value
}

// dropCutOffToolCalls drops the tool calls of a reply that hit the output token
// limit, since their arguments may be incomplete.
func (s *TextStep) dropCutOffToolCalls() {
	if s.FinishReason != FinishLength || len(s.ToolCalls) == 0 {
		return
	}
	s.ToolCalls = nil
	// Replay blocks can carry the dropped calls into the next request, where
	// providers reject calls without results.
	s.ReplayBlocks = nil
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
	RawUsage     jsontext.Value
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
	// StreamText executes a single streaming model step. A sequence that ends
	// without a [ChunkFinish] or an error fails the step as cut off.
	StreamText(ctx context.Context, req TextRequest) iter.Seq2[StreamChunk, error]
}

// DriverFactory constructs a [TextProvider] from arbitrary configuration when
// registered via Options.AIDrivers or Registrar.AIDriver.
type DriverFactory func(cfg map[string]any) (TextProvider, error)

// ProviderTarget specifies which provider(s) a prompt or agent should run
// against: a registered name, a runtime BYOK provider, a custom implementation,
// or an ordered failover chain.
type ProviderTarget struct {
	kind          targetKind
	name          string
	model         Model
	apiKey        string
	baseURL       string
	headers       map[string]string
	options       map[string]any
	custom        TextProvider
	customService any
	failover      []ProviderTarget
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
	targetElevenLabs
	targetTypeSafe
	targetCohere
	targetVoyageAI
	targetJina
	targetOllama
	targetOpenAICompatible
	targetDriver
	targetCustom
	targetCustomService
	targetFailover
)

// Provider selects a registered provider by name (such as "anthropic",
// "openai", "gemini", "laravel-cloud", "xai", or "ollama"). An empty name
// returns the zero [ProviderTarget], which uses the configured default provider.
func Provider(name string) ProviderTarget {
	if name == "" {
		return ProviderTarget{}
	}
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

// ElevenLabs creates a runtime bring-your-own-key ElevenLabs provider target.
func ElevenLabs(apiKey string) ProviderTarget {
	return ProviderTarget{kind: targetElevenLabs, name: "eleven", apiKey: apiKey}
}

// TypeSafe creates a runtime bring-your-own-key TypeSafe Jev classification
// provider target.
func TypeSafe(apiKey string) ProviderTarget {
	return ProviderTarget{kind: targetTypeSafe, name: "typesafe", apiKey: apiKey}
}

// Cohere creates a runtime bring-your-own-key Cohere reranking provider target.
func Cohere(apiKey string) ProviderTarget {
	return ProviderTarget{kind: targetCohere, name: "cohere", apiKey: apiKey}
}

// VoyageAI creates a runtime bring-your-own-key Voyage AI reranking provider target.
func VoyageAI(apiKey string) ProviderTarget {
	return ProviderTarget{kind: targetVoyageAI, name: "voyageai", apiKey: apiKey}
}

// Jina creates a runtime bring-your-own-key Jina reranking provider target.
func Jina(apiKey string) ProviderTarget {
	return ProviderTarget{kind: targetJina, name: "jina", apiKey: apiKey}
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
	return ProviderTarget{kind: targetCustom, name: name, custom: provider, customService: provider}
}

// CustomService wraps any custom AI capability provider ([EmbeddingProvider],
// [ClassificationProvider], [ImageProvider], [AudioProvider],
// [TranscriptionProvider], [RerankingProvider], or [TextProvider]) as a runtime
// target.
func CustomService(name string, provider any) ProviderTarget {
	t := ProviderTarget{kind: targetCustomService, name: name, customService: provider}
	if tp, ok := provider.(TextProvider); ok {
		t.custom = tp
		if t.name == "" {
			t.name = tp.Name()
		}
	}
	return t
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
	mu                 sync.RWMutex
	cfg                config.AI
	basePath           string
	httpClient         *http.Client
	defaultName        string
	providers          map[string]TextProvider
	services           map[string]any
	drivers            map[string]DriverFactory
	fakeHook           fake.Slot[FakeHook]
	embeddingFake      fake.Slot[EmbeddingFakeHook]
	classificationFake fake.Slot[ClassificationFakeHook]
	imageFake          fake.Slot[ImageFakeHook]
	audioFake          fake.Slot[AudioFakeHook]
	transcriptionFake  fake.Slot[TranscriptionFakeHook]
	rerankingFake      fake.Slot[RerankingFakeHook]
}

// NewRegistry creates an AI [Registry] wired from cfg and basePath.
func NewRegistry(cfg config.AI, basePath string) *Registry {
	r := &Registry{
		cfg:         cfg,
		basePath:    basePath,
		httpClient:  &http.Client{Timeout: 0},
		defaultName: cfg.Default,
		providers:   map[string]TextProvider{},
		services:    map[string]any{},
		drivers:     map[string]DriverFactory{},
	}
	if r.defaultName == "" {
		r.defaultName = "laravel-cloud"
	}

	anth := newAnthropicProvider("anthropic", cfg.Anthropic, r.httpClient)
	oai := newOpenAIProvider("openai", cfg.OpenAI, r.httpClient)
	gem := newGeminiProvider("gemini", cfg.Gemini, r.httpClient)
	lc := newLaravelCloudProvider("laravel-cloud", cfg.LaravelCloud, r.httpClient)
	xai := newXAIProvider("xai", cfg.XAI, r.httpClient)
	ollama := newOpenAICompatibleProvider("ollama", cfg.Ollama, r.httpClient)
	eleven := newElevenLabsProvider("eleven", cfg.ElevenLabs, r.httpClient)
	ts := newTypeSafeProvider("typesafe", cfg.TypeSafe, r.httpClient)

	r.providers["anthropic"] = anth
	r.providers["openai"] = oai
	r.providers["gemini"] = gem
	r.providers["laravel-cloud"] = lc
	r.providers["xai"] = xai
	r.providers["ollama"] = ollama

	r.services["anthropic"] = anth
	r.services["openai"] = oai
	r.services["gemini"] = gem
	r.services["laravel-cloud"] = lc
	r.services["xai"] = xai
	r.services["ollama"] = ollama
	r.services["eleven"] = eleven
	r.services["typesafe"] = ts
	r.services["cohere"] = newCohereProvider("cohere", cfg.Cohere, r.httpClient)
	r.services["voyageai"] = newVoyageAIProvider("voyageai", cfg.VoyageAI, r.httpClient)
	r.services["jina"] = newJinaProvider("jina", cfg.Jina, r.httpClient)

	return r
}

// RegisterProvider adds or replaces a named [TextProvider] (and registers any
// other AI capability interfaces it implements).
func (r *Registry) RegisterProvider(name string, provider TextProvider) {
	if name == "" || provider == nil {
		return
	}
	r.mu.Lock()
	r.providers[name] = provider
	r.services[name] = provider
	r.mu.Unlock()
}

// RegisterService adds or replaces a named AI capability provider (such as an
// [EmbeddingProvider], [ClassificationProvider], [ImageProvider],
// [AudioProvider], [TranscriptionProvider], or [RerankingProvider]).
func (r *Registry) RegisterService(name string, provider any) {
	if name == "" || provider == nil {
		return
	}
	r.mu.Lock()
	r.services[name] = provider
	if tp, ok := provider.(TextProvider); ok {
		r.providers[name] = tp
	}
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

// FakeEmbeddings installs an embedding test fake hook once per application.
func (r *Registry) FakeEmbeddings(hook EmbeddingFakeHook) bool { return r.embeddingFake.Set(hook) }

// EmbeddingFakeHook returns the active embedding fake hook, if any.
func (r *Registry) EmbeddingFakeHook() EmbeddingFakeHook {
	h, _ := r.embeddingFake.Get()
	return h
}

// FakeClassification installs a classification test fake hook once per application.
func (r *Registry) FakeClassification(hook ClassificationFakeHook) bool {
	return r.classificationFake.Set(hook)
}

// ClassificationFakeHook returns the active classification fake hook, if any.
func (r *Registry) ClassificationFakeHook() ClassificationFakeHook {
	h, _ := r.classificationFake.Get()
	return h
}

// FakeImages installs an image test fake hook once per application.
func (r *Registry) FakeImages(hook ImageFakeHook) bool { return r.imageFake.Set(hook) }

// ImageFakeHook returns the active image fake hook, if any.
func (r *Registry) ImageFakeHook() ImageFakeHook {
	h, _ := r.imageFake.Get()
	return h
}

// FakeAudio installs an audio test fake hook once per application.
func (r *Registry) FakeAudio(hook AudioFakeHook) bool { return r.audioFake.Set(hook) }

// AudioFakeHook returns the active audio fake hook, if any.
func (r *Registry) AudioFakeHook() AudioFakeHook {
	h, _ := r.audioFake.Get()
	return h
}

// FakeTranscriptions installs a transcription test fake hook once per application.
func (r *Registry) FakeTranscriptions(hook TranscriptionFakeHook) bool {
	return r.transcriptionFake.Set(hook)
}

// TranscriptionFakeHook returns the active transcription fake hook, if any.
func (r *Registry) TranscriptionFakeHook() TranscriptionFakeHook {
	h, _ := r.transcriptionFake.Get()
	return h
}

// FakeReranking installs a reranking test fake hook once per application.
func (r *Registry) FakeReranking(hook RerankingFakeHook) bool { return r.rerankingFake.Set(hook) }

// RerankingFakeHook returns the active reranking fake hook, if any.
func (r *Registry) RerankingFakeHook() RerankingFakeHook {
	h, _ := r.rerankingFake.Get()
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

// Service returns a registered provider of any kind by name, including those
// that don't generate text. Assert it to an interface such as [ImageProvider]
// or [TranscriptionProvider] to find out whether the provider supports that
// kind of AI.
func (r *Registry) Service(name string) (any, bool) {
	r.mu.RLock()
	svc, ok := r.services[name]
	r.mu.RUnlock()
	return svc, ok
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

type serviceCandidate[P any] struct {
	provider P
	model    Model
	headers  map[string]string
}

func (r *Registry) instantiateServiceTarget(target ProviderTarget) (any, string, error) {
	switch target.kind {
	case targetNamed:
		r.mu.RLock()
		svc, ok := r.services[target.name]
		r.mu.RUnlock()
		if !ok {
			return nil, target.name, fmt.Errorf("ai: unknown provider %q", target.name)
		}
		return svc, target.name, nil
	case targetCustom, targetCustomService:
		if target.customService != nil {
			return target.customService, target.name, nil
		}
		if target.custom != nil {
			return target.custom, target.name, nil
		}
		return nil, target.name, fmt.Errorf("ai: custom provider is nil")
	case targetAnthropic:
		cfg := r.cfg.Anthropic
		cfg.APIKey = target.apiKey
		if target.baseURL != "" {
			cfg.BaseURL = target.baseURL
		}
		return newAnthropicProvider("anthropic", cfg, r.httpClient), "anthropic", nil
	case targetOpenAI:
		cfg := r.cfg.OpenAI
		cfg.APIKey = target.apiKey
		if target.baseURL != "" {
			cfg.BaseURL = target.baseURL
		}
		return newOpenAIProvider("openai", cfg, r.httpClient), "openai", nil
	case targetGemini:
		cfg := r.cfg.Gemini
		cfg.APIKey = target.apiKey
		if target.baseURL != "" {
			cfg.BaseURL = target.baseURL
		}
		return newGeminiProvider("gemini", cfg, r.httpClient), "gemini", nil
	case targetLaravelCloud:
		cfg := r.cfg.LaravelCloud
		cfg.APIKey = target.apiKey
		if target.baseURL != "" {
			cfg.BaseURL = target.baseURL
		}
		return newLaravelCloudProvider("laravel-cloud", cfg, r.httpClient), "laravel-cloud", nil
	case targetXAI:
		cfg := r.cfg.XAI
		cfg.APIKey = target.apiKey
		if target.baseURL != "" {
			cfg.BaseURL = target.baseURL
		}
		return newXAIProvider("xai", cfg, r.httpClient), "xai", nil
	case targetElevenLabs:
		cfg := r.cfg.ElevenLabs
		cfg.APIKey = target.apiKey
		if target.baseURL != "" {
			cfg.BaseURL = target.baseURL
		}
		return newElevenLabsProvider("eleven", cfg, r.httpClient), "eleven", nil
	case targetTypeSafe:
		cfg := r.cfg.TypeSafe
		cfg.APIKey = target.apiKey
		if target.baseURL != "" {
			cfg.BaseURL = target.baseURL
		}
		return newTypeSafeProvider("typesafe", cfg, r.httpClient), "typesafe", nil
	case targetCohere:
		cfg := r.cfg.Cohere
		cfg.APIKey = target.apiKey
		if target.baseURL != "" {
			cfg.BaseURL = target.baseURL
		}
		return newCohereProvider("cohere", cfg, r.httpClient), "cohere", nil
	case targetVoyageAI:
		cfg := r.cfg.VoyageAI
		cfg.APIKey = target.apiKey
		if target.baseURL != "" {
			cfg.BaseURL = target.baseURL
		}
		return newVoyageAIProvider("voyageai", cfg, r.httpClient), "voyageai", nil
	case targetJina:
		cfg := r.cfg.Jina
		cfg.APIKey = target.apiKey
		if target.baseURL != "" {
			cfg.BaseURL = target.baseURL
		}
		return newJinaProvider("jina", cfg, r.httpClient), "jina", nil
	case targetOllama:
		cfg := r.cfg.Ollama
		if target.baseURL != "" {
			cfg.BaseURL = target.baseURL
		}
		return newOpenAICompatibleProvider("ollama", cfg, r.httpClient), "ollama", nil
	case targetOpenAICompatible:
		cfg := config.AIOpenAICompatible{
			APIKey:             target.apiKey,
			BaseURL:            target.baseURL,
			DefaultModel:       target.model.id,
			EmbeddingModel:     target.model.id,
			ImageModel:         target.model.id,
			AudioModel:         target.model.id,
			TranscriptionModel: target.model.id,
		}
		name := target.name
		if n, ok := target.options["name"].(string); ok && n != "" {
			name = n
		}
		if m, ok := target.options["embedding_model"].(string); ok && m != "" {
			cfg.EmbeddingModel = m
		}
		if d, ok := target.options["embedding_dimensions"].(int); ok && d > 0 {
			cfg.EmbeddingDimensions = d
		}
		return newOpenAICompatibleProvider(name, cfg, r.httpClient), name, nil
	case targetDriver:
		r.mu.RLock()
		factory, ok := r.drivers[target.name]
		r.mu.RUnlock()
		if !ok {
			return nil, target.name, fmt.Errorf("ai: unknown provider driver %q", target.name)
		}
		p, err := factory(maps.Clone(target.options))
		if err != nil {
			return nil, target.name, fmt.Errorf("ai: driver %q failed: %w", target.name, err)
		}
		return p, target.name, nil
	default:
		return nil, "", fmt.Errorf("ai: unsupported provider target")
	}
}

func expandServiceTargets[P any](
	r *Registry,
	target ProviderTarget,
	defaultProvider string,
	capability string,
	allowFailover bool,
	out *[]serviceCandidate[P],
	depth int,
) error {
	if depth > 8 {
		return fmt.Errorf("ai: failover target nesting exceeds limit")
	}
	if target.IsZero() {
		target = Provider(defaultProvider)
	}
	if target.kind == targetFailover {
		if !allowFailover {
			return fmt.Errorf("ai: %s does not support failover chains; select a single provider", capability)
		}
		if len(target.failover) == 0 {
			return fmt.Errorf("ai: Failover requires at least one provider target")
		}
		for _, child := range target.failover {
			if err := expandServiceTargets[P](r, child, defaultProvider, capability, allowFailover, out, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	svc, name, err := r.instantiateServiceTarget(target)
	if err != nil {
		return err
	}
	typed, ok := svc.(P)
	if !ok {
		return fmt.Errorf("ai: provider %q does not support %s", name, capability)
	}
	*out = append(*out, serviceCandidate[P]{
		provider: typed,
		model:    target.model,
		headers:  maps.Clone(target.headers),
	})
	return nil
}

func (r *Registry) resolveEmbeddingProvider(target ProviderTarget) (EmbeddingProvider, map[string]string, error) {
	def := r.cfg.EmbeddingsProvider
	if def == "" {
		def = "laravel-cloud"
	}
	var out []serviceCandidate[EmbeddingProvider]
	if err := expandServiceTargets[EmbeddingProvider](r, target, def, "embeddings", false, &out, 0); err != nil {
		return nil, nil, err
	}
	return out[0].provider, out[0].headers, nil
}

func (r *Registry) resolveClassificationProviders(target ProviderTarget) ([]serviceCandidate[ClassificationProvider], error) {
	def := r.cfg.ClassificationProvider
	if def == "" {
		def = "laravel-cloud"
	}
	var out []serviceCandidate[ClassificationProvider]
	if err := expandServiceTargets[ClassificationProvider](r, target, def, "classification", true, &out, 0); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Registry) resolveImageProviders(target ProviderTarget) ([]serviceCandidate[ImageProvider], error) {
	def := r.cfg.ImagesProvider
	if def == "" {
		def = "gemini"
	}
	var out []serviceCandidate[ImageProvider]
	if err := expandServiceTargets[ImageProvider](r, target, def, "image generation", true, &out, 0); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Registry) resolveAudioProviders(target ProviderTarget) ([]serviceCandidate[AudioProvider], error) {
	def := r.cfg.AudioProvider
	if def == "" {
		def = "openai"
	}
	var out []serviceCandidate[AudioProvider]
	if err := expandServiceTargets[AudioProvider](r, target, def, "audio generation", true, &out, 0); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Registry) resolveTranscriptionProviders(target ProviderTarget) ([]serviceCandidate[TranscriptionProvider], error) {
	def := r.cfg.TranscriptionProvider
	if def == "" {
		def = "openai"
	}
	var out []serviceCandidate[TranscriptionProvider]
	if err := expandServiceTargets[TranscriptionProvider](r, target, def, "transcription", true, &out, 0); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Registry) resolveRerankingProviders(target ProviderTarget) ([]serviceCandidate[RerankingProvider], error) {
	def := r.cfg.RerankingProvider
	if def == "" {
		def = "cohere"
	}
	var out []serviceCandidate[RerankingProvider]
	if err := expandServiceTargets[RerankingProvider](r, target, def, "reranking", true, &out, 0); err != nil {
		return nil, err
	}
	return out, nil
}

func trimTrailingSlash(u string) string {
	return strings.TrimRight(strings.TrimSpace(u), "/")
}
