package ai

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"iter"
	"strings"
	"sync"

	"go.laravel.com/broadcast"
	"go.laravel.com/str"
	"go.laravel.com/web"
)

// StreamEventKind identifies the type of incremental event emitted by [Stream].
type StreamEventKind string

const (
	StreamEventStart           StreamEventKind = "stream_start"
	StreamEventStepStart       StreamEventKind = "step_start"
	StreamEventTextStart       StreamEventKind = "text_start"
	StreamEventTextDelta       StreamEventKind = "text_delta"
	StreamEventTextEnd         StreamEventKind = "text_end"
	StreamEventReasoningStart  StreamEventKind = "reasoning_start"
	StreamEventReasoningDelta  StreamEventKind = "reasoning_delta"
	StreamEventReasoningEnd    StreamEventKind = "reasoning_end"
	StreamEventToolInputDelta  StreamEventKind = "tool_input_delta"
	StreamEventToolInputError  StreamEventKind = "tool_input_error"
	StreamEventToolCall        StreamEventKind = "tool_call"
	StreamEventToolProgress    StreamEventKind = "tool_progress"
	StreamEventToolResult      StreamEventKind = "tool_result"
	StreamEventApprovalRequest StreamEventKind = "tool_approval_request"
	StreamEventCitation        StreamEventKind = "citation"
	StreamEventStepFinish      StreamEventKind = "step_finish"
	StreamEventFinish          StreamEventKind = "stream_end"
)

// StreamEvent is one typed event yielded while consuming a [*Stream].
type StreamEvent[T any] struct {
	Kind             StreamEventKind   `json:"type"`
	InvocationID     string            `json:"invocation_id,omitzero"`
	Agent            string            `json:"agent,omitzero"`
	ConversationID   ConversationID    `json:"conversation_id,omitzero"`
	StepNumber       int               `json:"step_number,omitzero"`
	Provider         string            `json:"provider,omitzero"`
	Model            string            `json:"model,omitzero"`
	Delta            string            `json:"delta,omitzero"`
	CallID           string            `json:"call_id,omitzero"`
	ToolName         string            `json:"tool_name,omitzero"`
	Data             jsontext.Value    `json:"data,omitzero"`
	Error            string            `json:"error,omitzero"`
	ToolCall         *ToolCall         `json:"tool_call,omitzero"`
	ToolResult       *ToolResult       `json:"tool_result,omitzero"`
	Citation         *Citation         `json:"citation,omitzero"`
	Step             *Step             `json:"-"`
	PendingApprovals []PendingApproval `json:"pending_approvals,omitzero"`
	ApprovalToken    ApprovalToken     `json:"approval_token,omitzero"`
	Response         *Response[T]      `json:"-"`
}

// Stream is a lazy, single-consumption stream of [StreamEvent] values produced
// by [Pending.Stream]. Execution starts only when consumed via [Stream.Events],
// [Stream.Text], [Stream.Finish], [Stream.Response], [Stream.Vercel],
// [Stream.AGUI], or [Stream.Broadcast].
type Stream[T any] struct {
	ctx      context.Context
	cfg      runConfig
	schema   *Schema
	onFinish func(context.Context, *Response[T]) error
	onError  func(context.Context, error)
	onAbort  func(context.Context)
	threadID string
	runID    string

	mu       sync.Mutex
	consumed bool
}

func newStream[T any](ctx context.Context, cfg runConfig, schema *Schema) *Stream[T] {
	return &Stream[T]{
		ctx:    ctx,
		cfg:    cfg.clone(),
		schema: schema,
	}
}

// OnFinish registers a callback run once the stream finishes with the final
// typed [*Response].
func (s *Stream[T]) OnFinish(fn func(context.Context, *Response[T]) error) *Stream[T] {
	s.onFinish = fn
	return s
}

// OnError registers a callback run with the error if the stream fails, such as
// when the provider is overloaded partway through a response. It runs before
// the stream yields the error.
func (s *Stream[T]) OnError(fn func(context.Context, error)) *Stream[T] {
	s.onError = fn
	return s
}

// OnAbort registers a callback invoked if the consumer stops reading or the
// HTTP client disconnects before the stream finishes cleanly. The callback
// receives a non-canceled copy of the stream's application context so logging,
// database writes, and services remain usable.
func (s *Stream[T]) OnAbort(fn func(context.Context)) *Stream[T] {
	s.onAbort = fn
	return s
}

// Events returns a Go range iterator over live [StreamEvent]s. Breaking out of
// the range loop cancels the underlying provider request and stops further tool
// execution.
func (s *Stream[T]) Events() iter.Seq2[StreamEvent[T], error] {
	return func(yield func(StreamEvent[T], error) bool) {
		s.mu.Lock()
		if s.consumed {
			s.mu.Unlock()
			yield(StreamEvent[T]{}, fmt.Errorf("ai: stream already consumed"))
			return
		}
		s.consumed = true
		s.mu.Unlock()

		runCtx, cancel := context.WithCancel(s.ctx)
		defer cancel()

		var (
			aborted   bool
			finalResp *Response[T]
		)

		emit := func(ev StreamEvent[T]) bool {
			if runCtx.Err() != nil {
				aborted = true
				return false
			}
			if ev.Kind == StreamEventFinish && ev.Response != nil {
				finalResp = ev.Response
			}
			if !yield(ev, nil) {
				aborted = true
				cancel()
				return false
			}
			return true
		}

		resp, err := executeRun[T](runCtx, s.cfg, s.schema, emit)
		if aborted || s.ctx.Err() != nil {
			if s.onAbort != nil && finalResp == nil {
				s.onAbort(context.WithoutCancel(s.ctx))
			}
			if !aborted && err != nil {
				yield(StreamEvent[T]{}, err)
			}
			return
		}
		if err != nil {
			if s.onError != nil {
				s.onError(s.ctx, err)
			}
			yield(StreamEvent[T]{}, err)
			return
		}
		if finalResp == nil {
			finalResp = resp
		}
		if s.onFinish != nil && finalResp != nil {
			if hookErr := s.onFinish(s.ctx, finalResp); hookErr != nil {
				yield(StreamEvent[T]{}, hookErr)
			}
		}
	}
}

// Text yields only incremental text deltas from the stream.
func (s *Stream[T]) Text() iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		for ev, err := range s.Events() {
			if err != nil {
				yield("", err)
				return
			}
			if ev.Kind == StreamEventTextDelta && ev.Delta != "" {
				if !yield(ev.Delta, nil) {
					return
				}
			}
		}
	}
}

// Finish drains the stream and returns the final [*Response].
func (s *Stream[T]) Finish() (*Response[T], error) {
	var final *Response[T]
	for ev, err := range s.Events() {
		if err != nil {
			return nil, err
		}
		if ev.Kind == StreamEventFinish && ev.Response != nil {
			final = ev.Response
		}
	}
	if final == nil {
		return nil, ErrCancelled
	}
	return final, nil
}

// Response converts the stream into a Laravel SSE [*web.Response] using named
// events (`stream_start`, `text_delta`, `tool_call`, `tool_result`,
// `tool_approval_request`, `stream_end`, ...).
func (s *Stream[T]) Response() *web.Response {
	return web.EventStream{
		WithoutEndEvent: true,
		Stream: func(send func(web.Event) error) error {
			for ev, err := range s.Events() {
				if err != nil {
					_ = send(web.Event{
						Name: "error",
						Data: mustJSONString(map[string]any{"message": "An error occurred."}),
					})
					return nil
				}
				payload := laravelEventPayload(ev)
				if err := send(web.Event{Name: string(ev.Kind), Data: payload}); err != nil {
					return err
				}
			}
			return nil
		},
	}.Response()
}

// Vercel returns a [*web.Response] formatted according to the Vercel AI SDK UI
// Message Stream Protocol v1 (`x-vercel-ai-ui-message-stream: v1`), directly
// compatible with `useChat` and `useCompletion`.
func (s *Stream[T]) Vercel() *web.Response {
	res := web.EventStream{
		WithoutEndEvent: true,
		Stream: func(send func(web.Event) error) error {
			messageID := "msg-" + str.UUID7()
			textID := "text-" + str.UUID7()
			reasonID := "reason-" + str.UUID7()
			started := false
			startedTools := map[string]bool{}
			var (
				usage        Usage
				finishReason = FinishStop
			)

			sendPart := func(v any) error {
				return send(web.Event{OmitName: true, Data: mustJSONString(v)})
			}
			ensureToolInputStart := func(callID, toolName string) error {
				if callID == "" || startedTools[callID] {
					return nil
				}
				startedTools[callID] = true
				return sendPart(map[string]any{
					"type":       "tool-input-start",
					"toolCallId": callID,
					"toolName":   toolName,
				})
			}

			for ev, err := range s.Events() {
				if err != nil {
					_ = sendPart(map[string]any{"type": "error", "errorText": "An error occurred."})
					return nil
				}
				switch ev.Kind {
				case StreamEventStart:
					started = true
					if err := sendPart(map[string]any{"type": "start", "messageId": messageID}); err != nil {
						return err
					}
				case StreamEventStepStart:
					if err := sendPart(map[string]any{"type": "start-step"}); err != nil {
						return err
					}
				case StreamEventTextStart:
					if err := sendPart(map[string]any{"type": "text-start", "id": textID}); err != nil {
						return err
					}
				case StreamEventTextDelta:
					if err := sendPart(map[string]any{"type": "text-delta", "id": textID, "delta": ev.Delta}); err != nil {
						return err
					}
				case StreamEventTextEnd:
					if err := sendPart(map[string]any{"type": "text-end", "id": textID}); err != nil {
						return err
					}
				case StreamEventReasoningStart:
					if err := sendPart(map[string]any{"type": "reasoning-start", "id": reasonID}); err != nil {
						return err
					}
				case StreamEventReasoningDelta:
					if err := sendPart(map[string]any{"type": "reasoning-delta", "id": reasonID, "delta": ev.Delta}); err != nil {
						return err
					}
				case StreamEventReasoningEnd:
					if err := sendPart(map[string]any{"type": "reasoning-end", "id": reasonID}); err != nil {
						return err
					}
				case StreamEventToolInputDelta:
					if err := ensureToolInputStart(ev.CallID, ev.ToolName); err != nil {
						return err
					}
					if err := sendPart(map[string]any{
						"type":           "tool-input-delta",
						"toolCallId":     ev.CallID,
						"inputTextDelta": ev.Delta,
					}); err != nil {
						return err
					}
				case StreamEventToolInputError:
					if err := sendPart(map[string]any{
						"type":       "tool-input-error",
						"toolCallId": ev.CallID,
						"toolName":   ev.ToolName,
						"input":      ev.Data,
						"errorText":  ev.Error,
					}); err != nil {
						return err
					}
				case StreamEventToolCall:
					if ev.ToolCall != nil {
						if err := ensureToolInputStart(ev.ToolCall.ID, ev.ToolCall.Name); err != nil {
							return err
						}
						var input any
						_ = json.Unmarshal(ev.ToolCall.Arguments, &input)
						if err := sendPart(map[string]any{
							"type":       "tool-input-available",
							"toolCallId": ev.ToolCall.ID,
							"toolName":   ev.ToolCall.Name,
							"input":      input,
						}); err != nil {
							return err
						}
					}
				case StreamEventToolProgress:
					var output any
					_ = json.Unmarshal(ev.Data, &output)
					if err := sendPart(map[string]any{
						"type":        "tool-output-available",
						"toolCallId":  ev.CallID,
						"output":      output,
						"preliminary": true,
					}); err != nil {
						return err
					}
				case StreamEventToolResult:
					if ev.ToolResult != nil {
						var output any
						_ = json.Unmarshal(ev.ToolResult.Output, &output)
						if ev.ToolResult.IsError {
							if err := sendPart(map[string]any{
								"type":       "tool-output-error",
								"toolCallId": ev.ToolResult.CallID,
								"errorText":  string(ev.ToolResult.Output),
							}); err != nil {
								return err
							}
						} else {
							if err := sendPart(map[string]any{
								"type":       "tool-output-available",
								"toolCallId": ev.ToolResult.CallID,
								"output":     output,
							}); err != nil {
								return err
							}
						}
					}
				case StreamEventApprovalRequest:
					for _, ap := range ev.PendingApprovals {
						if err := sendPart(map[string]any{
							"type":       "tool-approval-request",
							"toolCallId": ap.CallID,
							"approvalId": ap.CallID,
							"reason":     ap.Message,
						}); err != nil {
							return err
						}
					}
				case StreamEventCitation:
					if ev.Citation != nil {
						if err := sendPart(map[string]any{
							"type":     "source-url",
							"sourceId": ev.Citation.URL,
							"url":      ev.Citation.URL,
							"title":    ev.Citation.Title,
						}); err != nil {
							return err
						}
					}
				case StreamEventStepFinish:
					if err := sendPart(map[string]any{"type": "finish-step"}); err != nil {
						return err
					}
				case StreamEventFinish:
					if ev.Response != nil {
						usage = ev.Response.Usage
						finishReason = ev.Response.FinishReason
					}
				}
			}

			if started {
				if err := sendPart(map[string]any{
					"type":         "finish",
					"finishReason": vercelFinishReason(finishReason),
					"messageMetadata": map[string]any{
						"usage": map[string]any{
							"inputTokens":       usage.InputTokens,
							"outputTokens":      usage.OutputTokens,
							"totalTokens":       usage.TotalTokens(),
							"reasoningTokens":   usage.ReasoningTokens,
							"cachedInputTokens": usage.CacheReadTokens,
						},
					},
				}); err != nil {
					return err
				}
			}
			return send(web.Event{OmitName: true, Data: "[DONE]"})
		},
	}.Response()
	return res.WithHeader("x-vercel-ai-ui-message-stream", "v1")
}

// ThreadID sets the threadId that [Stream.AGUI] reports, usually the one the
// client sent. It defaults to the conversation ID, or a random ID when the run
// has no stored conversation.
func (s *Stream[T]) ThreadID(id string) *Stream[T] {
	s.threadID = id
	return s
}

// RunID sets the runId that [Stream.AGUI] reports, usually the one the client
// sent. It defaults to the invocation ID.
func (s *Stream[T]) RunID(id string) *Stream[T] {
	s.runID = id
	return s
}

// AGUI returns a [*web.Response] formatted according to the AG-UI protocol
// (`RUN_STARTED`, `TEXT_MESSAGE_START`, `TEXT_MESSAGE_CONTENT`,
// `TEXT_MESSAGE_END`, `TOOL_CALL_START`, `TOOL_CALL_ARGS`, `TOOL_CALL_END`,
// `TOOL_CALL_RESULT`, `RUN_FINISHED`).
func (s *Stream[T]) AGUI() *web.Response {
	return web.EventStream{
		WithoutEndEvent: true,
		Stream: func(send func(web.Event) error) error {
			var threadID, runID string
			msgID := "msg-" + str.UUID7()
			streamedCalls := map[string]bool{}

			sendFrame := func(v any) error {
				return send(web.Event{OmitName: true, Data: mustJSONString(v)})
			}

			for ev, err := range s.Events() {
				if err != nil {
					_ = sendFrame(map[string]any{"type": "RUN_ERROR", "message": "An error occurred."})
					return nil
				}
				switch ev.Kind {
				case StreamEventStart:
					threadID = cmp.Or(s.threadID, string(ev.ConversationID), "thread-"+str.UUID7())
					runID = cmp.Or(s.runID, ev.InvocationID)
					if err := sendFrame(map[string]any{"type": "RUN_STARTED", "threadId": threadID, "runId": runID}); err != nil {
						return err
					}
				case StreamEventTextStart:
					if err := sendFrame(map[string]any{"type": "TEXT_MESSAGE_START", "messageId": msgID, "role": "assistant"}); err != nil {
						return err
					}
				case StreamEventTextDelta:
					if err := sendFrame(map[string]any{"type": "TEXT_MESSAGE_CONTENT", "messageId": msgID, "delta": ev.Delta}); err != nil {
						return err
					}
				case StreamEventTextEnd:
					if err := sendFrame(map[string]any{"type": "TEXT_MESSAGE_END", "messageId": msgID}); err != nil {
						return err
					}
				case StreamEventToolInputDelta:
					if !streamedCalls[ev.CallID] {
						streamedCalls[ev.CallID] = true
						if err := sendFrame(map[string]any{
							"type":            "TOOL_CALL_START",
							"toolCallId":      ev.CallID,
							"toolCallName":    ev.ToolName,
							"parentMessageId": msgID,
						}); err != nil {
							return err
						}
					}
					if err := sendFrame(map[string]any{
						"type":       "TOOL_CALL_ARGS",
						"toolCallId": ev.CallID,
						"delta":      ev.Delta,
					}); err != nil {
						return err
					}
				case StreamEventToolInputError:
					delete(streamedCalls, ev.CallID)
					if err := sendFrame(map[string]any{"type": "TOOL_CALL_END", "toolCallId": ev.CallID}); err != nil {
						return err
					}
					if err := sendFrame(map[string]any{
						"type":       "TOOL_CALL_RESULT",
						"messageId":  "tool-" + ev.CallID,
						"toolCallId": ev.CallID,
						"content":    ev.Error,
						"role":       "tool",
					}); err != nil {
						return err
					}
				case StreamEventToolCall:
					if ev.ToolCall != nil {
						if !streamedCalls[ev.ToolCall.ID] {
							if err := sendFrame(map[string]any{
								"type":            "TOOL_CALL_START",
								"toolCallId":      ev.ToolCall.ID,
								"toolCallName":    ev.ToolCall.Name,
								"parentMessageId": msgID,
							}); err != nil {
								return err
							}
							if err := sendFrame(map[string]any{
								"type":       "TOOL_CALL_ARGS",
								"toolCallId": ev.ToolCall.ID,
								"delta":      string(ev.ToolCall.Arguments),
							}); err != nil {
								return err
							}
						}
						delete(streamedCalls, ev.ToolCall.ID)
						if err := sendFrame(map[string]any{"type": "TOOL_CALL_END", "toolCallId": ev.ToolCall.ID}); err != nil {
							return err
						}
					}
				case StreamEventToolProgress:
					var data any
					_ = json.Unmarshal(ev.Data, &data)
					if err := sendFrame(map[string]any{
						"type": "CUSTOM",
						"name": "tool_progress",
						"value": map[string]any{
							"toolCallId": ev.CallID,
							"toolName":   ev.ToolName,
							"data":       data,
						},
					}); err != nil {
						return err
					}
				case StreamEventToolResult:
					if ev.ToolResult != nil {
						if err := sendFrame(map[string]any{
							"type":       "TOOL_CALL_RESULT",
							"messageId":  "tool-" + ev.ToolResult.CallID,
							"toolCallId": ev.ToolResult.CallID,
							"content":    string(ev.ToolResult.Output),
							"role":       "tool",
						}); err != nil {
							return err
						}
					}
				case StreamEventFinish:
					if err := sendFrame(map[string]any{"type": "RUN_FINISHED", "threadId": threadID, "runId": runID}); err != nil {
						return err
					}
				}
			}
			return nil
		},
	}.Response()
}

// Broadcast consumes the stream and broadcasts each event to one or more
// Laravel broadcasting channels (for real-time WebSocket / Reverb clients),
// returning the final [*Response].
func (s *Stream[T]) Broadcast(ctx context.Context, channels ...broadcast.Channel) (*Response[T], error) {
	var final *Response[T]
	for ev, err := range s.Events() {
		if err != nil {
			return nil, err
		}
		if ev.Kind == StreamEventFinish && ev.Response != nil {
			final = ev.Response
		}
		if len(channels) > 0 {
			var payload map[string]any
			_ = json.Unmarshal([]byte(laravelEventPayload(ev)), &payload)
			for _, ch := range channels {
				if bErr := broadcast.SendNow(ctx, ch, "ai."+string(ev.Kind), payload); bErr != nil {
					return nil, bErr
				}
			}
		}
	}
	if final == nil {
		return nil, ErrCancelled
	}
	return final, nil
}

func laravelEventPayload[T any](ev StreamEvent[T]) string {
	switch ev.Kind {
	case StreamEventFinish:
		if ev.Response != nil {
			m := map[string]any{
				"type":          ev.Kind,
				"invocation_id": ev.InvocationID,
				"text":          ev.Response.Text,
				"output":        ev.Response.Output,
				"usage":         ev.Response.Usage,
				"finish_reason": ev.Response.FinishReason,
				"stopped_by":    ev.Response.StoppedBy,
				"provider":      ev.Response.Provider,
				"model":         ev.Response.Model,
			}
			if ev.Response.ConversationID != "" {
				m["conversation_id"] = ev.Response.ConversationID
			} else if !ev.Response.ApprovalToken.IsZero() {
				m["approval_token"] = ev.Response.ApprovalToken.Data
			}
			if len(ev.Response.PendingApprovals) > 0 {
				m["pending_approvals"] = ev.Response.PendingApprovals
			}
			if len(ev.Response.ToolResults) > 0 {
				m["tool_results"] = ev.Response.ToolResults
			}
			return mustJSONString(m)
		}
	case StreamEventStepFinish:
		if ev.Step != nil {
			return mustJSONString(map[string]any{
				"type":          ev.Kind,
				"invocation_id": ev.InvocationID,
				"step_number":   ev.Step.Number,
				"provider":      ev.Step.Provider,
				"model":         ev.Step.Model,
				"usage":         ev.Step.Usage,
				"finish_reason": ev.Step.FinishReason,
			})
		}
	}
	return mustJSONString(ev)
}

func vercelFinishReason(r FinishReason) string {
	switch r {
	case FinishStop:
		return "stop"
	case FinishToolCalls:
		return "tool-calls"
	case FinishLength:
		return "length"
	case FinishContentFilter:
		return "content-filter"
	case FinishError:
		return "error"
	default:
		return "other"
	}
}

func mustJSONString(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return strings.TrimSpace(string(b))
}
