// Package ai provides AI text generation, reusable agents, structured output,
// tools, multi-step loop control, human-in-the-loop tool approvals, stored
// conversations, streaming, and multi-provider failover.
package ai

import (
	"errors"
	"fmt"
	"time"
)

// ErrCancelled is returned when a prompt or step stops because its context was
// canceled or timed out.
var ErrCancelled = errors.New("ai: cancelled")

// ProviderError represents a failed HTTP or protocol call to an AI provider.
type ProviderError struct {
	// Provider is the registered provider name, such as "anthropic" or "openai".
	Provider string
	// Status is the HTTP status code when the provider returned an HTTP error.
	Status int
	// Code is a provider-specific error code when present.
	Code string
	// Message is the human-readable error message from the provider or client.
	Message string
	// Retryable reports whether another provider in a failover chain may be
	// tried for this error.
	Retryable bool
	// Usage holds token counts reported with an unusable classification response.
	Usage *Usage
	// Err is an optional underlying cause.
	Err error
}

func (e *ProviderError) Error() string {
	switch {
	case e.Status > 0 && e.Code != "":
		return fmt.Sprintf("ai: provider %q failed with status %d (%s): %s", e.Provider, e.Status, e.Code, e.Message)
	case e.Status > 0:
		return fmt.Sprintf("ai: provider %q failed with status %d: %s", e.Provider, e.Status, e.Message)
	default:
		return fmt.Sprintf("ai: provider %q failed: %s", e.Provider, e.Message)
	}
}

func (e *ProviderError) Unwrap() error { return e.Err }

// TraceSummary describes the error safely for OpenTelemetry spans without
// leaking provider response bodies.
func (e *ProviderError) TraceSummary() (string, string) {
	if e.Status > 0 {
		return fmt.Sprintf("ai.provider.%d", e.Status), fmt.Sprintf("ai provider %s returned status %d", e.Provider, e.Status)
	}

	return "ai.provider", fmt.Sprintf("ai provider %s failed", e.Provider)
}

// RateLimitedError is returned when a provider responds with HTTP 429.
type RateLimitedError struct {
	Provider   string
	RetryAfter time.Duration
	Message    string
	Permanent  bool
}

func (e *RateLimitedError) Error() string {
	if e.RetryAfter > 0 {
		return fmt.Sprintf("ai: provider %q rate limited (retry after %s): %s", e.Provider, e.RetryAfter, e.Message)
	}

	return fmt.Sprintf("ai: provider %q rate limited: %s", e.Provider, e.Message)
}

func (e *RateLimitedError) TraceSummary() (string, string) {
	return "ai.rate_limited", fmt.Sprintf("ai provider %s rate limited", e.Provider)
}

// OverloadedError is returned when a provider responds with HTTP 529 or an
// overloaded error code.
type OverloadedError struct {
	Provider string
	Status   int
	Message  string
}

func (e *OverloadedError) Error() string {
	return fmt.Sprintf("ai: provider %q overloaded: %s", e.Provider, e.Message)
}

func (e *OverloadedError) TraceSummary() (string, string) {
	return "ai.overloaded", fmt.Sprintf("ai provider %s overloaded", e.Provider)
}

// InsufficientCreditsError is returned when a provider rejects a request for
// billing or credit exhaustion (such as HTTP 402).
type InsufficientCreditsError struct {
	Provider string
	Message  string
}

func (e *InsufficientCreditsError) Error() string {
	return fmt.Sprintf("ai: provider %q has insufficient credits: %s", e.Provider, e.Message)
}

func (e *InsufficientCreditsError) TraceSummary() (string, string) {
	return "ai.insufficient_credits", fmt.Sprintf("ai provider %s has insufficient credits", e.Provider)
}

// TooManyStepsError is returned when an agent exhausts its configured step
// budget without reaching a final answer.
type TooManyStepsError struct {
	Agent    string
	MaxSteps int
}

func (e *TooManyStepsError) Error() string {
	return fmt.Sprintf("ai: agent %q exceeded its limit of %d steps", e.Agent, e.MaxSteps)
}

func (e *TooManyStepsError) TraceSummary() (string, string) {
	return "ai.too_many_steps", e.Error()
}

// InvalidOutputError is returned when a model's structured output fails JSON
// decoding or schema constraint validation even after a repair attempt.
type InvalidOutputError struct {
	Raw     string
	Message string
	Err     error
}

func (e *InvalidOutputError) Error() string {
	return fmt.Sprintf("ai: invalid structured output: %s", e.Message)
}

func (e *InvalidOutputError) Unwrap() error { return e.Err }

func (e *InvalidOutputError) TraceSummary() (string, string) {
	return "ai.invalid_output", "ai model returned invalid structured output"
}

// NoSuchToolError is returned when a model calls a tool name that is not
// registered on the step and not repaired by RepairToolCall.
type NoSuchToolError struct {
	Name string
}

func (e *NoSuchToolError) Error() string {
	return fmt.Sprintf("ai: unknown tool %q", e.Name)
}

func (e *NoSuchToolError) TraceSummary() (string, string) {
	return "ai.no_such_tool", e.Error()
}

// ApprovalMismatchError is returned with HTTP status 409 semantics when
// approval decisions do not match the pending tool calls on a paused turn.
type ApprovalMismatchError struct {
	Message string
}

func (e *ApprovalMismatchError) Error() string {
	return fmt.Sprintf("ai: approval mismatch: %s", e.Message)
}

// StatusCode allows web.Fail to render approval mismatches as 409 Conflict.
func (e *ApprovalMismatchError) StatusCode() int { return 409 }

func (e *ApprovalMismatchError) TraceSummary() (string, string) {
	return "ai.approval_mismatch", "ai approval decisions did not match pending tool calls"
}

// ConversationNotFoundError is returned when a conversation does not exist or
// does not belong to the requested user. It maps to HTTP 404.
type ConversationNotFoundError struct {
	ID ConversationID
}

func (e *ConversationNotFoundError) Error() string {
	return fmt.Sprintf("ai: conversation %q not found", e.ID)
}

// StatusCode allows web.Fail to render missing or unauthorized conversations as
// 404 Not Found without leaking ownership.
func (e *ConversationNotFoundError) StatusCode() int { return 404 }

func (e *ConversationNotFoundError) TraceSummary() (string, string) {
	return "ai.conversation_not_found", "ai conversation not found"
}

// UnsupportedAttachmentError is returned when a provider rejects an attachment
// kind (for example, remote URL attachments on Laravel Cloud). It maps to HTTP 422.
type UnsupportedAttachmentError struct {
	Provider string
	Message  string
}

func (e *UnsupportedAttachmentError) Error() string {
	return fmt.Sprintf("ai: provider %q: %s", e.Provider, e.Message)
}

// StatusCode allows web.Fail to render unsupported attachments as 422 Unprocessable Entity.
func (e *UnsupportedAttachmentError) StatusCode() int { return 422 }

func (e *UnsupportedAttachmentError) TraceSummary() (string, string) {
	return "ai.unsupported_attachment", "ai attachment is not supported by provider"
}

// isFailoverEligible reports whether err allows trying the next provider in a
// failover chain.
func isFailoverEligible(err error) bool {
	if err == nil {
		return false
	}
	var rate *RateLimitedError
	if errors.As(err, &rate) {
		return !rate.Permanent
	}
	var overloaded *OverloadedError
	if errors.As(err, &overloaded) {
		return true
	}
	var credits *InsufficientCreditsError
	if errors.As(err, &credits) {
		return true
	}
	var providerErr *ProviderError
	if errors.As(err, &providerErr) {
		if providerErr.Retryable {
			return true
		}
		if providerErr.Status == 408 || providerErr.Status == 429 || providerErr.Status >= 500 {
			return true
		}
	}

	return false
}
