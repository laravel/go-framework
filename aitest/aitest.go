// Package aitest installs a deterministic AI fake on a test application so
// prompts, agents, multi-step tool loops, structured outputs, approvals, and
// streams can be tested without network calls.
//
//	func TestSummarizer(t *testing.T) {
//		client := laraveltest.New(t, bootstrap.Options())
//		fake := aitest.New(client)
//		fake.Respond(aitest.Text("Short summary."))
//
//		res, err := ai.Prompt("Summarize this article").Run(client.Context())
//		if err != nil {
//			t.Fatal(err)
//		}
//		fake.AssertPromptedCount(1)
//	}
package aitest

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"iter"
	"strings"
	"sync"
	"testing"

	"go.laravel.com/ai"
	"go.laravel.com/internal/fake"
	"go.laravel.com/str"
)

// RecordedRequest captures a single model step sent through the [Fake].
type RecordedRequest struct {
	Agent    string
	Provider string
	Request  ai.TextRequest
}

// LastUserText returns the text of the last user message in the request.
func (r RecordedRequest) LastUserText() string {
	for i := len(r.Request.Messages) - 1; i >= 0; i-- {
		if r.Request.Messages[i].Role == ai.RoleUser {
			return r.Request.Messages[i].Text()
		}
	}
	return ""
}

// Reply describes one scripted model turn returned by a [Fake].
type Reply struct {
	Text         string
	Reasoning    string
	ToolCalls    []ai.ToolCall
	Citations    []ai.Citation
	Usage        ai.Usage
	FinishReason ai.FinishReason
	Model        string
	ResponseID   string
	Err          error
	ChunkSize    int
}

// Text builds a plain text [Reply].
func Text(text string) Reply {
	return Reply{
		Text:         text,
		FinishReason: ai.FinishStop,
		Usage:        ai.Usage{InputTokens: 10, OutputTokens: 5},
	}
}

// Structured marshals v into a JSON [Reply] for structured-output prompts.
func Structured(v any) Reply {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("aitest.Structured: %v", err))
	}
	return Reply{
		Text:         string(raw),
		FinishReason: ai.FinishStop,
		Usage:        ai.Usage{InputTokens: 15, OutputTokens: 12},
	}
}

// Call builds a [Reply] that asks the step loop to invoke toolName with args.
func Call(toolName string, args any) Reply {
	return Reply{
		FinishReason: ai.FinishToolCalls,
		Usage:        ai.Usage{InputTokens: 12, OutputTokens: 8},
	}.Call(toolName, args)
}

// Fail builds a [Reply] that fails the step with err.
func Fail(err error) Reply {
	return Reply{Err: err}
}

// RateLimited builds a retryable [*ai.RateLimitedError] reply.
func RateLimited() Reply {
	return Fail(&ai.RateLimitedError{Provider: "fake", Message: "rate limited"})
}

// Overloaded builds a retryable [*ai.OverloadedError] reply.
func Overloaded() Reply {
	return Fail(&ai.OverloadedError{Provider: "fake", Status: 529, Message: "overloaded"})
}

// InsufficientCredits builds an [*ai.InsufficientCreditsError] reply.
func InsufficientCredits() Reply {
	return Fail(&ai.InsufficientCreditsError{Provider: "fake", Message: "insufficient credits"})
}

// Call appends another tool call to this [Reply].
func (r Reply) Call(toolName string, args any) Reply {
	var raw jsontext.Value
	switch v := args.(type) {
	case nil:
		raw = jsontext.Value("{}")
	case string:
		raw = jsontext.Value(v)
	case jsontext.Value:
		raw = v
	default:
		b, err := json.Marshal(v)
		if err != nil {
			panic(fmt.Sprintf("aitest.Call(%q): %v", toolName, err))
		}
		raw = jsontext.Value(b)
	}
	r.ToolCalls = append(append([]ai.ToolCall(nil), r.ToolCalls...), ai.ToolCall{
		ID:        "call_" + str.UUID7(),
		Name:      toolName,
		Arguments: raw,
	})
	r.FinishReason = ai.FinishToolCalls
	return r
}

// CallWithID appends a tool call with an explicit call ID.
func (r Reply) CallWithID(id, toolName string, args any) Reply {
	out := r.Call(toolName, args)
	out.ToolCalls[len(out.ToolCalls)-1].ID = id
	return out
}

// WithText sets text content alongside tool calls or reasoning.
func (r Reply) WithText(text string) Reply {
	r.Text = text
	return r
}

// WithReasoning sets reasoning/thinking text on the reply.
func (r Reply) WithReasoning(reasoning string) Reply {
	r.Reasoning = reasoning
	return r
}

// WithUsage overrides token usage reported by this reply.
func (r Reply) WithUsage(usage ai.Usage) Reply {
	r.Usage = usage
	return r
}

// WithCitation appends a citation to the reply.
func (r Reply) WithCitation(title, url string) Reply {
	r.Citations = append(append([]ai.Citation(nil), r.Citations...), ai.Citation{Title: title, URL: url})
	return r
}

// WithFinishReason overrides the finish reason reported by this reply.
func (r Reply) WithFinishReason(reason ai.FinishReason) Reply {
	r.FinishReason = reason
	return r
}

// WithChunkSize splits streaming text into chunks of n bytes (default 8).
func (r Reply) WithChunkSize(n int) Reply {
	r.ChunkSize = n
	return r
}

// Responder dynamically produces a [Reply] from a [RecordedRequest].
type Responder func(req RecordedRequest) (Reply, error)

type recordedToolCall struct {
	agent string
	tool  string
}

// Fake intercepts AI model steps on a test application, returning scripted
// responses and recording every request for assertions.
type Fake struct {
	t testing.TB

	mu             sync.Mutex
	requests       []RecordedRequest
	toolCalls      []recordedToolCall
	queue          []Reply
	agentQueues    map[string][]Reply
	providerQueues map[string][]Reply
	responder      Responder
	preventStray   bool
}

// New installs a [Fake] on the application tested by client and returns it.
func New(client interface{ Context() context.Context }) *Fake {
	f := &Fake{
		agentQueues:    map[string][]Reply{},
		providerQueues: map[string][]Reply{},
	}
	f.t = fake.Install(client, "aitest.New", "keep the fake that call returned, and assert on it", func(app interface{ AI() *ai.Registry }) bool {
		return app.AI().Fake(f)
	})
	return f
}

// Respond queues one or more scripted replies returned in order for any agent.
func (f *Fake) Respond(replies ...Reply) *Fake {
	f.mu.Lock()
	f.queue = append(f.queue, replies...)
	f.mu.Unlock()
	return f
}

// For queues scripted replies scoped to a specific agent name.
func (f *Fake) For(agentName string, replies ...Reply) *Fake {
	f.mu.Lock()
	f.agentQueues[agentName] = append(f.agentQueues[agentName], replies...)
	f.mu.Unlock()
	return f
}

// ForAgent queues scripted replies scoped to def's agent name.
func ForAgent[T any](f *Fake, def ai.Definition[T], replies ...Reply) *Fake {
	return f.For(def.Name(), replies...)
}

// ForProvider queues scripted replies scoped to a specific provider name
// (useful when testing failover chains).
func (f *Fake) ForProvider(providerName string, replies ...Reply) *Fake {
	f.mu.Lock()
	f.providerQueues[providerName] = append(f.providerQueues[providerName], replies...)
	f.mu.Unlock()
	return f
}

// RespondFunc registers a dynamic callback for requests that do not match a
// queued reply.
func (f *Fake) RespondFunc(fn Responder) *Fake {
	f.mu.Lock()
	f.responder = fn
	f.mu.Unlock()
	return f
}

// PreventStrayPrompts causes any unscripted prompt to return an error instead
// of falling through or synthesizing a default reply.
func (f *Fake) PreventStrayPrompts() *Fake {
	f.mu.Lock()
	f.preventStray = true
	f.mu.Unlock()
	return f
}

// Requests returns a copy of all recorded requests in chronological order.
func (f *Fake) Requests() []RecordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]RecordedRequest, len(f.requests))
	copy(out, f.requests)
	return out
}

func (f *Fake) nextReply(rec RecordedRequest) (Reply, bool, error) {
	f.mu.Lock()
	f.requests = append(f.requests, rec)

	if q := f.providerQueues[rec.Provider]; len(q) > 0 {
		reply := q[0]
		f.providerQueues[rec.Provider] = q[1:]
		f.mu.Unlock()
		return reply, true, reply.Err
	}
	if q := f.agentQueues[rec.Agent]; len(q) > 0 {
		reply := q[0]
		f.agentQueues[rec.Agent] = q[1:]
		f.mu.Unlock()
		return reply, true, reply.Err
	}
	if len(f.queue) > 0 {
		reply := f.queue[0]
		f.queue = f.queue[1:]
		f.mu.Unlock()
		return reply, true, reply.Err
	}
	responder := f.responder
	prevent := f.preventStray
	f.mu.Unlock()

	if responder != nil {
		reply, err := responder(rec)
		if err != nil {
			return Reply{}, true, err
		}
		return reply, true, reply.Err
	}
	if prevent {
		return Reply{}, true, fmt.Errorf("aitest: unexpected prompt to agent %q (provider %q): %q", rec.Agent, rec.Provider, rec.LastUserText())
	}

	return Text("Fake response."), true, nil
}

// GenerateText implements [ai.FakeHook].
func (f *Fake) GenerateText(_ context.Context, agentName string, providerName string, req ai.TextRequest) (ai.TextStep, bool, error) {
	reply, handled, err := f.nextReply(RecordedRequest{
		Agent:    agentName,
		Provider: providerName,
		Request:  req,
	})
	if err != nil {
		return ai.TextStep{}, handled, err
	}
	model := reply.Model
	if model == "" {
		model = req.Model
	}
	id := reply.ResponseID
	if id == "" {
		id = "resp_" + str.UUID7()
	}
	fr := reply.FinishReason
	if fr == "" {
		if len(reply.ToolCalls) > 0 {
			fr = ai.FinishToolCalls
		} else {
			fr = ai.FinishStop
		}
	}
	return ai.TextStep{
		Text:         reply.Text,
		Reasoning:    reply.Reasoning,
		ToolCalls:    reply.ToolCalls,
		Citations:    reply.Citations,
		Usage:        reply.Usage,
		FinishReason: fr,
		ResponseID:   id,
		Model:        model,
		Provider:     providerName,
	}, handled, nil
}

// StreamText implements [ai.FakeHook].
func (f *Fake) StreamText(_ context.Context, agentName string, providerName string, req ai.TextRequest) (iter.Seq2[ai.StreamChunk, error], bool) {
	reply, handled, err := f.nextReply(RecordedRequest{
		Agent:    agentName,
		Provider: providerName,
		Request:  req,
	})
	if !handled {
		return nil, false
	}

	return func(yield func(ai.StreamChunk, error) bool) {
		if err != nil {
			yield(ai.StreamChunk{}, err)
			return
		}
		chunkSize := reply.ChunkSize
		if chunkSize <= 0 {
			chunkSize = 8
		}
		if reply.Reasoning != "" {
			for _, part := range splitChunks(reply.Reasoning, chunkSize) {
				if !yield(ai.StreamChunk{Kind: ai.ChunkReasoningDelta, Delta: part}, nil) {
					return
				}
			}
		}
		if reply.Text != "" {
			for _, part := range splitChunks(reply.Text, chunkSize) {
				if !yield(ai.StreamChunk{Kind: ai.ChunkTextDelta, Delta: part}, nil) {
					return
				}
			}
		}
		for _, tc := range reply.ToolCalls {
			c := tc
			if !yield(ai.StreamChunk{
				Kind:     ai.ChunkToolCallDelta,
				CallID:   c.ID,
				ToolName: c.Name,
				Delta:    string(c.Arguments),
			}, nil) {
				return
			}
			if !yield(ai.StreamChunk{Kind: ai.ChunkToolCall, ToolCall: &c}, nil) {
				return
			}
		}
		for _, cit := range reply.Citations {
			c := cit
			if !yield(ai.StreamChunk{Kind: ai.ChunkCitation, Citation: &c}, nil) {
				return
			}
		}
		u := reply.Usage
		if !yield(ai.StreamChunk{Kind: ai.ChunkUsage, Usage: &u}, nil) {
			return
		}
		model := reply.Model
		if model == "" {
			model = req.Model
		}
		id := reply.ResponseID
		if id == "" {
			id = "resp_" + str.UUID7()
		}
		fr := reply.FinishReason
		if fr == "" {
			if len(reply.ToolCalls) > 0 {
				fr = ai.FinishToolCalls
			} else {
				fr = ai.FinishStop
			}
		}
		yield(ai.StreamChunk{
			Kind:         ai.ChunkFinish,
			FinishReason: fr,
			ResponseID:   id,
			Model:        model,
		}, nil)
	}, true
}

func splitChunks(s string, size int) []string {
	if size <= 0 || len(s) <= size {
		return []string{s}
	}
	var out []string
	runes := []rune(s)
	for i := 0; i < len(runes); i += size {
		end := min(i+size, len(runes))
		out = append(out, string(runes[i:end]))
	}
	return out
}

// AssertPrompted fails the test if no recorded request matches predicate.
func (f *Fake) AssertPrompted(predicate func(r RecordedRequest) bool) {
	f.t.Helper()
	reqs := f.Requests()
	for _, r := range reqs {
		if predicate == nil || predicate(r) {
			return
		}
	}
	f.t.Errorf("expected an AI prompt matching predicate, but none of %d recorded request(s) matched", len(reqs))
}

// AssertPromptedText fails the test if no recorded request's last user message
// contains substr.
func (f *Fake) AssertPromptedText(substr string) {
	f.t.Helper()
	f.AssertPrompted(func(r RecordedRequest) bool {
		return strings.Contains(r.LastUserText(), substr)
	})
}

// AssertNotPrompted fails the test if any recorded request matches predicate.
func (f *Fake) AssertNotPrompted(predicate func(r RecordedRequest) bool) {
	f.t.Helper()
	for _, r := range f.Requests() {
		if predicate == nil || predicate(r) {
			f.t.Errorf("unexpected AI prompt recorded for agent %q (provider %q): %q", r.Agent, r.Provider, r.LastUserText())
			return
		}
	}
}

// AssertPromptedCount fails the test if the total number of recorded model
// steps differs from want.
func (f *Fake) AssertPromptedCount(want int) {
	f.t.Helper()
	got := len(f.Requests())
	if got != want {
		f.t.Errorf("recorded %d AI prompt(s), want %d", got, want)
	}
}

// AssertNothingPrompted fails the test if any model step was recorded.
func (f *Fake) AssertNothingPrompted() {
	f.t.Helper()
	f.AssertPromptedCount(0)
}

// RecordToolCall records a local tool invocation for [Fake.AssertToolCalled].
func (f *Fake) RecordToolCall(agentName, toolName string) {
	f.mu.Lock()
	f.toolCalls = append(f.toolCalls, recordedToolCall{agent: agentName, tool: toolName})
	f.mu.Unlock()
}

// AssertToolCalled fails the test unless a local tool named toolName was invoked.
func (f *Fake) AssertToolCalled(toolName string) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, tc := range f.toolCalls {
		if tc.tool == toolName {
			return
		}
	}
	f.t.Errorf("expected tool %q to be called, but it was not invoked", toolName)
}

// AssertAgentToolCalled fails the test unless agentName invoked toolName.
func (f *Fake) AssertAgentToolCalled(agentName, toolName string) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, tc := range f.toolCalls {
		if tc.agent == agentName && tc.tool == toolName {
			return
		}
	}
	f.t.Errorf("expected agent %q to call tool %q, but it was not invoked", agentName, toolName)
}
