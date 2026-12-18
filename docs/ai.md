# AI SDK

- [Introduction](#introduction)
- [Configuration](#configuration)
    - [Laravel Cloud](#laravel-cloud)
    - [Anthropic](#anthropic)
    - [OpenAI](#openai)
    - [Gemini](#gemini)
    - [xAI](#xai)
    - [Ollama](#ollama)
    - [Default models](#default-models)
    - [Providers and failover](#providers-and-failover)
    - [Runtime providers and user keys](#runtime-providers-and-user-keys)
    - [Custom providers](#custom-providers)
- [Prompts](#prompts)
    - [Prompt options](#prompt-options)
    - [Attachments](#attachments)
- [Agents](#agents)
    - [Defining agents](#defining-agents)
    - [Invoking agents](#invoking-agents)
        - [Inspecting the response](#inspecting-the-response)
        - [Token usage and steps](#token-usage-and-steps)
        - [Returning responses from handlers](#returning-responses-from-handlers)
- [Streaming](#streaming)
    - [HTTP streams](#http-streams)
    - [Consuming streams in Go](#consuming-streams-in-go)
    - [Broadcasting streams](#broadcasting-streams)
- [Storing conversations](#storing-conversations)
    - [Pruning old conversations](#pruning-old-conversations)
    - [Attaching metadata](#attaching-metadata)
    - [Database tables](#database-tables)
- [Structured output](#structured-output)
    - [Ad-hoc structured output](#ad-hoc-structured-output)
    - [Enums and field descriptions](#enums-and-field-descriptions)
    - [Validating model output](#validating-model-output)
- [Tools](#tools)
    - [Defining tools](#defining-tools)
        - [Accessing services and the database](#accessing-services-and-the-database)
        - [Tool context](#tool-context)
    - [Concurrency and errors](#concurrency-and-errors)
    - [Sub-agents](#sub-agents)
    - [Dynamic and provider tools](#dynamic-and-provider-tools)
        - [Dynamic tools](#dynamic-tools)
        - [Provider tools](#provider-tools)
    - [Tool choice and repair](#tool-choice-and-repair)
- [Controlling the step loop](#controlling-the-step-loop)
    - [Preparing steps and stop conditions](#preparing-steps-and-stop-conditions)
    - [Pruning messages](#pruning-messages)
    - [Step middleware](#step-middleware)
    - [Steering active runs](#steering-active-runs)
- [Tool approvals](#tool-approvals)
    - [Requiring approval](#requiring-approval)
    - [Inspecting and resuming approvals](#inspecting-and-resuming-approvals)
    - [Complete approval flow](#complete-approval-flow)
    - [Combining approvals with workflows](#combining-approvals-with-workflows)
- [Events and tracing](#events-and-tracing)
- [Testing](#testing)
    - [Testing agents](#testing-agents)
        - [Scripting multi-step tool runs](#scripting-multi-step-tool-runs)
        - [Faking specific agents and providers](#faking-specific-agents-and-providers)

<a name="introduction"></a>
## Introduction

The Laravel AI SDK gives your application one Go API for text generation, streaming, structured output, tool calling, human-in-the-loop tool approvals, and persisted conversations across Anthropic, OpenAI, Google Gemini, xAI, Laravel Cloud, Ollama, and custom OpenAI-compatible endpoints.

For a quick one-off request, call `ai.Prompt` with a prompt string and run it against the request context:

```go
// handlers/support.go
package handlers

import (
	"go.laravel.com/ai"
	"go.laravel.com/web"
)

type SummarizeInput struct {
	Body string `json:"body" validate:"required"`
}

func Summarize(r *web.Request) *web.Response {
	in, err := r.Validate[SummarizeInput]()
	if err != nil {
		return web.Fail(err)
	}

	res, err := ai.Prompt("Summarize this ticket in one sentence: " + in.Body).
		Instructions("You are a concise support assistant.").
		Model(ai.Cheapest).
		Run(r)
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(map[string]string{
		"summary": res.Text,
	})
}
```

When an AI feature grows beyond a single prompt, define a reusable agent value with `ai.Agent`, attach tools, require structured output with `.Output[T]()`, stream tokens directly to browsers, or persist multi-turn conversations in your database. Reusable agents and tools typically live in an `agents/` package alongside your `handlers/` and `models/` packages.

<a name="configuration"></a>
## Configuration

Laravel configures the built-in AI providers from environment variables when your application boots. Set `AI_PROVIDER` to choose the default provider (`anthropic`, `openai`, `gemini`, `laravel-cloud`, `xai`, or `ollama`) and supply that provider's API key:

```env
AI_PROVIDER=anthropic
ANTHROPIC_API_KEY=sk-ant-...
```

If `AI_PROVIDER` is unset, Laravel defaults to `anthropic`. Every provider's configuration is also available in Go on `config.AI` inside `config.Config`.

<a name="laravel-cloud"></a>
### Laravel Cloud

[Laravel Cloud](https://laravel.com/cloud) includes a unified Model Gateway that routes requests to Anthropic, OpenAI, Google, and xAI models through one API key and billing account. Set `AI_PROVIDER=laravel-cloud` and provide your gateway key:

```env
AI_PROVIDER=laravel-cloud
LARAVEL_CLOUD_MODEL_GATEWAY_API_KEY=lc-...
```

You may override the gateway origin and tier models with `LARAVEL_CLOUD_MODEL_GATEWAY_URL`, `LARAVEL_CLOUD_MODEL`, `LARAVEL_CLOUD_CHEAPEST_MODEL`, and `LARAVEL_CLOUD_SMARTEST_MODEL`. Claude models (`anthropic/*` and `claude-*`) route to the gateway's Anthropic Messages endpoint, while other models (`openai/*`, `google/*`, `xai/*`) route to its OpenAI Responses endpoint.

> [!NOTE]
> The Laravel Cloud Model Gateway does not fetch remote file URLs. Attach inline bytes, local files, storage paths, or uploads instead of `ai.FromURL`.

<a name="anthropic"></a>
### Anthropic

Set `ANTHROPIC_API_KEY` to call the Anthropic Messages API:

```env
AI_PROVIDER=anthropic
ANTHROPIC_API_KEY=sk-ant-...
```

Optional overrides include `ANTHROPIC_URL` (defaults to `https://api.anthropic.com`), `ANTHROPIC_VERSION` (defaults to `2023-06-01`), `ANTHROPIC_MODEL`, `ANTHROPIC_CHEAPEST_MODEL`, and `ANTHROPIC_SMARTEST_MODEL`.

<a name="openai"></a>
### OpenAI

Set `OPENAI_API_KEY` to call the stateless OpenAI Responses API:

```env
AI_PROVIDER=openai
OPENAI_API_KEY=sk-...
```

Optional overrides include `OPENAI_URL` (defaults to `https://api.openai.com/v1`), `OPENAI_ORGANIZATION`, `OPENAI_PROJECT`, `OPENAI_MODEL`, `OPENAI_CHEAPEST_MODEL`, and `OPENAI_SMARTEST_MODEL`.

<a name="gemini"></a>
### Gemini

Set `GEMINI_API_KEY` to call the Google Gemini Interactions API:

```env
AI_PROVIDER=gemini
GEMINI_API_KEY=...
```

Optional overrides include `GEMINI_URL` (defaults to `https://generativelanguage.googleapis.com`), `GEMINI_MODEL`, `GEMINI_CHEAPEST_MODEL`, and `GEMINI_SMARTEST_MODEL`.

<a name="xai"></a>
### xAI

Set `XAI_API_KEY` to call xAI Grok models through the xAI Responses API:

```env
AI_PROVIDER=xai
XAI_API_KEY=xai-...
```

Optional overrides include `XAI_URL` (defaults to `https://api.x.ai/v1`), `XAI_MODEL`, `XAI_CHEAPEST_MODEL`, and `XAI_SMARTEST_MODEL`.

<a name="ollama"></a>
### Ollama

Point `AI_PROVIDER=ollama` at a local Ollama server to run models on your own machine without an API key:

```env
AI_PROVIDER=ollama
OLLAMA_URL=http://localhost:11434/v1
OLLAMA_MODEL=llama3.2
```

You may also configure `OLLAMA_API_KEY`, `OLLAMA_CHEAPEST_MODEL`, and `OLLAMA_SMARTEST_MODEL`.

<a name="default-models"></a>
### Default models

Rather than hardcoding model identifiers across your codebase, pass one of three portable model tiers to `.Model(...)`: `ai.Cheapest`, `ai.Balanced`, or `ai.Smartest`. When you omit `.Model(...)`, Laravel uses the provider's balanced default.

| Provider | `ai.Cheapest` | `ai.Balanced` (default) | `ai.Smartest` |
| --- | --- | --- | --- |
| `anthropic` | `claude-haiku-5-5` | `claude-sonnet-5-5` | `claude-fable-5-2` |
| `openai` | `gpt-6-luna` | `gpt-6.2-sol` | `gpt-6.3-astra` |
| `gemini` | `gemini-4-hydrogen` | `gemini-4-neon` | `gemini-4-neon` |
| `laravel-cloud` | `anthropic/claude-haiku-5-5` | `anthropic/claude-sonnet-5-5` | `anthropic/claude-fable-5-2` |
| `xai` | `grok-4.20-non-reasoning` | `grok-4.7` | `grok-4.7` |
| `ollama` | `llama3.2` | `llama3.2` | `llama3.2` |

When you need a concrete model identifier instead of a tier, pass `ai.ModelID`:

```go
res, err := ai.Prompt("Draft a changelog entry.").
	Provider(ai.Provider("laravel-cloud")).
	Model(ai.ModelID("openai/gpt-6.2-sol")).
	Run(r)
```

<a name="providers-and-failover"></a>
### Providers and failover

Pass `ai.Provider(name)` to override the default provider for a single prompt or agent. When uptime matters, call `.Failover(...)` with an ordered list of providers:

```go
res, err := ai.Prompt("Summarize the incident timeline.").
	Failover(
		ai.Provider("anthropic").WithModel(ai.Balanced),
		ai.Provider("openai").WithModel(ai.Balanced),
		ai.Provider("gemini").WithModel(ai.Balanced),
	).
	Run(r)
```

Laravel tries each provider in order when an attempt fails with a rate limit (`*ai.RateLimitedError`), overload (`*ai.OverloadedError`), exhausted credits (`*ai.InsufficientCreditsError`), timeout, or `5xx` server error. Client errors (`4xx` validation or bad credentials) fail immediately without trying fallback providers.

> [!NOTE]
> Once any local tool has executed during a multi-step turn, or once a stream has emitted chunks to the client, Laravel stops failing over to a different provider so side effects and partial output stay consistent.

<a name="runtime-providers-and-user-keys"></a>
### Runtime providers and user keys

If your application lets tenants bring their own API keys (BYOK) or routes requests to per-user endpoints, build a provider target at runtime instead of reading from environment variables:

```go
res, err := ai.Prompt("Analyze these quarterly numbers.").
	Provider(ai.OpenAI(tenant.OpenAIKey).WithModel(ai.Smartest)).
	Run(r)
```

Laravel provides runtime constructors for every built-in provider:

```go
ai.Anthropic(apiKey)
ai.OpenAI(apiKey)
ai.Gemini(apiKey)
ai.LaravelCloud(apiKey)
ai.XAI(apiKey)
ai.Ollama("http://gpu.internal:11434/v1")
ai.OpenAICompatible("https://api.groq.com/openai/v1", groqKey)
```

Each runtime target supports `.WithModel(model)`, `.BaseURL(url)`, `.Header(key, value)`, and `.Option(key, value)`, and you can mix runtime targets inside `ai.Failover(...)`.

<a name="custom-providers"></a>
### Custom providers

To integrate a proprietary gateway or a model vendor that is not built in, implement `ai.TextProvider` and register it in `laravel.Options.AIProviders` (or from a package through `Registrar.AIProvider`):

```go
// bootstrap/app.go
laravel.Options{
	AIProviders: map[string]ai.TextProvider{
		"bedrock": bedrock.New(cfg),
	},
}
```

Once registered, select it with `AI_PROVIDER=bedrock` or `ai.Provider("bedrock")`. If your provider needs per-request runtime configuration, register a factory in `Options.AIDrivers` (or `Registrar.AIDriver`) and select it with `ai.Driver("bedrock", map[string]any{"region": tenant.Region})`. For one-off inline providers, wrap any `ai.TextProvider` directly with `ai.Custom(provider)`.

<a name="prompts"></a>
## Prompts

For standalone tasks that do not need a reusable agent definition, build a request with `ai.Prompt` and finish it with `.Run(ctx)` or `.Stream(ctx)`:

```go
res, err := ai.Prompt("Rewrite this paragraph in plain English: " + draft).
	Instructions("Preserve technical accuracy while cutting jargon.").
	Run(r)
```

Every builder method on `ai.Pending[T]` returns a new immutable copy, so you can share a configured base prompt across calls without mutating it.

<a name="prompt-options"></a>
### Prompt options

Tune sampling, budgets, reasoning effort, HTTP headers, timeouts, and provider-specific parameters directly on the prompt or agent:

```go
res, err := ai.Prompt("Design a partitioning strategy for this schema.").
	Instructions("Explain tradeoffs concisely.").
	Model(ai.Smartest).
	Reasoning(ai.ReasoningHigh).
	MaxOutputTokens(2048).
	StopSequences("---").
	Seed(42).
	Timeout(45 * time.Second).
	Header("X-Request-Source", "architecture-review").
	Run(r)
```

You may also set `.Temperature(0.2)` and `.TopP(0.9)` for providers and models that support sampling controls. Models that forbid custom sampling parameters (such as Claude 5.x, GPT-6.x, and reasoning modes) automatically ignore those fields so shared agents and failover chains stay portable. On Gemini, thinking tokens count against `MaxOutputTokens`, so give reasoning prompts enough budget for both thinking and the final answer.

To supply an explicit multi-turn message history without using the database conversation store, call `.Messages(...)` with `ai.SystemMessage`, `ai.UserMessage`, and `ai.AssistantMessage`:

```go
res, err := ai.Prompt("What else should I pack?").
	Messages(
		ai.UserMessage("I am flying to Tokyo in November."),
		ai.AssistantMessage("Pack layers and a compact umbrella."),
	).
	Run(r)
```

<a name="attachments"></a>
### Attachments

Attach images, PDFs, audio clips, or documents to a prompt with `.Attach(...)`. File paths, storage disks, and multipart uploads resolve lazily when the request executes so building a prompt does no disk I/O:

```go
type ReceiptUpload struct {
	Receipt *web.Upload `form:"receipt" validate:"required"`
}

func AnalyzeReceipt(r *web.Request) *web.Response {
	in, err := r.Validate[ReceiptUpload]()
	if err != nil {
		return web.Fail(err)
	}

	res, err := ai.Prompt("List every line item and the total.").
		Attach(ai.FromUpload(in.Receipt)).
		Run(r)
	if err != nil {
		return web.Fail(err)
	}

	return res.Response()
}
```

Laravel includes constructors for every common attachment source:

- `ai.FromUpload(upload)` reads a `*web.Upload` from a multipart form request.
- `ai.FromStorage(path)` reads from the default filesystem disk, and `ai.FromDisk(disk, path)` reads from a named disk.
- `ai.FromPath(path)` reads from a local file path (relative paths resolve against your application's base path).
- `ai.FromBytes(data, mediaType)` wraps raw bytes already in memory.
- `ai.FromURL(url, mediaType)` references a remote URL on providers that accept URLs.

Call `.Name("invoice.pdf")` or `.ContentType("application/pdf")` on any attachment when the filename or MIME type is not clear from the path.

<a name="agents"></a>
## Agents

An agent packages instructions, a model tier, tools, middleware, and an optional structured output type into one reusable Go value that your handlers, jobs, commands, and workflows share.

<a name="defining-agents"></a>
### Defining agents

Create a named agent with `ai.Agent(name)`. Because `ai.Definition[T]` is immutable, you can define agents as package-level values or return them from ordinary Go functions that accept domain inputs:

```go
// agents/support.go
package agents

import "go.laravel.com/ai"

var SupportCoach = ai.Agent("support-coach").
	Instructions("Help support engineers draft accurate, empathetic customer replies.").
	Model(ai.Balanced).
	MaxSteps(6)

func SupportCoachFor(plan string) ai.Definition[string] {
	return SupportCoach.Instructions(
		"Help support engineers reply to a customer on the " + plan + " plan.",
	)
}
```

<a name="invoking-agents"></a>
### Invoking agents

Call `.Prompt(text)` on an agent definition to create a per-turn `ai.Pending[T]`, override any per-request options if needed, and call `.Run(ctx)`:

```go
res, err := agents.SupportCoach.Prompt("Draft a reply explaining our refund window.").
	Run(r)
```

<a name="inspecting-the-response"></a>
#### Inspecting the response

`Run(ctx)` returns a typed `*ai.Response[T]`. For text agents, both `res.Output` and `res.Text` hold the final text response; for structured agents, `res.Output` holds the validated Go struct while `res.Text` holds the raw JSON text.

```go
res.Output           // T (string or your structured output struct)
res.Text             // Final assistant text
res.Reasoning        // Model reasoning summary, if any
res.Citations        // Web citations returned by hosted search tools
res.ToolCalls        // All tool calls requested across the run
res.ToolResults      // All tool results returned across the run
res.Messages         // Full message transcript for the turn
res.FinishReason     // ai.FinishStop, ai.FinishToolCalls, ai.FinishLength, ...
res.StoppedBy        // ai.StoppedNatural, ai.StoppedCondition, ai.StoppedAwaitingApproval, ...
res.Provider         // Provider that served the final step
res.Model            // Concrete model ID that answered
res.ConversationID   // Persisted conversation ID when Remember / ForUser is used
```

<a name="token-usage-and-steps"></a>
#### Token usage and steps

`res.Usage` sums token counts across every step in the turn, and `res.Steps` contains the individual `ai.Step` records with per-step usage, tool calls, finish reason, and duration:

```go
total := res.Usage.TotalTokens()
uncached := res.Usage.UncachedInputTokens()
cached := res.Usage.CacheReadTokens
reasoning := res.Usage.ReasoningTokens
```

Laravel normalizes provider token accounting so `res.Usage.InputTokens` always represents total input tokens (including cached reads and cache writes on Anthropic) and `res.Usage.OutputTokens` includes reasoning tokens consistently across providers.

<a name="returning-responses-from-handlers"></a>
#### Returning responses from handlers

Call `res.Response()` to turn any `*ai.Response[T]` directly into a JSON `*web.Response`. If the turn paused for human tool approval, `res.Response()` automatically returns the `awaiting_approval` payload with `pending_approvals` and `approval_token`:

```go
type AskInput struct {
	Question string `json:"question" validate:"required"`
}

func Ask(r *web.Request) *web.Response {
	in, err := r.Validate[AskInput]()
	if err != nil {
		return web.Fail(err)
	}

	res, err := agents.SupportCoach.Prompt(in.Question).Run(r)
	if err != nil {
		return web.Fail(err)
	}

	return res.Response()
}
```

<a name="streaming"></a>
## Streaming

Long answers feel much faster when users see tokens as the model generates them. Call `.Stream(ctx)` instead of `.Run(ctx)` to get a lazy `*ai.Stream[T]`. No network request starts until you begin reading events or return the stream from a handler.

<a name="http-streams"></a>
### HTTP streams

Return `stream.Response()` from a handler to stream named Laravel server-sent events (`stream_start`, `text_delta`, `reasoning_delta`, `tool_call`, `tool_progress`, `tool_result`, `tool_approval_request`, `step_finish`, `stream_end`):

```go
type ChatInput struct {
	Message string `json:"message" validate:"required"`
}

func Chat(r *web.Request) *web.Response {
	in, err := r.Validate[ChatInput]()
	if err != nil {
		return web.Fail(err)
	}

	return agents.SupportCoach.Prompt(in.Message).
		Stream(r).
		Response()
}
```

If your frontend uses the Vercel AI SDK (`useChat` or `useCompletion`) or an AG-UI client, call `.Vercel()` or `.AGUI()` instead of `.Response()`:

```go
// Vercel AI SDK UI Message Stream Protocol v1 (sets x-vercel-ai-ui-message-stream: v1)
func ChatVercel(r *web.Request) *web.Response {
	in, err := r.Validate[ChatInput]()
	if err != nil {
		return web.Fail(err)
	}

	return agents.SupportCoach.Prompt(in.Message).
		Stream(r).
		Vercel()
}

// AG-UI protocol (RUN_STARTED, TEXT_MESSAGE_*, TOOL_CALL_*, RUN_FINISHED)
func ChatAGUI(r *web.Request) *web.Response {
	in, err := r.Validate[ChatInput]()
	if err != nil {
		return web.Fail(err)
	}

	return agents.SupportCoach.Prompt(in.Message).
		Stream(r).
		AGUI()
}
```

Attach `.OnFinish(...)` to run side effects such as billing once the stream completes, and `.OnAbort(...)` to detect when a client disconnects early. `OnAbort` receives a non-canceled copy of the application context so logging and database writes still succeed:

```go
return agents.SupportCoach.Prompt(in.Message).
	Stream(r).
	OnFinish(func(ctx context.Context, res *ai.Response[string]) error {
		return recordUsage(ctx, res.Usage)
	}).
	OnAbort(func(ctx context.Context) {
		slog.InfoContext(ctx, "client disconnected mid-stream")
	}).
	Response()
```

<a name="consuming-streams-in-go"></a>
### Consuming streams in Go

Inside commands, jobs, or services, range over `stream.Events()` for every event or `stream.Text()` for text deltas only. Breaking out of the loop cancels the provider request and stops any further tool execution:

```go
stream := agents.SupportCoach.Prompt("Explain Go context cancellation.").Stream(ctx)

for delta, err := range stream.Text() {
	if err != nil {
		return err
	}
	fmt.Print(delta)
}
```

To inspect tool calls, progress updates, and the final typed `*ai.Response[T]` together, iterate `stream.Events()`:

```go
for ev, err := range stream.Events() {
	if err != nil {
		return err
	}
	switch ev.Kind {
	case ai.StreamEventTextDelta:
		fmt.Print(ev.Delta)
	case ai.StreamEventToolProgress:
		fmt.Printf("\n[progress %s] %s\n", ev.ToolName, ev.Data)
	case ai.StreamEventFinish:
		fmt.Printf("\nTokens used: %d\n", ev.Response.Usage.TotalTokens())
	}
}
```

If you only need the final response after draining the stream, call `res, err := stream.Finish()`.

<a name="broadcasting-streams"></a>
### Broadcasting streams

When an agent runs inside a background job and pushes live updates to connected browsers over WebSockets, call `stream.Broadcast(ctx, channels...)`. Laravel broadcasts each event as `ai.<event_name>` (such as `ai.text_delta`, `ai.tool_call`, and `ai.stream_end`) and returns the final `*ai.Response[T]`:

```go
ch := broadcast.Private("chats." + chatID)

res, err := agents.SupportCoach.Prompt(message).
	Stream(ctx).
	Broadcast(ctx, ch)
```

To learn more about channels and WebSockets, check out the [Broadcasting](broadcasting.md) guide.

<a name="storing-conversations"></a>
## Storing conversations

Multi-turn chats need history across HTTP requests. Register Laravel's conversation migration and call `.ForUser(...)` on the first turn, then `.Continue(conversationID, owner)` on every follow-up turn:

```go
// Start a new conversation owned by the signed-in user.
first, err := agents.SupportCoach.Prompt("My invoice #1042 looks wrong.").
	ForUser(ai.OwnerFromContext(r)).
	ConversationTitle("Invoice #1042").
	Run(r)
if err != nil {
	return web.Fail(err)
}

// Continue the same conversation on a later request.
second, err := agents.SupportCoach.Prompt("Can you refund the duplicate charge?").
	Continue(first.ConversationID, ai.OwnerFromContext(r)).
	Run(r)
```

In a single chat endpoint where the client may omit `conversation_id` on the first message and send it on follow-up turns, use `.Conversation(id, owner)` instead of branching between `ForUser` and `Continue`:

```go
res, err := agents.SupportCoach.Prompt(in.Message).
	Conversation(in.ConversationID, ai.OwnerFromContext(r)).
	Run(r)
```

When you pass an `ai.Owner` (`ai.OwnerFromContext(r)`, `ai.OwnerFor(user.ID)`, or `ai.OwnerForUser(user)`), Laravel enforces ownership on every read, continuation, and deletion. If another user passes someone else's `ConversationID`, Laravel returns `*ai.ConversationNotFoundError`, which `web.Fail` renders as a `404 Not Found` response without leaking whether the conversation exists.

Manage stored conversations with `ai.Conversations()`:

```go
convs, err := ai.Conversations().ListFor(r, ai.OwnerFromContext(r), 20)
msgs, err := ai.Conversations().Messages(r, convID, ai.OwnerFromContext(r))
err = ai.Conversations().Delete(r, convID, ai.OwnerFromContext(r))
```

<a name="pruning-old-conversations"></a>
### Pruning old conversations

Call `ai.PruneConversations(ctx, olderThan)` from a scheduled task to remove inactive conversations and their messages:

```go
// Delete conversations untouched for more than 30 days.
deleted, err := ai.PruneConversations(ctx, 30*24*time.Hour)
```

<a name="attaching-metadata"></a>
### Attaching metadata

Call `.Meta(key, value)` to store custom JSON metadata (such as a tenant ID or request source) alongside the persisted message rows for that turn:

```go
res, err := agents.SupportCoach.Prompt(question).
	ForUser(ai.OwnerFromContext(r)).
	Meta("tenant_id", tenant.ID).
	Run(r)
```

<a name="database-tables"></a>
### Database tables

Register `ai.CreateTables` in your application's migration list to create the `agent_conversations` and `agent_conversation_messages` tables:

```go
// database/migrations/migrations.go
var All = []db.Migration{
	{Name: "2026_01_01_000000_create_ai_tables", Run: ai.CreateTables},
}
```

<a name="structured-output"></a>
## Structured output

When your application needs typed data instead of prose, call `.Output[T]()` on an agent definition or prompt. Laravel derives a JSON Schema from `T`'s struct tags, sends strict schema constraints to the provider, validates the raw JSON response against every constraint, and decodes it into `res.Output`:

```go
type TicketTriage struct {
	Category string   `json:"category" ai:"enum=billing|bug|feature|other"`
	Priority int      `json:"priority" description:"Urgency from 1 (low) to 5 (critical)" ai:"min=1,max=5"`
	Summary  string   `json:"summary" ai:"min_len=10,max_len=200"`
	Tags     []string `json:"tags" ai:"max_len=5"`
}

var Triager = ai.Agent("ticket-triager").
	Instructions("Classify incoming customer support tickets.").
	Output[TicketTriage]()

res, err := Triager.Prompt(ticket.Body).Run(r)
if err != nil {
	return web.Fail(err)
}

// res.Output has type TicketTriage.
priority := res.Output.Priority
```

Calling `.Output[T]()` preserves any tools, instructions, middleware, and provider settings already attached to the agent or prompt. You may also create a typed agent directly with `ai.AgentOf[TicketTriage]("ticket-triager")`.

<a name="ad-hoc-structured-output"></a>
### Ad-hoc structured output

For one-off extractions, chain `.Output[T]()` on `ai.Prompt` or start directly with `ai.Structured[T]`:

```go
res, err := ai.Structured[TicketTriage]("Classify: " + ticket.Body).
	Model(ai.Cheapest).
	Run(r)
```

<a name="enums-and-field-descriptions"></a>
### Enums and field descriptions

Guide the model and tighten validation with standard `json`, `description`, and `ai` struct tags:

- `description:"..."` adds a JSON Schema description for the field.
- `ai:"enum=a|b|c"` restricts a string field to an explicit list of values.
- `ai:"min=N,max=N"` enforces numeric bounds (or minimum/maximum length on strings and slices).
- `ai:"min_len=N,max_len=N"` enforces rune counts on strings or element counts on slices.
- `ai:"pattern=REGEX"` validates a string against a Go regular expression.
- `ai:"required"` or `ai:"optional"` overrides whether a field is required (pointer fields and `omitempty`/`omitzero` fields default to optional).

For schemas that cannot be expressed with struct tags, implement `ai.SchemaProvider` (`Schema() ai.Schema`) on your type.

<a name="validating-model-output"></a>
### Validating model output

Laravel validates the model's raw JSON against your schema constraints before decoding into Go. If the first response violates a constraint or contains invalid JSON, Laravel automatically runs one repair retry that feeds the validation error back to the model. If the repaired response still fails validation, `Run` returns `*ai.InvalidOutputError`.

<a name="tools"></a>
## Tools

Tools let an agent look up live database rows, call internal services, or take actions on behalf of the user. When a model requests a tool call, Laravel validates the arguments, runs your Go handler, feeds the JSON result back to the model, and continues the loop until the model produces a final answer or hits a stop condition.

<a name="defining-tools"></a>
### Defining tools

Build a typed tool with `ai.Function[In, Out]`. Laravel derives the tool's input JSON Schema from `In`, validates incoming arguments against it, and marshals `Out` back to JSON for the model:

```go
type OrderLookup struct {
	OrderID string `json:"order_id" description:"The order identifier, such as ord_1042"`
}

type OrderSummary struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Total  int64  `json:"total_cents"`
}

var LookupOrder = ai.Function("lookup_order", "Look up an order's current status and total.",
	func(ctx context.Context, in OrderLookup) (OrderSummary, error) {
		order, err := db.Table("orders").WhereEq("id", in.OrderID).First[OrderSummary](ctx)
		if err != nil {
			return OrderSummary{}, err
		}
		return order, nil
	},
)

var OrderAgent = ai.Agent("order-assistant").
	Instructions("Answer customer questions about their orders.").
	Tools(LookupOrder)
```

<a name="accessing-services-and-the-database"></a>
#### Accessing services and the database

Every tool handler receives the active `context.Context` from `Run(ctx)` or `Stream(ctx)`. That means `services.From(ctx)`, `db` queries (including any open `db.Transaction`), `cache`, `storage`, and `auth.ID(ctx)` work inside tool handlers the same way they work inside HTTP handlers. When an agent runs outside an HTTP request, such as inside a queued job or workflow step, attach the user to the step context with `auth.WithUser(ctx, &user)` if your tools read `auth.ID(ctx)`.

<a name="tool-context"></a>
#### Tool context

Inside a tool handler, call `ai.ToolContextFrom(ctx)` to read the current `CallID`, `ToolName`, `InvocationID`, and `StepNumber`. For long-running tools in a streaming run, call `ai.Progress(ctx, data)` to emit live preliminary updates to the client:

```go
var RunReport = ai.Function("run_report", "Generate a quarterly sales report.",
	func(ctx context.Context, in ReportInput) (ReportResult, error) {
		_ = ai.Progress(ctx, map[string]any{"stage": "querying", "percent": 25})
		rows, err := loadSalesRows(ctx, in.Quarter)
		if err != nil {
			return ReportResult{}, err
		}
		_ = ai.Progress(ctx, map[string]any{"stage": "summarizing", "percent": 80})
		return summarizeSales(rows), nil
	},
)
```

<a name="concurrency-and-errors"></a>
### Concurrency and errors

By default, Laravel executes tool calls sequentially (`ToolConcurrency(1)`), which keeps database transactions and ordered side effects predictable. When an agent exposes independent read-only tools and you want parallel execution within a step, set `.ToolConcurrency(n)`:

```go
var ResearchAgent = ai.Agent("researcher").
	Tools(SearchDocs, FetchMetrics).
	ToolConcurrency(4)
```

Set a per-tool deadline with `.Timeout(10 * time.Second)` on any `ai.Tool`. If a tool handler returns an error or panics, Laravel catches it, dispatches `ai.ToolFailed`, and returns an error `ai.ToolResult` to the model so the model can recover or explain the failure instead of crashing the request.

<a name="sub-agents"></a>
### Sub-agents

Compose specialized agents by exposing one `ai.Definition[T]` as a tool on a coordinator agent with `ai.AgentTool`:

```go
var BillingSpecialist = ai.Agent("billing-specialist").
	Instructions("Investigate billing discrepancies.").
	Tools(LookupInvoice, LookupRefunds)

var FrontDesk = ai.Agent("front-desk").
	Instructions("Delegate billing questions to the billing specialist.").
	Tools(ai.AgentTool("ask_billing", "Ask the billing specialist a question.", BillingSpecialist))
```

<a name="dynamic-and-provider-tools"></a>
### Dynamic and provider tools

<a name="dynamic-tools"></a>
#### Dynamic tools

When a tool's schema is only known at runtime, such as tools loaded from an MCP server or user plugins, create it with `ai.Dynamic`:

```go
mcpTool := ai.Dynamic("query_crm", "Search CRM contacts.", runtimeSchema,
	func(ctx context.Context, args jsontext.Value) (any, error) {
		return callRemoteMCP(ctx, "query_crm", args)
	},
)
```

When a tool must run in the browser or mobile client instead of on your server, define it with `ai.Client(name, description, schema)`. For tools that take no inputs, pass `ai.NoInput` (or a zero `ai.Schema{}`). When the model invokes a client tool, the loop stops with `ai.StoppedToolWithoutExecute` and returns the pending calls in `res.ToolCalls`.

<a name="provider-tools"></a>
#### Provider tools

Enable provider-hosted capabilities alongside your local tools:

```go
res, err := ai.Prompt("What changed in Go 1.27?").
	Tools(
		ai.WebSearch(ai.AllowedDomains("go.dev"), ai.MaxUses(3)),
		ai.WebFetch(),
		ai.CodeExecution(),
		ai.FileSearch("vs_docs_123"),
	).
	Run(r)
```

<a name="tool-choice-and-repair"></a>
### Tool choice and repair

Control whether the model must call a tool on a step with `.ToolChoice(...)`: `ai.ToolChoiceAuto`, `ai.ToolChoiceRequired`, `ai.ToolChoiceNone`, or `ai.ToolChoiceNamed("lookup_order")`.

If a model hallucinates a misspelled tool name or malformed arguments, register `.RepairToolCall(...)` to inspect the failure and return a corrected `*ai.ToolCall` before Laravel reports the error back to the model:

```go
agent := ai.Agent("assistant").
	Tools(LookupOrder).
	RepairToolCall(func(ctx context.Context, rc ai.ToolRepairContext) (*ai.ToolCall, error) {
		if rc.Call.Name == "get_order" {
			fixed := rc.Call
			fixed.Name = "lookup_order"
			return &fixed, nil
		}
		return nil, nil
	})
```

<a name="controlling-the-step-loop"></a>
## Controlling the step loop

Every tool-using agent runs a step loop: prepare the step, call the model, validate output or execute tools, and repeat until the model finishes or a limit is reached. Laravel gives you both lightweight per-agent hooks (`PrepareStep`, `OnStepFinish`, `StopWhen`) and composable `ai.Middleware` so you can customize the loop without rewriting it.

<a name="preparing-steps-and-stop-conditions"></a>
### Preparing steps and stop conditions

Use `.PrepareStep(...)` to adjust the model tier, instructions, tools, tool choice, or messages right before each model call. For example, you might force a research tool on step 1 with a cheaper model and switch to `ai.Smartest` for the final synthesis:

```go
var Analyst = ai.Agent("analyst").
	Tools(LookupMetrics).
	MaxSteps(8).
	PrepareStep(func(ctx context.Context, step *ai.PendingStep) error {
		if step.StepNumber == 1 {
			step.Model = ai.Cheapest
			step.ToolChoice = ai.ToolChoiceRequired
		} else {
			step.Model = ai.Smartest
			step.ToolChoice = ai.ToolChoiceAuto
		}
		return nil
	}).
	StopWhen(ai.TokenBudgetExceeds(50_000))
```

Built-in stop conditions include `ai.StepCountIs(n)`, `ai.HasToolCall(name)`, `ai.TokenBudgetExceeds(tokens)`, `ai.FinishReasonIs(reason)`, `ai.AnyStop(...)`, and `ai.AllStop(...)`. If the loop reaches `.MaxSteps(n)` without finishing naturally or matching a stop condition, `Run` returns `*ai.TooManyStepsError`.

<a name="pruning-messages"></a>
### Pruning messages

Long tool loops can accumulate large tool outputs. Call `ai.PruneMessages` inside `PrepareStep` to keep the conversation window compact while always preserving system messages and avoiding orphaned tool result turns:

```go
PrepareStep(func(ctx context.Context, step *ai.PendingStep) error {
	step.Messages = ai.PruneMessages(step.Messages, ai.PruneOptions{
		KeepLastMessages:      20,
		DropToolResultsBefore: 6,
		DropReasoning:         true,
	})
	return nil
})
```

<a name="step-middleware"></a>
### Step middleware

When you want to reuse logging, guardrails, rate limits, or permission checks across multiple agents, package them as an `ai.Middleware` with `Step` and/or `Tool` interceptors and attach them with `.Use(...)`:

```go
var AuditMiddleware = ai.Middleware{
	Step: func(ctx context.Context, step *ai.PendingStep, next ai.NextStep) (ai.StepOutcome, error) {
		outcome, err := next(ctx, step)
		if err != nil {
			return outcome, err
		}
		if outcome.Step.Usage.TotalTokens() > 25_000 {
			outcome.Action = ai.StopStep()
		}
		return outcome, nil
	},
	Tool: func(ctx context.Context, call ai.ToolCall, next ai.NextTool) (ai.ToolResult, error) {
		return next(ctx, call)
	},
}

var SupportAgent = ai.Agent("support").Use(AuditMiddleware)
```

Returning `ai.StopStep()` on `outcome.Action` ends the loop cleanly after the current step with `ai.StoppedMiddleware`.

<a name="steering-active-runs"></a>
### Steering active runs

To inject fresh user guidance into an active multi-step run before the next model turn starts, attach a thread-safe `*ai.Steering` queue with `.Steering(s)` (or a callback with `.SteeringFunc(fn)`) and call `s.Push(...)` from another goroutine:

```go
steer := ai.NewSteering()

// Another goroutine may call steer.Push("Focus only on Q4 numbers.") while tools run.
res, err := Analyst.Prompt("Analyze annual revenue.").
	Steering(steer).
	Run(ctx)
```

<a name="tool-approvals"></a>
## Tool approvals

Some tools carry real-world consequences, such as issuing refunds, deleting records, or deploying releases. Mark those tools for human approval so Laravel pauses the agent loop before executing them and resumes only after a person approves or denies each call.

<a name="requiring-approval"></a>
### Requiring approval

Call `.NeedsApproval()` to always require approval, or `.NeedsApprovalWhen(fn)` to decide dynamically from the tool's arguments:

```go
type RefundInput struct {
	OrderID string  `json:"order_id"`
	Amount  float64 `json:"amount"`
}

var IssueRefund = ai.Function("issue_refund", "Issue a refund for an order.",
	func(ctx context.Context, in RefundInput) (map[string]any, error) {
		return processRefund(ctx, in.OrderID, in.Amount)
	},
).NeedsApprovalWhen(func(ctx context.Context, call ai.ToolCall) (bool, error) {
	var in RefundInput
	if err := json.Unmarshal(call.Arguments, &in); err != nil {
		return true, nil
	}
	return in.Amount >= 100, nil
})
```

Laravel re-evaluates approval predicates after `RepairToolCall` runs, so repaired arguments can never bypass a conditional approval check.

<a name="inspecting-and-resuming-approvals"></a>
### Inspecting and resuming approvals

When one or more tools require approval, `Run` returns a response with `res.AwaitingApproval() == true`, `res.StoppedBy == ai.StoppedAwaitingApproval`, the list of `res.PendingApprovals`, and a sealed `res.ApprovalToken` encrypted and authenticated with `APP_KEY` so clients cannot tamper with pending tool arguments or history. If the turn is backed by a database conversation (`ForUser`, `Continue`, `Conversation`, or `Remember`), Laravel saves the pending state on the conversation row and expects you to resume via `Resume(conversationID, decisions, owner)`.

Build decisions with `ai.Approve(callID)`, `ai.ApproveWith(callID, editedArgs)`, `ai.Deny(callID, reason)`, and `ai.AlwaysApprove(callID)`, or bind `ai.Decisions` directly from request JSON (accepting a single decision object or an array of `ai.ApprovalDecision`):

```go
decisions := ai.Approve(callID)
// Or edit arguments before execution:
decisions = ai.ApproveWith(callID, RefundInput{OrderID: "ord_1042", Amount: 50})
// Or deny with feedback the model sees:
decisions = ai.Deny(callID, "Order is past the 30-day refund window.")
// Or approve and skip future prompts for this tool in the resumed turn:
decisions = ai.AlwaysApprove(callID)
```

Laravel validates the entire `Decisions` set against every pending call before executing any approved tool. If a call ID is missing, unknown, or the token was tampered with, Laravel returns `*ai.ApprovalMismatchError` (HTTP `409 Conflict`) without executing a single tool.

<a name="complete-approval-flow"></a>
### Complete approval flow

For database-backed conversations, start the turn with `.Conversation(...)` or `.ForUser(...)` and resume it on a second HTTP route with `agent.Resume(conversationID, decisions, owner)`:

```go
type StartRefundInput struct {
	Message string `json:"message" validate:"required"`
}

func StartRefundChat(r *web.Request) *web.Response {
	in, err := r.Validate[StartRefundInput]()
	if err != nil {
		return web.Fail(err)
	}

	res, err := BillingAgent.Prompt(in.Message).
		ForUser(ai.OwnerFromContext(r)).
		Run(r)
	if err != nil {
		return web.Fail(err)
	}

	return res.Response()
}

type DecideRefundInput struct {
	Decisions ai.Decisions `json:"decisions" validate:"required"`
}

func DecideRefund(r *web.Request) *web.Response {
	in, err := r.Validate[DecideRefundInput]()
	if err != nil {
		return web.Fail(err)
	}

	convID := ai.ConversationID(r.PathValue("conversation"))
	res, err := BillingAgent.Resume(convID, in.Decisions, ai.OwnerFromContext(r)).Run(r)
	if err != nil {
		return web.Fail(err)
	}

	return res.Response()
}
```

For stateless flows without conversation tables, bind `approval_token` directly into an `ai.ApprovalToken` field (or call `ai.ParseApprovalToken(raw)`) and resume with `agent.ContinueWith(token, decisions).Run(r)`.

<a name="combining-approvals-with-workflows"></a>
### Combining approvals with workflows

Approval pauses work naturally inside durable [Workflows](workflows.md). Run the initial agent call inside a workflow step, suspend the workflow with `run.WaitFor(...)` while waiting for a manager's decision over hours or days, and resume the agent from `ApprovalToken` in the next step. If your tools read `auth.ID(ctx)`, store `UserID` on the workflow struct and attach the user in each step with `auth.WithUser`:

```go
type ApprovalDecision struct {
	Approved bool   `json:"approved"`
	Reason   string `json:"reason,omitempty"`
}

func RefundSignal(orderID string) workflow.Token[ApprovalDecision] {
	return workflow.Token[ApprovalDecision]("refund-approval:" + orderID)
}

type ProposeResult struct {
	Text   string           `json:"text"`
	Token  ai.ApprovalToken `json:"token"`
	CallID string           `json:"call_id"`
}

type RefundWorkflow struct {
	OrderID string `json:"order_id"`
	UserID  int64  `json:"user_id"`
}

func (w RefundWorkflow) Handle(run *workflow.Run) (string, error) {
	proposed, err := run.Step("propose", func(ctx context.Context) (ProposeResult, error) {
		user, err := model.Find[models.User](ctx, w.UserID)
		if err != nil {
			return ProposeResult{}, err
		}
		ctx = auth.WithUser(ctx, &user)

		res, err := BillingAgent.Prompt("Review and refund order " + w.OrderID).Run(ctx)
		if err != nil {
			return ProposeResult{}, err
		}
		callID := ""
		if len(res.PendingApprovals) > 0 {
			callID = res.PendingApprovals[0].CallID
		}
		return ProposeResult{Text: res.Text, Token: res.ApprovalToken, CallID: callID}, nil
	})
	if err != nil || proposed.Token.IsZero() {
		return proposed.Text, err
	}

	decision, err := run.WaitFor(RefundSignal(w.OrderID))
	if err != nil {
		return "", err
	}

	return run.Step("complete", func(ctx context.Context) (string, error) {
		user, err := model.Find[models.User](ctx, w.UserID)
		if err != nil {
			return "", err
		}
		ctx = auth.WithUser(ctx, &user)

		decisions := ai.Deny(proposed.CallID, decision.Reason)
		if decision.Approved {
			decisions = ai.Approve(proposed.CallID)
		}
		res, err := BillingAgent.ContinueWith(proposed.Token, decisions).Run(ctx)
		if err != nil {
			return "", err
		}
		return res.Text, nil
	})
}
```

<a name="events-and-tracing"></a>
## Events and tracing

Laravel dispatches typed [events](events.md) throughout every run so you can log usage, bill customers, or alert on provider failovers without cluttering agent definitions:

- `ai.Prompting`, `ai.Prompted`, and `ai.PromptFailed` fire around each run with agent name, provider, resolved model, total usage, step count, stop reason or error, and duration.
- `ai.StepStarting` and `ai.StepFinished` fire around every model step.
- `ai.ToolCalling`, `ai.ToolCalled`, and `ai.ToolFailed` fire around every local tool execution.
- `ai.ProviderFailed` fires whenever a provider attempt errors, including before failing over to a backup provider.
- `ai.ApprovalRequested` fires when a turn pauses awaiting human tool approval.

When OpenTelemetry [tracing](tracing.md) is enabled, Laravel automatically creates `ai.agent.run`, `ai.step`, and `ai.tool.execute` spans tagged with `gen_ai.*` attributes (provider, model, input/output tokens, and tool names) while keeping prompt contents and raw error bodies out of span attributes.

<a name="testing"></a>
## Testing

Install an AI fake on any `laraveltest.Client` with `aitest.New(client)` to test prompts, agents, tools, structured outputs, approvals, streaming, and failover without making real network calls.

<a name="testing-agents"></a>
### Testing agents

Queue scripted replies with `fake.Respond(...)`, call `fake.PreventStrayPrompts()` so unexpected model requests fail loudly, and assert on what was sent:

```go
func TestTicketSummary(t *testing.T) {
	client := laraveltest.New(t, bootstrap.Options())
	fake := aitest.New(client).PreventStrayPrompts()

	fake.Respond(aitest.Text("Customer requested a billing receipt."))

	client.PostJSON("/tickets/42/summarize", map[string]any{
		"body": "Could you resend my invoice from March?",
	}).AssertOK().AssertJSON(map[string]any{
		"summary": "Customer requested a billing receipt.",
	})

	fake.AssertPromptedCount(1)
	fake.AssertPromptedText("resend my invoice")
}
```

For structured-output agents, pass a Go struct to `aitest.Structured(value)`:

```go
fake.Respond(aitest.Structured(TicketTriage{
	Category: "billing",
	Priority: 2,
	Summary:  "Customer requested a duplicate invoice copy.",
	Tags:     []string{"invoice"},
}))
```

<a name="scripting-multi-step-tool-runs"></a>
#### Scripting multi-step tool runs

Queue tool-call steps with `aitest.Call(toolName, args)` followed by the model's final answer. Your real Go tool handlers execute during the test, including database queries and approval checks:

```go
fake.Respond(
	aitest.Call("lookup_order", map[string]any{"order_id": "ord_1042"}),
	aitest.Text("Order ord_1042 shipped yesterday."),
)

res, err := agents.OrderAgent.Prompt("Where is ord_1042?").Run(client.Context())
```

Use `aitest.Reply{}.CallWithID("call_1", "issue_refund", args)` when you want deterministic call IDs for testing approval resumption.

<a name="faking-specific-agents-and-providers"></a>
#### Faking specific agents and providers

Scope scripted replies to a specific agent with `aitest.ForAgent(fake, agent, replies...)` or `fake.For("agent-name", replies...)`. To test provider failover, script per-provider responses with `fake.ForProvider(name, replies...)` and error helpers (`aitest.RateLimited()`, `aitest.Overloaded()`, `aitest.InsufficientCredits()`, or `aitest.Fail(err)`):

```go
fake.ForProvider("anthropic", aitest.RateLimited())
fake.ForProvider("openai", aitest.Text("Answered by fallback provider."))

res, err := ai.Prompt("Hello").
	Failover(ai.Provider("anthropic"), ai.Provider("openai")).
	Run(client.Context())
```

For dynamic responses based on the incoming request, register a callback with `fake.RespondFunc(func(req aitest.RecordedRequest) (aitest.Reply, error) { ... })`.
