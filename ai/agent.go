package ai

import (
	"context"
	"maps"
	"slices"
	"time"

	"go.laravel.com/queue"
	"go.laravel.com/web"
)

const defaultMaxSteps = 10

// promptSettings is the part of a [runConfig] that is plain data, which a
// [QueuedPrompt] stores.
type promptSettings struct {
	Prompt                  string
	Attachments             []Attachment
	Instructions            string
	Messages                []Message
	Model                   Model
	ToolChoice              ToolChoice
	ToolConcurrency         int
	MaxSteps                int
	MaxStepsExplicit        bool
	RepairUnknownTools      bool
	CacheInstructions       bool
	CacheToolDefinitions    bool
	Temperature             *float64
	TopP                    *float64
	MaxOutputTokens         *int
	StopSequences           []string
	Seed                    *int64
	Reasoning               ReasoningEffort
	ProviderOptions         map[string]any
	Headers                 map[string]string
	Meta                    map[string]any
	MaxConversationMessages int

	// Conversation and approval resumption state.
	ConversationID    ConversationID
	ConversationTitle string
	Owner             *Owner
	Remember          bool
	ResumeDecisions   *Decisions
	ApprovalToken     *ApprovalToken
	ResumeFromConv    bool
}

type runConfig struct {
	promptSettings

	agentName      string
	provider       ProviderTarget
	tools          []Tool
	stopWhen       []StopCondition
	prepareSteps   []PrepareStepFn
	onStart        []StartHookFn
	onStepStart    []StepStartHookFn
	onStepFinish   []StepHookFn
	onToolStart    []ToolStartHookFn
	onToolFinish   []ToolFinishHookFn
	repairToolCall ToolCallRepairFn
	middlewares    []Middleware
	steering       *Steering
	steeringFn     SteeringFn
	timeout        time.Duration
	queueOptions   queue.Options
}

func (c runConfig) clone() runConfig {
	out := c
	out.Messages = cloneMessages(c.Messages)
	out.Attachments = slices.Clone(c.Attachments)
	out.tools = slices.Clone(c.tools)
	out.stopWhen = slices.Clone(c.stopWhen)
	out.prepareSteps = slices.Clone(c.prepareSteps)
	out.onStart = slices.Clone(c.onStart)
	out.onStepStart = slices.Clone(c.onStepStart)
	out.onStepFinish = slices.Clone(c.onStepFinish)
	out.onToolStart = slices.Clone(c.onToolStart)
	out.onToolFinish = slices.Clone(c.onToolFinish)
	out.middlewares = slices.Clone(c.middlewares)
	out.StopSequences = slices.Clone(c.StopSequences)
	out.ProviderOptions = maps.Clone(c.ProviderOptions)
	out.Headers = maps.Clone(c.Headers)
	out.Meta = maps.Clone(c.Meta)
	if c.Owner != nil {
		o := *c.Owner
		out.Owner = &o
	}
	if c.ResumeDecisions != nil {
		d := c.ResumeDecisions.clone()
		out.ResumeDecisions = &d
	}
	if c.ApprovalToken != nil {
		tok := *c.ApprovalToken
		out.ApprovalToken = &tok
	}
	return out
}

// Definition is an immutable, reusable AI agent blueprint that produces text
// (when T is string) or typed structured output T.
type Definition[T any] struct {
	cfg    runConfig
	schema *Schema
}

// Agent creates a named reusable text agent [Definition].
func Agent(name string) Definition[string] {
	return Definition[string]{
		cfg: runConfig{
			promptSettings: promptSettings{MaxSteps: defaultMaxSteps, ToolConcurrency: 1},
			agentName:      name,
		},
	}
}

// AgentOf creates a named reusable structured-output agent [Definition] that
// validates and decodes the model's final answer into T.
func AgentOf[T any](name string) Definition[T] {
	s := MustSchemaOf[T]()
	return Definition[T]{
		cfg: runConfig{
			promptSettings: promptSettings{MaxSteps: defaultMaxSteps, ToolConcurrency: 1},
			agentName:      name,
		},
		schema: &s,
	}
}

// WithOutput converts an existing [Definition] into a structured-output
// [Definition] of type T while preserving its instructions, tools, middleware,
// provider, and other settings.
func WithOutput[T any, Prev any](d Definition[Prev]) Definition[T] {
	s := MustSchemaOf[T]()
	return Definition[T]{
		cfg:    d.cfg.clone(),
		schema: &s,
	}
}

// Output returns a copy of d configured to validate and decode the model's
// final response into U while preserving tools, instructions, middleware, and
// other settings.
func (d Definition[T]) Output[U any]() Definition[U] {
	return WithOutput[U](d)
}

// Name returns the agent's name.
func (d Definition[T]) Name() string { return d.cfg.agentName }

// Instructions sets the system instructions sent to the model on every step.
func (d Definition[T]) Instructions(text string) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.Instructions = text
	return out
}

// Provider selects the provider target (named, BYOK, custom, or failover).
func (d Definition[T]) Provider(target ProviderTarget) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.provider = target
	return out
}

// Model selects a model tier (Cheapest, Balanced, Smartest) or explicit ID.
func (d Definition[T]) Model(model Model) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.Model = model
	return out
}

// Failover configures an ordered list of fallback provider targets.
func (d Definition[T]) Failover(targets ...ProviderTarget) Definition[T] {
	return d.Provider(Failover(targets...))
}

// Tools registers one or more tools available to this agent.
func (d Definition[T]) Tools(tools ...Tool) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.tools = append(out.cfg.tools, tools...)
	return out
}

// ToolChoice sets the default tool choice policy for each step.
func (d Definition[T]) ToolChoice(choice ToolChoice) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.ToolChoice = choice
	return out
}

// ToolConcurrency sets how many local tool calls may run in parallel within a
// single step (defaults to 1 for sequential execution).
func (d Definition[T]) ToolConcurrency(n int) Definition[T] {
	if n < 1 {
		n = 1
	}
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.ToolConcurrency = n
	return out
}

// MaxSteps limits the maximum number of model steps in one turn (default 10).
func (d Definition[T]) MaxSteps(n int) Definition[T] {
	if n < 1 {
		n = 1
	}
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.MaxSteps = n
	out.cfg.MaxStepsExplicit = true
	return out
}

// StopWhen adds one or more [StopCondition] checks evaluated after each step.
func (d Definition[T]) StopWhen(conds ...StopCondition) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.stopWhen = append(out.cfg.stopWhen, conds...)
	return out
}

// PrepareStep registers a hook called before each model step to adjust model,
// instructions, messages, tools, or parameters.
func (d Definition[T]) PrepareStep(fn PrepareStepFn) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	if fn != nil {
		out.cfg.prepareSteps = append(out.cfg.prepareSteps, fn)
	}
	return out
}

// OnStart registers a hook called once when a turn starts.
func (d Definition[T]) OnStart(fn StartHookFn) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	if fn != nil {
		out.cfg.onStart = append(out.cfg.onStart, fn)
	}
	return out
}

// OnStepStart registers a hook called right before each model call.
func (d Definition[T]) OnStepStart(fn StepStartHookFn) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	if fn != nil {
		out.cfg.onStepStart = append(out.cfg.onStepStart, fn)
	}
	return out
}

// OnStepFinish registers a hook called after each completed step.
func (d Definition[T]) OnStepFinish(fn StepHookFn) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	if fn != nil {
		out.cfg.onStepFinish = append(out.cfg.onStepFinish, fn)
	}
	return out
}

// OnToolStart registers a hook called right before each local tool executes.
func (d Definition[T]) OnToolStart(fn ToolStartHookFn) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	if fn != nil {
		out.cfg.onToolStart = append(out.cfg.onToolStart, fn)
	}
	return out
}

// OnToolFinish registers a hook called right after each local tool finishes.
func (d Definition[T]) OnToolFinish(fn ToolFinishHookFn) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	if fn != nil {
		out.cfg.onToolFinish = append(out.cfg.onToolFinish, fn)
	}
	return out
}

// RepairToolCall registers a hook invoked when the model emits an unknown tool
// name or invalid JSON arguments.
func (d Definition[T]) RepairToolCall(fn ToolCallRepairFn) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.repairToolCall = fn
	return out
}

// RepairUnknownTools controls whether unknown tool calls are fed back to the
// model with the list of available tools instead of failing immediately with
// [*NoSuchToolError]. When enabled, the default step budget increases by 1.
func (d Definition[T]) RepairUnknownTools(enabled bool) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.RepairUnknownTools = enabled
	return out
}

// CacheInstructions marks system instructions for provider-side prompt caching
// (ephemeral cache_control breakpoints on Anthropic and Laravel Cloud Claude
// models).
func (d Definition[T]) CacheInstructions(enabled bool) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.CacheInstructions = enabled
	return out
}

// CacheToolDefinitions marks tool definitions for provider-side prompt caching
// where supported.
func (d Definition[T]) CacheToolDefinitions(enabled bool) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.CacheToolDefinitions = enabled
	return out
}

// MaxConversationMessages limits how many prior messages are loaded when
// resuming a stored conversation (defaults to [DefaultMaxConversationMessages]).
func (d Definition[T]) MaxConversationMessages(limit int) Definition[T] {
	if limit < 1 {
		limit = 1
	}
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.MaxConversationMessages = limit
	return out
}

// Use attaches step and/or tool [Middleware] layers to this agent.
func (d Definition[T]) Use(mws ...Middleware) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.middlewares = append(out.cfg.middlewares, mws...)
	return out
}

// Temperature sets sampling temperature.
func (d Definition[T]) Temperature(v float64) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.Temperature = &v
	return out
}

// TopP sets nucleus sampling probability mass.
func (d Definition[T]) TopP(v float64) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.TopP = &v
	return out
}

// MaxOutputTokens sets the per-step maximum output token limit.
func (d Definition[T]) MaxOutputTokens(n int) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.MaxOutputTokens = &n
	return out
}

// StopSequences sets custom stop strings.
func (d Definition[T]) StopSequences(seqs ...string) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.StopSequences = append(out.cfg.StopSequences, seqs...)
	return out
}

// Seed sets a deterministic sampling seed on providers that support it.
func (d Definition[T]) Seed(seed int64) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.Seed = &seed
	return out
}

// Reasoning sets the extended thinking / reasoning effort level.
func (d Definition[T]) Reasoning(effort ReasoningEffort) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.Reasoning = effort
	return out
}

// Option attaches a provider-specific request option.
func (d Definition[T]) Option(key string, value any) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	if out.cfg.ProviderOptions == nil {
		out.cfg.ProviderOptions = map[string]any{}
	}
	out.cfg.ProviderOptions[key] = value
	return out
}

// Header attaches a custom HTTP header sent to the provider.
func (d Definition[T]) Header(key, value string) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	if out.cfg.Headers == nil {
		out.cfg.Headers = map[string]string{}
	}
	out.cfg.Headers[key] = value
	return out
}

// Timeout sets a per-step HTTP timeout.
func (d Definition[T]) Timeout(dur time.Duration) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.timeout = dur
	return out
}

// Schema overrides the structured output JSON Schema for this agent.
func (d Definition[T]) Schema(s Schema) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: &s}
	return out
}

// Prompt creates a [Pending] turn for this agent with user prompt text.
func (d Definition[T]) Prompt(text string) Pending[T] {
	cfg := d.cfg.clone()
	cfg.Prompt = text
	return Pending[T]{cfg: cfg, schema: d.schema}
}

// Messages starts a [Pending] turn with explicit message history.
func (d Definition[T]) Messages(messages ...Message) Pending[T] {
	cfg := d.cfg.clone()
	cfg.Messages = append(cfg.Messages, messages...)
	return Pending[T]{cfg: cfg, schema: d.schema}
}

// Resume resumes a paused conversational turn by [ConversationID] with human
// approval [Decisions].
func (d Definition[T]) Resume(id ConversationID, decisions Decisions, owner ...Owner) Pending[T] {
	cfg := d.cfg.clone()
	cfg.ConversationID = id
	cfg.Remember = true
	cfg.ResumeFromConv = true
	dec := decisions.clone()
	cfg.ResumeDecisions = &dec
	if len(owner) > 0 && owner[0].UserID != "" {
		o := owner[0]
		cfg.Owner = &o
	}
	return Pending[T]{cfg: cfg, schema: d.schema}
}

// ContinueWith resumes a stateless or workflow-paused turn from an
// [ApprovalToken] and human approval [Decisions].
func (d Definition[T]) ContinueWith(token ApprovalToken, decisions Decisions) Pending[T] {
	cfg := d.cfg.clone()
	tok := token
	cfg.ApprovalToken = &tok
	dec := decisions.clone()
	cfg.ResumeDecisions = &dec
	return Pending[T]{cfg: cfg, schema: d.schema}
}

// Pending is an immutable builder for a single AI prompt or agent turn.
type Pending[T any] struct {
	cfg    runConfig
	schema *Schema
}

// Prompt starts an ad-hoc text prompt without defining a reusable agent.
func Prompt(text string) Pending[string] {
	return Pending[string]{
		cfg: runConfig{
			promptSettings: promptSettings{Prompt: text, MaxSteps: defaultMaxSteps, ToolConcurrency: 1},
			agentName:      "prompt",
		},
	}
}

// Structured starts an ad-hoc prompt whose final response is validated and
// decoded into T.
func Structured[T any](text string) Pending[T] {
	s := MustSchemaOf[T]()
	return Pending[T]{
		cfg: runConfig{
			promptSettings: promptSettings{Prompt: text, MaxSteps: defaultMaxSteps, ToolConcurrency: 1},
			agentName:      "prompt",
		},
		schema: &s,
	}
}

// Output converts an existing [Pending] prompt into a structured-output
// [Pending] of type T, preserving all tools, attachments, middleware, and
// settings already configured on p.
func Output[T any, Prev any](p Pending[Prev]) Pending[T] {
	s := MustSchemaOf[T]()
	return Pending[T]{
		cfg:    p.cfg.clone(),
		schema: &s,
	}
}

// Output returns a copy of p configured to validate and decode the model's
// final response into U while preserving tools, attachments, middleware, and
// other settings.
func (p Pending[T]) Output[U any]() Pending[U] {
	return Output[U](p)
}

// Instructions sets system instructions for this turn.
func (p Pending[T]) Instructions(text string) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.Instructions = text
	return out
}

// Messages appends explicit conversation messages ahead of the prompt.
func (p Pending[T]) Messages(messages ...Message) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.Messages = append(out.cfg.Messages, messages...)
	return out
}

// Attach appends one or more file, storage, URL, byte, or upload [Attachment]s
// to the user prompt.
func (p Pending[T]) Attach(attachments ...Attachment) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.Attachments = append(out.cfg.Attachments, attachments...)
	return out
}

// Provider selects the provider target for this turn.
func (p Pending[T]) Provider(target ProviderTarget) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.provider = target
	return out
}

// Model selects a model tier or explicit model ID for this turn.
func (p Pending[T]) Model(model Model) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.Model = model
	return out
}

// Failover sets an ordered provider failover list for this turn.
func (p Pending[T]) Failover(targets ...ProviderTarget) Pending[T] {
	return p.Provider(Failover(targets...))
}

// Tools appends one or more tools for this turn.
func (p Pending[T]) Tools(tools ...Tool) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.tools = append(out.cfg.tools, tools...)
	return out
}

// ToolChoice sets the tool choice policy for this turn.
func (p Pending[T]) ToolChoice(choice ToolChoice) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.ToolChoice = choice
	return out
}

// ToolConcurrency sets parallel local tool execution concurrency.
func (p Pending[T]) ToolConcurrency(n int) Pending[T] {
	if n < 1 {
		n = 1
	}
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.ToolConcurrency = n
	return out
}

// MaxSteps sets the maximum number of model turns allowed.
func (p Pending[T]) MaxSteps(n int) Pending[T] {
	if n < 1 {
		n = 1
	}
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.MaxSteps = n
	out.cfg.MaxStepsExplicit = true
	return out
}

// StopWhen appends stop conditions checked after every step.
func (p Pending[T]) StopWhen(conds ...StopCondition) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.stopWhen = append(out.cfg.stopWhen, conds...)
	return out
}

// PrepareStep appends a per-step preparation hook.
func (p Pending[T]) PrepareStep(fn PrepareStepFn) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	if fn != nil {
		out.cfg.prepareSteps = append(out.cfg.prepareSteps, fn)
	}
	return out
}

// OnStart appends a hook run once when this turn starts.
func (p Pending[T]) OnStart(fn StartHookFn) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	if fn != nil {
		out.cfg.onStart = append(out.cfg.onStart, fn)
	}
	return out
}

// OnStepStart appends a hook run right before each model call.
func (p Pending[T]) OnStepStart(fn StepStartHookFn) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	if fn != nil {
		out.cfg.onStepStart = append(out.cfg.onStepStart, fn)
	}
	return out
}

// OnStepFinish appends a per-step completion hook.
func (p Pending[T]) OnStepFinish(fn StepHookFn) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	if fn != nil {
		out.cfg.onStepFinish = append(out.cfg.onStepFinish, fn)
	}
	return out
}

// OnToolStart appends a hook run right before each local tool executes.
func (p Pending[T]) OnToolStart(fn ToolStartHookFn) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	if fn != nil {
		out.cfg.onToolStart = append(out.cfg.onToolStart, fn)
	}
	return out
}

// OnToolFinish appends a hook run right after each local tool finishes.
func (p Pending[T]) OnToolFinish(fn ToolFinishHookFn) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	if fn != nil {
		out.cfg.onToolFinish = append(out.cfg.onToolFinish, fn)
	}
	return out
}

// RepairToolCall sets the tool call repair callback.
func (p Pending[T]) RepairToolCall(fn ToolCallRepairFn) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.repairToolCall = fn
	return out
}

// RepairUnknownTools controls whether unknown tool calls are fed back to the
// model for self-repair instead of failing immediately with [*NoSuchToolError].
func (p Pending[T]) RepairUnknownTools(enabled bool) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.RepairUnknownTools = enabled
	return out
}

// CacheInstructions marks system instructions for provider-side prompt caching.
func (p Pending[T]) CacheInstructions(enabled bool) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.CacheInstructions = enabled
	return out
}

// CacheToolDefinitions marks tool definitions for provider-side prompt caching.
func (p Pending[T]) CacheToolDefinitions(enabled bool) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.CacheToolDefinitions = enabled
	return out
}

// MaxConversationMessages limits how many prior messages are loaded when
// resuming a stored conversation (defaults to [DefaultMaxConversationMessages]).
func (p Pending[T]) MaxConversationMessages(limit int) Pending[T] {
	if limit < 1 {
		limit = 1
	}
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.MaxConversationMessages = limit
	return out
}

// Use appends middleware layers for this turn.
func (p Pending[T]) Use(mws ...Middleware) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.middlewares = append(out.cfg.middlewares, mws...)
	return out
}

// Steering attaches a thread-safe [Steering] queue checked before each step.
func (p Pending[T]) Steering(s *Steering) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.steering = s
	return out
}

// SteeringFunc attaches a callback invoked before each step to inject messages.
func (p Pending[T]) SteeringFunc(fn SteeringFn) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.steeringFn = fn
	return out
}

// Temperature sets sampling temperature.
func (p Pending[T]) Temperature(v float64) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.Temperature = &v
	return out
}

// TopP sets nucleus sampling probability mass.
func (p Pending[T]) TopP(v float64) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.TopP = &v
	return out
}

// MaxOutputTokens sets the per-step maximum output token limit.
func (p Pending[T]) MaxOutputTokens(n int) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.MaxOutputTokens = &n
	return out
}

// StopSequences sets custom stop sequences.
func (p Pending[T]) StopSequences(seqs ...string) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.StopSequences = append(out.cfg.StopSequences, seqs...)
	return out
}

// Seed sets a deterministic sampling seed.
func (p Pending[T]) Seed(seed int64) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.Seed = &seed
	return out
}

// Reasoning sets the extended thinking / reasoning effort level.
func (p Pending[T]) Reasoning(effort ReasoningEffort) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.Reasoning = effort
	return out
}

// Option attaches a provider-specific request option.
func (p Pending[T]) Option(key string, value any) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	if out.cfg.ProviderOptions == nil {
		out.cfg.ProviderOptions = map[string]any{}
	}
	out.cfg.ProviderOptions[key] = value
	return out
}

// Header attaches a custom HTTP header.
func (p Pending[T]) Header(key, value string) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	if out.cfg.Headers == nil {
		out.cfg.Headers = map[string]string{}
	}
	out.cfg.Headers[key] = value
	return out
}

// Timeout sets a per-step HTTP timeout.
func (p Pending[T]) Timeout(dur time.Duration) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.timeout = dur
	return out
}

// Meta attaches application metadata persisted on stored conversation messages.
func (p Pending[T]) Meta(key string, value any) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	if out.cfg.Meta == nil {
		out.cfg.Meta = map[string]any{}
	}
	out.cfg.Meta[key] = value
	return out
}

// ForUser starts a new database-backed conversation owned by owner.
func (p Pending[T]) ForUser(owner Owner) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	o := owner
	out.cfg.Owner = &o
	out.cfg.Remember = true
	return out
}

// Remember persists this turn in a new database-backed conversation (without a
// specific user owner unless ForUser is also called).
func (p Pending[T]) Remember() Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.Remember = true
	return out
}

// ConversationTitle sets the title stored when creating a new conversation.
func (p Pending[T]) ConversationTitle(title string) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.ConversationTitle = title
	return out
}

// Continue appends this turn to an existing stored conversation. When owner is
// provided, ownership is enforced and mismatches return HTTP 404.
func (p Pending[T]) Continue(id ConversationID, owner ...Owner) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	out.cfg.ConversationID = id
	out.cfg.Remember = true
	if len(owner) > 0 && owner[0].UserID != "" {
		o := owner[0]
		out.cfg.Owner = &o
	}
	return out
}

// Conversation starts a new stored conversation for owner when id is empty, or
// continues the existing conversation id with ownership enforcement when id is
// non-empty.
func (p Pending[T]) Conversation(id ConversationID, owner Owner) Pending[T] {
	if id == "" {
		return p.ForUser(owner)
	}
	return p.Continue(id, owner)
}

// Approvals supplies human approval [Decisions] to resume a paused turn using
// an [ApprovalToken].
func (p Pending[T]) Approvals(token ApprovalToken, decisions Decisions) Pending[T] {
	out := Pending[T]{cfg: p.cfg.clone(), schema: p.schema}
	tok := token
	dec := decisions.clone()
	out.cfg.ApprovalToken = &tok
	out.cfg.ResumeDecisions = &dec
	return out
}

// Run executes the prompt or agent turn synchronously and returns the typed
// [*Response].
func (p Pending[T]) Run(ctx context.Context) (*Response[T], error) {
	return executeRun[T](ctx, p.cfg, p.schema, nil)
}

// Stream returns a lazy [*Stream] that begins executing only when consumed via
// [Stream.Events], [Stream.Finish], [Stream.Response], [Stream.Vercel],
// [Stream.AGUI], or [Stream.Broadcast].
func (p Pending[T]) Stream(ctx context.Context) *Stream[T] {
	return newStream[T](ctx, p.cfg, p.schema)
}

// Response holds the final typed output and full execution metadata of an AI
// turn.
type Response[T any] struct {
	Output           T                 `json:"output"`
	Text             string            `json:"text"`
	Reasoning        string            `json:"reasoning,omitzero"`
	Usage            Usage             `json:"usage"`
	Steps            []Step            `json:"-"`
	ToolCalls        []ToolCall        `json:"tool_calls,omitzero"`
	ToolResults      []ToolResult      `json:"tool_results,omitzero"`
	Citations        []Citation        `json:"citations,omitzero"`
	Messages         []Message         `json:"-"`
	FinishReason     FinishReason      `json:"finish_reason"`
	StoppedBy        StoppedBy         `json:"stopped_by"`
	Provider         string            `json:"provider"`
	Model            string            `json:"model"`
	ResponseID       string            `json:"response_id,omitzero"`
	ConversationID   ConversationID    `json:"conversation_id,omitzero"`
	PendingApprovals []PendingApproval `json:"pending_approvals,omitzero"`
	ApprovalToken    ApprovalToken     `json:"approval_token,omitzero"`
}

// AwaitingApproval reports whether the turn paused awaiting human tool
// approval.
func (r *Response[T]) AwaitingApproval() bool {
	return r != nil && r.StoppedBy == StoppedAwaitingApproval && len(r.PendingApprovals) > 0
}

// Response converts the AI result into a JSON [*web.Response] ready to return
// directly from an HTTP handler.
func (r *Response[T]) Response() *web.Response {
	if r == nil {
		return web.JSON(map[string]any{})
	}
	if r.AwaitingApproval() {
		payload := map[string]any{
			"status":            "awaiting_approval",
			"pending_approvals": r.PendingApprovals,
		}
		if r.ConversationID != "" {
			payload["conversation_id"] = r.ConversationID
		} else if !r.ApprovalToken.IsZero() {
			payload["approval_token"] = r.ApprovalToken.Data
		}
		return web.JSON(payload)
	}
	payload := map[string]any{
		"output":        r.Output,
		"text":          r.Text,
		"usage":         r.Usage,
		"finish_reason": r.FinishReason,
		"stopped_by":    r.StoppedBy,
		"provider":      r.Provider,
		"model":         r.Model,
	}
	if r.ConversationID != "" {
		payload["conversation_id"] = r.ConversationID
	}
	if len(r.Citations) > 0 {
		payload["citations"] = r.Citations
	}
	if len(r.ToolCalls) > 0 {
		payload["tool_calls"] = r.ToolCalls
	}
	if len(r.ToolResults) > 0 {
		payload["tool_results"] = r.ToolResults
	}
	return web.JSON(payload)
}
