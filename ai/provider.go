package ai

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"fmt"
	"iter"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

func (req TextRequest) applyOptions(body map[string]any, providers ...string) {
	for key, value := range req.ProviderOptions {
		switch key {
		case "anthropic", "openai", "gemini", "xai", "ollama", "openai-compatible", "laravel-cloud":
			continue
		}
		if !slices.Contains(providers, key) {
			body[key] = value
		}
	}

	for _, name := range providers {
		if options, ok := req.ProviderOptions[name].(map[string]any); ok {
			maps.Copy(body, options)
		}
	}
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

	// position is how far down its failover list the current run has moved.
	// Copies share it, and a target set for a single step has none.
	position *atomic.Int64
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
// [TranscriptionProvider], or [TextProvider]) as a runtime target.
func CustomService(name string, provider any) ProviderTarget {
	if tp, ok := provider.(TextProvider); ok && name == "" {
		name = tp.Name()
	}
	return ProviderTarget{kind: targetCustomService, name: name, customService: provider}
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

type providerOptions map[string]map[string]any

func (opts providerOptions) with(provider, key string, value any) providerOptions {
	updated := make(providerOptions, len(opts)+1)
	maps.Copy(updated, opts)
	updated[provider] = make(map[string]any, len(opts[provider])+1)
	maps.Copy(updated[provider], opts[provider])
	updated[provider][key] = value
	return updated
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
}

// NewRegistry creates an AI [Registry] wired from cfg and basePath.
func NewRegistry(cfg config.AI, basePath string) *Registry {
	r := &Registry{
		cfg:         cfg,
		basePath:    basePath,
		httpClient:  &http.Client{},
		defaultName: cmp.Or(cfg.Default, "laravel-cloud"),
		providers:   map[string]TextProvider{},
		services:    map[string]any{},
		drivers:     map[string]DriverFactory{},
	}

	r.RegisterProvider("anthropic", newAnthropicProvider("anthropic", cfg.Anthropic, r.httpClient))
	r.RegisterProvider("openai", newOpenAIProvider("openai", cfg.OpenAI, r.httpClient))
	r.RegisterProvider("gemini", newGeminiProvider("gemini", cfg.Gemini, r.httpClient))
	r.RegisterProvider("laravel-cloud", newLaravelCloudProvider("laravel-cloud", cfg.LaravelCloud, r.httpClient))
	r.RegisterProvider("xai", newXAIProvider("xai", cfg.XAI, r.httpClient))
	r.RegisterProvider("ollama", newOpenAICompatibleProvider("ollama", cfg.Ollama, r.httpClient))
	r.RegisterService("eleven", newElevenLabsProvider("eleven", cfg.ElevenLabs, r.httpClient))
	r.RegisterService("typesafe", newTypeSafeProvider("typesafe", cfg.TypeSafe, r.httpClient))

	return r
}

// RegisterProvider adds or replaces a named [TextProvider] (and registers any
// other AI capability interfaces it implements).
func (r *Registry) RegisterProvider(name string, provider TextProvider) {
	r.RegisterService(name, provider)
}

// RegisterService adds or replaces a named AI capability provider (such as an
// [EmbeddingProvider], [ClassificationProvider], [ImageProvider],
// [AudioProvider], or [TranscriptionProvider]).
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

type serviceCandidate[P any] struct {
	provider P
	model    Model
	headers  map[string]string
	options  map[string]any
}

func (r *Registry) resolveTargets(target ProviderTarget, fallbackModel Model) ([]serviceCandidate[TextProvider], error) {
	if target.IsZero() {
		target = Provider(r.Default())
	}

	var out []serviceCandidate[TextProvider]
	if err := r.expandTarget(target, fallbackModel, &out, 0); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("ai: no providers configured")
	}

	return out, nil
}

func (r *Registry) expandTarget(target ProviderTarget, fallbackModel Model, out *[]serviceCandidate[TextProvider], depth int) error {
	if depth > 8 {
		return fmt.Errorf("ai: failover target nesting exceeds limit")
	}
	if target.model.IsZero() {
		target.model = fallbackModel
	}

	var provider TextProvider
	switch target.kind {
	case targetDefault:
		return r.expandTarget(Provider(r.Default()), target.model, out, depth+1)
	case targetFailover:
		if len(target.failover) == 0 {
			return fmt.Errorf("ai: Failover requires at least one provider target")
		}
		for _, child := range target.failover {
			if err := r.expandTarget(child, target.model, out, depth+1); err != nil {
				return err
			}
		}
		return nil
	case targetNamed:
		var ok bool
		provider, ok = r.Provider(target.name)
		if !ok {
			return fmt.Errorf("ai: unknown provider %q", target.name)
		}
	case targetCustom:
		if target.custom == nil {
			return fmt.Errorf("ai: Custom provider is nil")
		}
		provider = target.custom
	default:
		var err error
		provider, _, err = r.runtimeTextProvider(target)
		if err != nil {
			return err
		}
	}

	var options map[string]any
	if target.kind != targetDriver {
		options = maps.Clone(target.options)
	}
	if target.kind == targetOpenAICompatible {
		delete(options, "name")
		delete(options, "embedding_model")
		delete(options, "embedding_dimensions")
	}

	*out = append(*out, serviceCandidate[TextProvider]{
		provider: provider,
		model:    target.model,
		headers:  maps.Clone(target.headers),
		options:  options,
	})
	return nil
}

func resolveModelString(p TextProvider, model Model) string {
	if model.tier == modelTierNamed && model.id != "" {
		return model.id
	}
	return p.DefaultModel(model)
}

func (m Model) selectTier(cheapest, balanced, smartest string) string {
	switch m.tier {
	case modelTierCheapest:
		return cheapest
	case modelTierSmartest:
		return smartest
	default:
		return balanced
	}
}

func (r *Registry) instantiateServiceTarget(target ProviderTarget) (any, string, error) {
	switch target.kind {
	case targetNamed:
		svc, ok := r.Service(target.name)
		if !ok {
			return nil, target.name, fmt.Errorf("ai: unknown provider %q", target.name)
		}
		return svc, target.name, nil
	case targetCustom, targetCustomService:
		if target.customService != nil {
			return target.customService, target.name, nil
		}
		return nil, target.name, fmt.Errorf("ai: custom provider is nil")
	case targetElevenLabs:
		cfg := r.cfg.ElevenLabs
		cfg.APIKey = target.apiKey
		cfg.BaseURL = cmp.Or(target.baseURL, cfg.BaseURL)
		return newElevenLabsProvider(target.name, cfg, r.httpClient), target.name, nil
	case targetTypeSafe:
		cfg := r.cfg.TypeSafe
		cfg.APIKey = target.apiKey
		cfg.BaseURL = cmp.Or(target.baseURL, cfg.BaseURL)
		return newTypeSafeProvider(target.name, cfg, r.httpClient), target.name, nil
	default:
		return r.runtimeTextProvider(target)
	}
}

func (r *Registry) runtimeTextProvider(target ProviderTarget) (TextProvider, string, error) {
	switch target.kind {
	case targetAnthropic:
		cfg := r.cfg.Anthropic
		cfg.APIKey = target.apiKey
		cfg.BaseURL = cmp.Or(target.baseURL, cfg.BaseURL)
		return newAnthropicProvider(target.name, cfg, r.httpClient), target.name, nil
	case targetOpenAI:
		cfg := r.cfg.OpenAI
		cfg.APIKey = target.apiKey
		cfg.BaseURL = cmp.Or(target.baseURL, cfg.BaseURL)
		return newOpenAIProvider(target.name, cfg, r.httpClient), target.name, nil
	case targetGemini:
		cfg := r.cfg.Gemini
		cfg.APIKey = target.apiKey
		cfg.BaseURL = cmp.Or(target.baseURL, cfg.BaseURL)
		return newGeminiProvider(target.name, cfg, r.httpClient), target.name, nil
	case targetLaravelCloud:
		cfg := r.cfg.LaravelCloud
		cfg.APIKey = target.apiKey
		cfg.BaseURL = cmp.Or(target.baseURL, cfg.BaseURL)
		return newLaravelCloudProvider(target.name, cfg, r.httpClient), target.name, nil
	case targetXAI:
		cfg := r.cfg.XAI
		cfg.APIKey = target.apiKey
		cfg.BaseURL = cmp.Or(target.baseURL, cfg.BaseURL)
		return newXAIProvider(target.name, cfg, r.httpClient), target.name, nil
	case targetOllama:
		cfg := r.cfg.Ollama
		cfg.BaseURL = cmp.Or(target.baseURL, cfg.BaseURL)
		return newOpenAICompatibleProvider(target.name, cfg, r.httpClient), target.name, nil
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
	def := cmp.Or(r.cfg.EmbeddingsProvider, "laravel-cloud")
	var out []serviceCandidate[EmbeddingProvider]
	if err := expandServiceTargets[EmbeddingProvider](r, target, def, "embeddings", false, &out, 0); err != nil {
		return nil, nil, err
	}
	return out[0].provider, out[0].headers, nil
}

func (r *Registry) resolveClassificationProviders(target ProviderTarget) ([]serviceCandidate[ClassificationProvider], error) {
	return resolveServices[ClassificationProvider](r, target, cmp.Or(r.cfg.ClassificationProvider, "laravel-cloud"), "classification")
}

func (r *Registry) resolveImageProviders(target ProviderTarget) ([]serviceCandidate[ImageProvider], error) {
	return resolveServices[ImageProvider](r, target, cmp.Or(r.cfg.ImagesProvider, "gemini"), "image generation")
}

func (r *Registry) resolveAudioProviders(target ProviderTarget) ([]serviceCandidate[AudioProvider], error) {
	return resolveServices[AudioProvider](r, target, cmp.Or(r.cfg.AudioProvider, "openai"), "audio generation")
}

func (r *Registry) resolveTranscriptionProviders(target ProviderTarget) ([]serviceCandidate[TranscriptionProvider], error) {
	return resolveServices[TranscriptionProvider](r, target, cmp.Or(r.cfg.TranscriptionProvider, "openai"), "transcription")
}

func resolveServices[P any](r *Registry, target ProviderTarget, defaultProvider, capability string) ([]serviceCandidate[P], error) {
	var out []serviceCandidate[P]
	if err := expandServiceTargets(r, target, defaultProvider, capability, true, &out, 0); err != nil {
		return nil, err
	}
	return out, nil
}

func trimTrailingSlash(u string) string {
	return strings.TrimRight(strings.TrimSpace(u), "/")
}
