package ai

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// ToolChoice controls how the model selects tools during a step.
type ToolChoice struct {
	Kind string
	Name string
}

var (
	// ToolChoiceAuto lets the model decide whether to call a tool.
	ToolChoiceAuto = ToolChoice{Kind: "auto"}
	// ToolChoiceRequired forces the model to call at least one tool.
	ToolChoiceRequired = ToolChoice{Kind: "required"}
	// ToolChoiceNone prevents the model from calling any tool on the step.
	ToolChoiceNone = ToolChoice{Kind: "none"}
)

// ToolChoiceNamed forces the model to invoke the named tool.
func ToolChoiceNamed(name string) ToolChoice {
	return ToolChoice{Kind: "tool", Name: name}
}

// ToolKind distinguishes local executable tools, schema-only client tools, and
// provider-hosted tools.
type ToolKind string

const (
	ToolKindFunction      ToolKind = "function"
	ToolKindClient        ToolKind = "client"
	ToolKindWebSearch     ToolKind = "web_search"
	ToolKindWebFetch      ToolKind = "web_fetch"
	ToolKindCodeExecution ToolKind = "code_execution"
	ToolKindFileSearch    ToolKind = "file_search"
)

// ToolSpec is the wire-level description of a tool passed to a [TextProvider].
type ToolSpec struct {
	Kind        ToolKind       `json:"kind"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitzero"`
	Schema      Schema         `json:"-"`
	Config      map[string]any `json:"config,omitzero"`
}

// ToolCall is a single tool invocation requested by the model.
type ToolCall struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Arguments jsontext.Value `json:"arguments"`
}

// ToolResult is the serialized outcome of executing a [ToolCall].
type ToolResult struct {
	CallID  string         `json:"call_id"`
	Name    string         `json:"name"`
	Output  jsontext.Value `json:"output"`
	IsError bool           `json:"is_error,omitzero"`
}

// ApprovalPolicy controls whether a tool pauses the agent loop for human approval.
type ApprovalPolicy struct {
	Required bool
	Check    func(ctx context.Context, call ToolCall) (bool, error)
}

// Tool is a capability that an agent can expose to a model.
//
// Built-in constructors such as [Function], [Dynamic], [Client], [AgentTool],
// [SimilaritySearch], [SimilaritySearchUsing], [WebSearch], [WebFetch],
// [CodeExecution], and [FileSearch] all return values that satisfy Tool.
type Tool interface {
	// Spec returns the wire-level [ToolSpec] sent to providers.
	Spec() ToolSpec
	toolDef() toolDefinition
}

type toolDefinition struct {
	spec          ToolSpec
	approval      ApprovalPolicy
	timeout       time.Duration
	execute       func(ctx context.Context, rawArgs jsontext.Value) (jsontext.Value, error)
	agent         func(context.Context, jsontext.Value, *toolTask) (jsontext.Value, error)
	validateArgs  func(rawArgs jsontext.Value) error
	isExecutable  bool
	hostedOptions map[string]any
}

func (t toolDefinition) Spec() ToolSpec          { return t.spec }
func (t toolDefinition) toolDef() toolDefinition { return t }

func (t toolDefinition) validate(rawArgs jsontext.Value) error {
	if len(rawArgs) == 0 {
		rawArgs = jsontext.Value("{}")
	}
	if len(t.spec.Schema.Raw) > 0 {
		if err := validateJSONAgainstSchema(rawArgs, t.spec.Schema); err != nil {
			return err
		}
	}
	if t.validateArgs != nil {
		return t.validateArgs(rawArgs)
	}
	return nil
}

func (t toolDefinition) run(ctx context.Context, rawArgs jsontext.Value, task *toolTask) (jsontext.Value, error) {
	if len(rawArgs) == 0 {
		rawArgs = jsontext.Value("{}")
	}
	if len(t.spec.Schema.Raw) > 0 {
		if err := validateJSONAgainstSchema(rawArgs, t.spec.Schema); err != nil {
			return nil, fmt.Errorf("invalid tool arguments: %w", err)
		}
	}
	if t.agent != nil {
		return t.agent(ctx, rawArgs, task)
	}
	if t.execute == nil || task.resume != nil {
		return nil, &NoSuchToolError{Name: task.call.Name}
	}
	return t.execute(ctx, rawArgs)
}

func overrideToolSchema(spec ToolSpec, schema Schema) Schema {
	if len(schema.Raw) == 0 {
		schema.Raw = cloneMap(NoInput.Raw)
	}
	if schema.Name == "" {
		schema.Name = spec.Name
	}
	if schema.Description == "" {
		schema.Description = spec.Description
	}
	return schema
}

// FunctionTool is a typed local [Tool] created by [Function].
type FunctionTool[In any] struct {
	def toolDefinition
}

// Name returns the tool's name.
func (t FunctionTool[In]) Name() string { return t.def.spec.Name }

// Spec returns the wire-level [ToolSpec] sent to providers.
func (t FunctionTool[In]) Spec() ToolSpec { return t.def.spec }

func (t FunctionTool[In]) toolDef() toolDefinition { return t.def }

// NeedsApproval marks the tool as always requiring human approval before execution.
func (t FunctionTool[In]) NeedsApproval() FunctionTool[In] {
	t.def.approval = ApprovalPolicy{Required: true}
	return t
}

// NeedsApprovalWhen runs check on the decoded (and possibly repaired) tool
// arguments to decide dynamically whether human approval is required.
func (t FunctionTool[In]) NeedsApprovalWhen(check func(ctx context.Context, in In) (bool, error)) FunctionTool[In] {
	if check == nil {
		t.def.approval = ApprovalPolicy{}
		return t
	}
	t.def.approval = ApprovalPolicy{
		Check: func(ctx context.Context, call ToolCall) (bool, error) {
			rawArgs := call.Arguments
			if len(rawArgs) == 0 {
				rawArgs = jsontext.Value("{}")
			}
			var in In
			if err := json.Unmarshal(rawArgs, &in); err != nil {
				return false, fmt.Errorf("decoding tool arguments for approval check: %w", err)
			}
			return check(ctx, in)
		},
	}
	return t
}

// Timeout overrides the execution deadline for this tool.
func (t FunctionTool[In]) Timeout(d time.Duration) FunctionTool[In] {
	t.def.timeout = d
	return t
}

// WithSchema overrides the generated input JSON schema on the tool.
func (t FunctionTool[In]) WithSchema(schema Schema) FunctionTool[In] {
	t.def.spec.Schema = overrideToolSchema(t.def.spec, schema)
	return t
}

// DynamicTool is a local [Tool] backed by a runtime schema and raw JSON
// arguments, created by [Dynamic], [AgentTool], or [SimilaritySearchUsing].
type DynamicTool struct {
	def toolDefinition
}

// Name returns the tool's name.
func (t DynamicTool) Name() string { return t.def.spec.Name }

// Spec returns the wire-level [ToolSpec] sent to providers.
func (t DynamicTool) Spec() ToolSpec { return t.def.spec }

func (t DynamicTool) toolDef() toolDefinition { return t.def }

// NeedsApproval marks the tool as always requiring human approval before execution.
func (t DynamicTool) NeedsApproval() DynamicTool {
	t.def.approval = ApprovalPolicy{Required: true}
	return t
}

// NeedsApprovalWhen runs check on the (possibly repaired) tool arguments to
// decide dynamically whether human approval is required.
func (t DynamicTool) NeedsApprovalWhen(check func(ctx context.Context, call ToolCall) (bool, error)) DynamicTool {
	t.def.approval = ApprovalPolicy{Check: check}
	return t
}

// Timeout overrides the execution deadline for this tool.
func (t DynamicTool) Timeout(d time.Duration) DynamicTool {
	t.def.timeout = d
	return t
}

// WithSchema overrides the input JSON schema on the tool.
func (t DynamicTool) WithSchema(schema Schema) DynamicTool {
	t.def.spec.Schema = overrideToolSchema(t.def.spec, schema)
	return t
}

// Function creates a typed local [Tool] whose input schema is derived from In
// and whose output Out is serialized as JSON for the model.
//
// Tool handlers receive the active [context.Context], so `services.From(ctx)`,
// `db` queries (including open transactions), `cache`, and `ai.Progress(ctx, ...)`
// work naturally inside the handler.
func Function[In any, Out any](name, description string, fn func(ctx context.Context, in In) (Out, error)) FunctionTool[In] {
	schema, err := SchemaOf[In]()
	if err != nil {
		panic(fmt.Sprintf("ai.Function(%q): %v", name, err))
	}
	schema.Name = name
	schema.Description = description

	return FunctionTool[In]{
		def: toolDefinition{
			spec: ToolSpec{
				Kind:        ToolKindFunction,
				Name:        name,
				Description: description,
				Schema:      schema,
			},
			isExecutable: true,
			validateArgs: func(rawArgs jsontext.Value) error {
				var in In
				return json.Unmarshal(rawArgs, &in)
			},
			execute: func(ctx context.Context, rawArgs jsontext.Value) (jsontext.Value, error) {
				var in In
				if err := json.Unmarshal(rawArgs, &in); err != nil {
					return nil, fmt.Errorf("decoding tool arguments: %w", err)
				}
				out, err := fn(ctx, in)
				if err != nil {
					return nil, err
				}
				raw, err := json.Marshal(out)
				if err != nil {
					return nil, fmt.Errorf("encoding tool result: %w", err)
				}
				return jsontext.Value(raw), nil
			},
		},
	}
}

// NoInput is an empty object JSON [Schema] for [Client] or [Dynamic] tools
// that take no arguments. Passing a zero [Schema] also defaults to NoInput.
var NoInput = Schema{
	Raw: map[string]any{
		"type":                 "object",
		"properties":           map[string]any{},
		"additionalProperties": false,
	},
}

// Dynamic creates a local [Tool] backed by an explicit runtime [Schema] and
// raw JSON input/output, useful for MCP servers or user-defined tools.
func Dynamic(name, description string, schema Schema, fn func(ctx context.Context, args jsontext.Value) (any, error)) DynamicTool {
	if len(schema.Raw) == 0 {
		schema = Schema{Raw: cloneMap(NoInput.Raw)}
	}
	schema.Name = name
	schema.Description = description

	return DynamicTool{
		def: toolDefinition{
			spec: ToolSpec{
				Kind:        ToolKindFunction,
				Name:        name,
				Description: description,
				Schema:      schema,
			},
			isExecutable: true,
			execute: func(ctx context.Context, rawArgs jsontext.Value) (jsontext.Value, error) {
				out, err := fn(ctx, rawArgs)
				if err != nil {
					return nil, err
				}
				if raw, ok := out.(jsontext.Value); ok {
					return raw, nil
				}
				b, err := json.Marshal(out)
				if err != nil {
					return nil, fmt.Errorf("encoding tool result: %w", err)
				}
				return jsontext.Value(b), nil
			},
		},
	}
}

// Client creates a schema-only tool with no server executor. When the model
// invokes it, the step loop stops with [StoppedToolWithoutExecute] and returns
// the call in Response.ToolCalls so the client can execute it and continue.
// Passing a zero [Schema] defaults to [NoInput].
func Client(name, description string, schema Schema) Tool {
	if len(schema.Raw) == 0 {
		schema = Schema{Raw: cloneMap(NoInput.Raw)}
	}
	schema.Name = name
	schema.Description = description

	return toolDefinition{
		spec: ToolSpec{
			Kind:        ToolKindClient,
			Name:        name,
			Description: description,
			Schema:      schema,
		},
		isExecutable: false,
	}
}

type agentToolInput struct {
	Prompt string `json:"prompt" description:"The prompt or task to delegate to this sub-agent."`
}

// AgentTool exposes a reusable [Definition] as a callable tool for a parent
// agent.
func AgentTool[T any](name, description string, def Definition[T]) DynamicTool {
	schema := MustSchemaOf[agentToolInput]()
	schema.Name, schema.Description = name, description
	tool := toolDefinition{
		spec:         ToolSpec{Kind: ToolKindFunction, Name: name, Description: description, Schema: schema},
		isExecutable: true,
		validateArgs: func(args jsontext.Value) error { return json.Unmarshal(args, new(agentToolInput)) },
	}
	tool.agent = func(ctx context.Context, args jsontext.Value, task *toolTask) (jsontext.Value, error) {
		var run Pending[T]
		if task.resume != nil {
			run = def.ContinueWith(task.resume.token, task.resume.decisions)
		} else {
			var in agentToolInput
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, err
			}
			run = def.Prompt(in.Prompt)
		}
		res, err := run.Run(ctx)
		if err != nil {
			return nil, err
		}
		if res.AwaitingApproval() {
			task.pending = res.PendingApprovals
			task.token = res.ApprovalToken
			return nil, nil
		}
		return json.Marshal(res.Output)
	}
	return DynamicTool{def: tool}
}

// WebSearchOption configures a provider-hosted web search tool.
type WebSearchOption func(map[string]any)

// AllowedDomains restricts web search results to the listed domains.
func AllowedDomains(domains ...string) WebSearchOption {
	return func(cfg map[string]any) { cfg["allowed_domains"] = slices.Clone(domains) }
}

// BlockedDomains excludes the listed domains from web search results.
func BlockedDomains(domains ...string) WebSearchOption {
	return func(cfg map[string]any) { cfg["blocked_domains"] = slices.Clone(domains) }
}

// MaxUses limits how many times the provider may invoke a hosted tool per step.
func MaxUses(n int) WebSearchOption {
	return func(cfg map[string]any) { cfg["max_uses"] = n }
}

// UserLocation hints geographic context (country, city, region, timezone) to
// hosted web search.
func UserLocation(country, city, region, timezone string) WebSearchOption {
	return func(cfg map[string]any) {
		loc := map[string]any{}
		if country != "" {
			loc["country"] = country
		}
		if city != "" {
			loc["city"] = city
		}
		if region != "" {
			loc["region"] = region
		}
		if timezone != "" {
			loc["timezone"] = timezone
		}
		cfg["user_location"] = loc
	}
}

// WebSearch enables the provider's native web search tool.
func WebSearch(opts ...WebSearchOption) Tool {
	cfg := map[string]any{}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	return toolDefinition{
		spec: ToolSpec{
			Kind:   ToolKindWebSearch,
			Name:   "web_search",
			Config: cfg,
		},
		hostedOptions: cfg,
	}
}

// WebFetch enables the provider's native URL fetch tool.
func WebFetch(opts ...WebSearchOption) Tool {
	cfg := map[string]any{}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	return toolDefinition{
		spec: ToolSpec{
			Kind:   ToolKindWebFetch,
			Name:   "web_fetch",
			Config: cfg,
		},
		hostedOptions: cfg,
	}
}

// CodeExecution enables the provider's native sandboxed code execution tool.
func CodeExecution() Tool {
	return toolDefinition{
		spec: ToolSpec{
			Kind: ToolKindCodeExecution,
			Name: "code_execution",
		},
	}
}

// FileSearch enables the provider's native vector store / file search tool.
func FileSearch(vectorStoreIDs ...string) Tool {
	cfg := map[string]any{
		"vector_store_ids": slices.Clone(vectorStoreIDs),
	}
	return toolDefinition{
		spec: ToolSpec{
			Kind:   ToolKindFileSearch,
			Name:   "file_search",
			Config: cfg,
		},
		hostedOptions: cfg,
	}
}

// ToolContext carries metadata about the active tool execution inside ctx.
type ToolContext struct {
	CallID       string
	ToolName     string
	InvocationID string
	StepNumber   int
	progress     chan<- ToolProgressEvent
}

// ToolProgressEvent is emitted into the stream when a tool calls [Progress].
type ToolProgressEvent struct {
	CallID   string         `json:"call_id"`
	ToolName string         `json:"tool_name"`
	Data     jsontext.Value `json:"data"`
}

type toolContextKey struct{}

func withToolContext(ctx context.Context, tc ToolContext) context.Context {
	return context.WithValue(ctx, toolContextKey{}, tc)
}

// ToolContextFrom returns metadata for the currently executing tool handler.
func ToolContextFrom(ctx context.Context) (ToolContext, bool) {
	tc, ok := ctx.Value(toolContextKey{}).(ToolContext)
	return tc, ok
}

// Progress emits a live tool progress update to any active stream without
// blocking past ctx cancellation. Outside a streaming tool execution it is a
// no-op.
func Progress(ctx context.Context, data any) error {
	tc, ok := ToolContextFrom(ctx)
	if !ok || tc.progress == nil {
		return nil
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	ev := ToolProgressEvent{
		CallID:   tc.CallID,
		ToolName: tc.ToolName,
		Data:     jsontext.Value(raw),
	}
	select {
	case tc.progress <- ev:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// PendingApproval describes a tool call paused awaiting human approval.
type PendingApproval struct {
	CallID    string         `json:"call_id"`
	ToolName  string         `json:"tool_name"`
	Arguments jsontext.Value `json:"arguments"`
	Message   string         `json:"message,omitzero"`
}

// ApprovalAction is the user's decision for a single [PendingApproval].
type ApprovalAction string

const (
	ActionApprove       ApprovalAction = "approve"
	ActionDeny          ApprovalAction = "deny"
	ActionAlwaysApprove ApprovalAction = "always_approve"
)

// ApprovalDecision records one human decision for a paused tool call.
type ApprovalDecision struct {
	CallID    string         `json:"call_id"`
	Action    ApprovalAction `json:"action"`
	Reason    string         `json:"reason,omitzero"`
	Arguments jsontext.Value `json:"arguments,omitzero"`
}

// Decisions collects approval responses for a paused agent turn.
type Decisions struct {
	items map[string]ApprovalDecision
}

// NewDecisions returns an empty [Decisions] builder.
func NewDecisions() Decisions {
	return Decisions{items: map[string]ApprovalDecision{}}
}

// DecisionsFrom builds a [Decisions] collection from one or more
// [ApprovalDecision] values (such as those bound directly from an HTTP JSON
// request body).
func DecisionsFrom(items ...ApprovalDecision) Decisions {
	out := Decisions{items: make(map[string]ApprovalDecision, len(items))}
	for _, item := range items {
		if item.CallID != "" {
			out.items[item.CallID] = item
		}
	}
	return out
}

// MarshalJSON encodes d as a JSON array of [ApprovalDecision] items.
func (d Decisions) MarshalJSON() ([]byte, error) {
	keys := make([]string, 0, len(d.items))
	for k := range d.items {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	list := make([]ApprovalDecision, len(keys))
	for i, k := range keys {
		list[i] = d.items[k]
	}
	return json.Marshal(list)
}

// UnmarshalJSON decodes a JSON array of [ApprovalDecision] items or a single
// [ApprovalDecision] object into d.
func (d *Decisions) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var single ApprovalDecision
		if err := json.Unmarshal(data, &single); err != nil {
			return err
		}
		*d = DecisionsFrom(single)
		return nil
	}
	var list []ApprovalDecision
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	*d = DecisionsFrom(list...)
	return nil
}

// Approve approves the pending tool call with its original arguments.
func Approve(callID string) Decisions {
	return NewDecisions().Approve(callID)
}

// ApproveWith approves the pending tool call with modified JSON arguments.
func ApproveWith(callID string, args any) Decisions {
	return NewDecisions().ApproveWith(callID, args)
}

// Deny denies the pending tool call with a reason fed back to the model.
func Deny(callID, reason string) Decisions {
	return NewDecisions().Deny(callID, reason)
}

// AlwaysApprove approves callID and remembers approval for that tool for the
// rest of the resumed turn.
func AlwaysApprove(callID string) Decisions {
	return NewDecisions().AlwaysApprove(callID)
}

func (d Decisions) clone() Decisions {
	out := Decisions{items: make(map[string]ApprovalDecision, len(d.items)+1)}
	maps.Copy(out.items, d.items)
	return out
}

// Approve adds an approval for callID.
func (d Decisions) Approve(callID string) Decisions {
	out := d.clone()
	out.items[callID] = ApprovalDecision{CallID: callID, Action: ActionApprove}
	return out
}

// ApproveWith adds an approval with replaced arguments for callID.
func (d Decisions) ApproveWith(callID string, args any) Decisions {
	out := d.clone()
	var raw jsontext.Value
	if r, ok := args.(jsontext.Value); ok {
		raw = r
	} else {
		raw = mustMarshalRaw(args)
	}
	out.items[callID] = ApprovalDecision{CallID: callID, Action: ActionApprove, Arguments: raw}
	return out
}

// Deny adds a denial for callID.
func (d Decisions) Deny(callID, reason string) Decisions {
	out := d.clone()
	out.items[callID] = ApprovalDecision{CallID: callID, Action: ActionDeny, Reason: reason}
	return out
}

// AlwaysApprove approves callID and auto-approves the same tool for subsequent
// steps in the resumed turn.
func (d Decisions) AlwaysApprove(callID string) Decisions {
	out := d.clone()
	out.items[callID] = ApprovalDecision{CallID: callID, Action: ActionAlwaysApprove}
	return out
}

// ToolRepairContext provides context to a RepairToolCall hook when a model
// emits an unknown tool name or malformed arguments.
type ToolRepairContext struct {
	Call           ToolCall
	Err            error
	AvailableTools []ToolSpec
	StepNumber     int
}

// ToolCallRepairFn attempts to fix a failed tool call before returning an error
// to the model. Return nil, nil to leave the call unrepaired.
type ToolCallRepairFn func(ctx context.Context, rc ToolRepairContext) (*ToolCall, error)
