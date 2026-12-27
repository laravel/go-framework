package ai

import (
	"context"
	"encoding/json/jsontext"
	"slices"
	"sync"
	"time"
)

// Step records the observable outcome of one model turn inside an agent run.
type Step struct {
	Number      int          `json:"number"`
	Provider    string       `json:"provider"`
	Model       string       `json:"model"`
	Text        string       `json:"text,omitzero"`
	Reasoning   string       `json:"reasoning,omitzero"`
	ToolCalls   []ToolCall   `json:"tool_calls,omitzero"`
	ToolResults []ToolResult `json:"tool_results,omitzero"`
	Citations   []Citation   `json:"citations,omitzero"`
	Usage       Usage        `json:"usage"`
	// ReplayBlocks preserves the provider's original blocks for later turns.
	ReplayBlocks []ReplayBlock `json:"replay_blocks,omitzero"`
	// RawUsage is the provider's own usage object, including details [Usage] has no field for, or nil
	// if it reported none.
	RawUsage     jsontext.Value `json:"raw_usage,omitzero"`
	FinishReason FinishReason   `json:"finish_reason"`
	ResponseID   string         `json:"response_id,omitzero"`
	Duration     time.Duration  `json:"-"`
}

// PendingStep is the mutable per-step configuration passed to [PrepareStepFn]
// and [StepMiddleware] before each model call.
type PendingStep struct {
	StepNumber           int
	Agent                string
	Provider             ProviderTarget
	Model                Model
	Instructions         string
	Messages             []Message
	Tools                []Tool
	ToolChoice           ToolChoice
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
	PreviousSteps        []Step
	TotalUsage           Usage
}

// StartInfo describes a run as it begins, passed to [StartHookFn].
type StartInfo struct {
	InvocationID string
	Agent        string
	Provider     string
	Model        string
}

// StartHookFn runs once before the first model step of a prompt or agent run.
type StartHookFn func(ctx context.Context, info StartInfo) error

// StepStartHookFn runs right before each model call (after [PrepareStepFn]).
type StepStartHookFn func(ctx context.Context, step *PendingStep) error

// PrepareStepFn adjusts a step right before the model call runs. Returning a
// non-nil error aborts the run.
type PrepareStepFn func(ctx context.Context, step *PendingStep) error

// StepHookFn runs after each step completes (for logging, billing, or tracing).
type StepHookFn func(ctx context.Context, step Step) error

// ToolStartHookFn runs right before a local tool executes.
type ToolStartHookFn func(ctx context.Context, call ToolCall) error

// ToolFinishHookFn runs right after a local tool finishes executing.
type ToolFinishHookFn func(ctx context.Context, call ToolCall, result ToolResult) error

// StopCondition inspects completed steps and reports whether the agent loop
// should stop before starting another model turn.
type StopCondition func(steps []Step) bool

// StepCountIs stops the loop once at least n steps have completed.
func StepCountIs(n int) StopCondition {
	return func(steps []Step) bool { return len(steps) >= n }
}

// HasToolCall stops the loop once any completed step invoked toolName.
func HasToolCall(toolName string) StopCondition {
	return func(steps []Step) bool {
		for _, s := range steps {
			for _, tc := range s.ToolCalls {
				if tc.Name == toolName {
					return true
				}
			}
		}
		return false
	}
}

// TokenBudgetExceeds stops the loop once cumulative tokens exceed maxTokens.
func TokenBudgetExceeds(maxTokens uint64) StopCondition {
	return func(steps []Step) bool {
		var total Usage
		for _, s := range steps {
			total = total.Add(s.Usage)
		}
		return total.TotalTokens() > maxTokens
	}
}

// FinishReasonIs stops the loop when the latest step ends with reason.
func FinishReasonIs(reason FinishReason) StopCondition {
	return func(steps []Step) bool {
		if len(steps) == 0 {
			return false
		}
		return steps[len(steps)-1].FinishReason == reason
	}
}

// AnyStop returns a [StopCondition] that triggers if any child condition matches.
func AnyStop(conds ...StopCondition) StopCondition {
	return func(steps []Step) bool {
		for _, c := range conds {
			if c != nil && c(steps) {
				return true
			}
		}
		return false
	}
}

// AllStop returns a [StopCondition] that triggers only when all child conditions match.
func AllStop(conds ...StopCondition) StopCondition {
	return func(steps []Step) bool {
		if len(conds) == 0 {
			return false
		}
		for _, c := range conds {
			if c == nil || !c(steps) {
				return false
			}
		}
		return true
	}
}

// StepAction tells the step loop how to proceed after a [StepMiddleware] runs.
type StepAction struct {
	stop bool
}

// ContinueStep returns the normal action allowing the loop to continue.
func ContinueStep() StepAction { return StepAction{} }

// StopStep tells the loop to finish cleanly after the current step with
// [StoppedMiddleware].
func StopStep() StepAction { return StepAction{stop: true} }

// StepOutcome pairs a completed [Step] with an optional early-stop [StepAction].
type StepOutcome struct {
	Step   Step
	Action StepAction
}

// NextStep invokes the next layer in a [StepMiddleware] chain.
type NextStep func(ctx context.Context, step *PendingStep) (StepOutcome, error)

// StepMiddleware wraps each model step in the loop (for caching, retries,
// budgets, guardrails, or auditing).
type StepMiddleware func(ctx context.Context, step *PendingStep, next NextStep) (StepOutcome, error)

// NextTool invokes the next layer in a [ToolMiddleware] chain.
type NextTool func(ctx context.Context, call ToolCall) (ToolResult, error)

// ToolMiddleware wraps every local tool execution (for permissions, caching,
// auditing, or redaction).
type ToolMiddleware func(ctx context.Context, call ToolCall, next NextTool) (ToolResult, error)

// Middleware bundles optional step-level and tool-level middleware hooks that
// can be shared across agents.
type Middleware struct {
	Step StepMiddleware
	Tool ToolMiddleware
}

// PruneOptions configures [PruneMessages] when compacting long histories inside
// a PrepareStep hook.
type PruneOptions struct {
	// KeepLastMessages retains the N most recent non-system messages (0 keeps all).
	KeepLastMessages int
	// DropToolResultsBefore strips tool call/result payloads older than the last
	// N messages, replacing old tool outputs with a short placeholder.
	DropToolResultsBefore int
	// DropReasoning removes reasoning parts from earlier assistant turns.
	DropReasoning bool
}

// PruneMessages trims messages according to opts without mutating the caller's
// slice. System messages are always preserved.
func PruneMessages(messages []Message, opts PruneOptions) []Message {
	if len(messages) == 0 {
		return nil
	}

	var sys []Message
	var rest []Message
	for _, msg := range messages {
		if msg.Role == RoleSystem {
			sys = append(sys, Message{Role: msg.Role, Parts: slices.Clone(msg.Parts)})
		} else {
			rest = append(rest, Message{Role: msg.Role, Parts: slices.Clone(msg.Parts)})
		}
	}

	if opts.KeepLastMessages > 0 && len(rest) > opts.KeepLastMessages {
		cut := len(rest) - opts.KeepLastMessages
		dropped := rest[:cut]
		rest = rest[cut:]
		// Never start a window with an orphaned tool result message.
		for len(rest) > 0 && rest[0].Role == RoleTool {
			rest = rest[1:]
		}
		// Keep the user's request anchored ahead of the window when trimming
		// would leave the history starting with an assistant turn (which
		// Gemini rejects and Anthropic loses the task on).
		if len(rest) > 0 && rest[0].Role != RoleUser {
			for i := len(dropped) - 1; i >= 0; i-- {
				if dropped[i].Role == RoleUser {
					rest = append([]Message{dropped[i]}, rest...)
					break
				}
			}
		}
	}

	cutoff := 0
	if opts.DropToolResultsBefore > 0 && len(rest) > opts.DropToolResultsBefore {
		cutoff = len(rest) - opts.DropToolResultsBefore
	}

	for i := range rest {
		parts := rest[i].Parts
		if opts.DropReasoning && rest[i].Role == RoleAssistant {
			filtered := make([]ContentPart, 0, len(parts))
			for _, p := range parts {
				if p.Kind != PartReasoning {
					filtered = append(filtered, p)
				}
			}
			parts = filtered
		}
		if i < cutoff && rest[i].Role == RoleTool {
			for j := range parts {
				if parts[j].Kind == PartToolResult && parts[j].ToolResult != nil {
					tr := *parts[j].ToolResult
					tr.Output = mustMarshalRaw("[pruned]")
					parts[j].ToolResult = &tr
				}
			}
		}
		rest[i].Parts = parts
	}

	out := make([]Message, 0, len(sys)+len(rest))
	out = append(out, sys...)
	out = append(out, rest...)
	return out
}

// Steering lets another goroutine inject user messages into an active multi-step
// agent run before the next model step begins.
type Steering struct {
	mu       sync.Mutex
	messages []Message
}

// NewSteering creates a thread-safe [Steering] queue.
func NewSteering() *Steering { return &Steering{} }

// Push queues a user message to be appended before the next model step.
func (s *Steering) Push(text string, attachments ...Attachment) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.messages = append(s.messages, UserMessage(text, attachments...))
	s.mu.Unlock()
}

// PushMessage queues an arbitrary [Message] before the next model step.
func (s *Steering) PushMessage(msg Message) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.messages = append(s.messages, msg)
	s.mu.Unlock()
}

func (s *Steering) drain() []Message {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.messages) == 0 {
		return nil
	}
	out := s.messages
	s.messages = nil
	return out
}

// SteeringFn dynamically yields messages to inject before each model step.
type SteeringFn func(ctx context.Context, stepNumber int) ([]Message, error)
