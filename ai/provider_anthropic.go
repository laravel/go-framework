package ai

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"iter"
	"maps"
	"net/http"
	"slices"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/httpclient"
)

type anthropicProvider struct {
	name          string
	cfg           config.AIAnthropic
	client        *http.Client
	useBearerAuth bool
	extraHeaders  map[string]string
}

func newAnthropicProvider(name string, cfg config.AIAnthropic, client *http.Client) *anthropicProvider {
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.anthropic.com"
	}
	if cfg.Version == "" {
		cfg.Version = "2023-06-01"
	}
	if cfg.DefaultModel == "" {
		cfg.DefaultModel = "claude-sonnet-5-5"
	}
	if cfg.CheapestModel == "" {
		cfg.CheapestModel = "claude-haiku-5-5"
	}
	if cfg.SmartestModel == "" {
		cfg.SmartestModel = "claude-fable-5-2"
	}
	return &anthropicProvider{
		name:         name,
		cfg:          cfg,
		client:       client,
		extraHeaders: maps.Clone(cfg.Headers),
	}
}

func (p *anthropicProvider) Name() string { return p.name }

func (p *anthropicProvider) DefaultModel(model Model) string {
	return model.selectTier(p.cfg.CheapestModel, p.cfg.DefaultModel, p.cfg.SmartestModel)
}

func (p *anthropicProvider) endpoint() string {
	base := trimTrailingSlash(p.cfg.BaseURL)
	if strings.HasSuffix(base, "/v1") {
		return base + "/messages"
	}
	return base + "/v1/messages"
}

func (p *anthropicProvider) headers(req TextRequest) (map[string]string, error) {
	if p.cfg.APIKey == "" {
		return nil, fmt.Errorf("ai: provider %q has no API key configured", p.name)
	}
	h := map[string]string{
		"anthropic-version": p.cfg.Version,
	}
	if p.useBearerAuth {
		h["Authorization"] = "Bearer " + p.cfg.APIKey
	} else {
		h["x-api-key"] = p.cfg.APIKey
	}
	maps.Copy(h, p.extraHeaders)
	maps.Copy(h, req.Headers)
	return h, nil
}

func (p *anthropicProvider) buildBody(req TextRequest, stream bool) map[string]any {
	maxTokens := 4096
	if req.MaxOutputTokens != nil && *req.MaxOutputTokens > 0 {
		maxTokens = *req.MaxOutputTokens
	}

	body := map[string]any{
		"model":      req.Model,
		"max_tokens": maxTokens,
		"messages":   encodeAnthropicMessages(p.name, req.Messages),
	}
	if stream {
		body["stream"] = true
	}

	var sysParts []string
	if req.Instructions != "" {
		sysParts = append(sysParts, req.Instructions)
	}
	for _, msg := range req.Messages {
		if msg.Role == RoleSystem {
			if t := msg.Text(); t != "" {
				sysParts = append(sysParts, t)
			}
		}
	}
	if len(sysParts) > 0 {
		systemText := strings.Join(sysParts, "\n\n")
		if req.CacheInstructions {
			body["system"] = []map[string]any{{
				"type":          "text",
				"text":          systemText,
				"cache_control": map[string]any{"type": "ephemeral"},
			}}
		} else {
			body["system"] = systemText
		}
	}

	if req.Temperature != nil && anthropicSupportsSampling(req.Model, req.Reasoning) {
		body["temperature"] = *req.Temperature
	}
	if req.TopP != nil && anthropicSupportsSampling(req.Model, req.Reasoning) {
		body["top_p"] = *req.TopP
	}
	if len(req.StopSequences) > 0 {
		body["stop_sequences"] = req.StopSequences
	}

	if len(req.Tools) > 0 && !(req.ToolChoice.Kind == "none" && !messagesHaveToolHistory(req.Messages)) {
		tools := encodeAnthropicTools(req.Tools)
		if req.CacheToolDefinitions && len(tools) > 0 {
			tools[len(tools)-1]["cache_control"] = map[string]any{"type": "ephemeral"}
		}
		if len(tools) > 0 {
			body["tools"] = tools
		}
		if tc := encodeAnthropicToolChoice(req.ToolChoice); tc != nil {
			body["tool_choice"] = tc
		}
	}

	outputConfig := map[string]any{}
	if req.Reasoning != "" && req.Reasoning != ReasoningNone {
		thinking, effort := encodeAnthropicReasoning(req.Model, req.Reasoning)
		if thinking != nil {
			if budget, ok := thinking["budget_tokens"].(int); ok && maxTokens <= budget {
				body["max_tokens"] = budget + 1024
			}
			body["thinking"] = thinking
		}
		if effort != "" {
			outputConfig["effort"] = effort
		}
	}

	if req.OutputSchema != nil && len(req.OutputSchema.Raw) > 0 {
		schema := cloneMap(req.OutputSchema.Raw)
		normalizeStrictNode(schema)
		outputConfig["format"] = map[string]any{
			"type":   "json_schema",
			"schema": stripAnthropicOutputSchemaConstraints(schema),
		}
	}
	if len(outputConfig) > 0 {
		body["output_config"] = outputConfig
	}

	for k, v := range req.ProviderOptions {
		if k != "anthropic" && k != "openai" && k != "gemini" {
			body[k] = v
		}
	}
	if sub, ok := req.ProviderOptions["anthropic"].(map[string]any); ok {
		maps.Copy(body, sub)
	}

	return body
}

func (p *anthropicProvider) GenerateText(ctx context.Context, req TextRequest) (TextStep, error) {
	headers, err := p.headers(req)
	if err != nil {
		return TextStep{}, err
	}
	raw, err := doJSONRequest(ctx, p.client, p.name, p.endpoint(), headers, p.buildBody(req, false), req.Timeout)
	if err != nil {
		return TextStep{}, err
	}

	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return TextStep{}, &ProviderError{Provider: p.name, Message: fmt.Sprintf("decoding response: %v", err), Err: err}
	}

	return parseAnthropicResponse(p.name, req.Model, parsed, raw), nil
}

func (p *anthropicProvider) StreamText(ctx context.Context, req TextRequest) iter.Seq2[StreamChunk, error] {
	return func(yield func(StreamChunk, error) bool) {
		headers, err := p.headers(req)
		if err != nil {
			yield(StreamChunk{}, err)
			return
		}
		res, cancel, err := openSSERequest(ctx, p.client, p.name, p.endpoint(), headers, p.buildBody(req, true), req.Timeout)
		if err != nil {
			yield(StreamChunk{}, err)
			return
		}
		defer res.Body.Close()
		defer cancel()

		blocks := map[int]*anthropicStreamedBlock{}
		seenCitationURLs := map[string]bool{}
		var (
			responseID   string
			model        = req.Model
			usage        = map[string]any{}
			finishReason = FinishStop
			finished     bool
			// A later fallback block changes these, so they are yielded once the message ends.
			replay    []map[string]any
			toolCalls []ToolCall
		)

		for ev, sseErr := range httpclient.Events(res.Body) {
			if sseErr != nil {
				yield(StreamChunk{}, &ProviderError{Provider: p.name, Message: sseErr.Error(), Retryable: errors.Is(sseErr, errTimedOut), Err: sseErr})
				return
			}
			data := strings.TrimSpace(ev.Data)
			if data == "" || data == "[DONE]" {
				continue
			}

			var payload map[string]any
			if err := json.Unmarshal([]byte(data), &payload); err != nil {
				yield(StreamChunk{}, &ProviderError{Provider: p.name, Message: fmt.Sprintf("invalid Anthropic SSE JSON: %v", err), Err: err})
				return
			}

			evType := stringField(payload, "type")
			if evType == "message_stop" {
				finished = true
				break
			}

			switch evType {
			case "error":
				errObj := mapField(payload, "error")
				yield(StreamChunk{}, classifyAnthropicSSEError(p.name, headers, errObj))
				return

			case "message_start":
				msgObj := mapField(payload, "message")
				if id := stringField(msgObj, "id"); id != "" {
					responseID = id
				}
				if m := stringField(msgObj, "model"); m != "" {
					model = m
				}
				mergeAnthropicUsage(usage, mapField(msgObj, "usage"))

			case "content_block_start":
				idx := int(uint64Field(payload, "index"))
				cb := mapField(payload, "content_block")
				if cb != nil {
					blocks[idx] = &anthropicStreamedBlock{content: cb}
				}

			case "content_block_delta":
				idx := int(uint64Field(payload, "index"))
				st := blocks[idx]
				delta := mapField(payload, "delta")
				deltaType := stringField(delta, "type")
				switch deltaType {
				case "text_delta":
					if t := stringField(delta, "text"); t != "" {
						if st != nil {
							st.text.WriteString(t)
						}
						if !yield(StreamChunk{Kind: ChunkTextDelta, Delta: t}, nil) {
							return
						}
					}
				case "thinking_delta":
					if t := stringField(delta, "thinking"); t != "" {
						if st != nil {
							st.text.WriteString(t)
						}
						if !yield(StreamChunk{Kind: ChunkReasoningDelta, Delta: t}, nil) {
							return
						}
					}
				case "signature_delta":
					if st != nil {
						st.signature += stringField(delta, "signature")
					}
				case "input_json_delta":
					partial := stringField(delta, "partial_json")
					if st != nil {
						st.inputJSON.WriteString(partial)
						if !yield(StreamChunk{
							Kind:     ChunkToolCallDelta,
							CallID:   stringField(st.content, "id"),
							ToolName: stringField(st.content, "name"),
							Delta:    partial,
						}, nil) {
							return
						}
					}
				case "citations_delta":
					if cObj := mapField(delta, "citation"); cObj != nil {
						if st != nil {
							st.content["citations"] = append(sliceField(st.content, "citations"), cObj)
						}
						if u := stringField(cObj, "url"); u != "" && !seenCitationURLs[u] {
							seenCitationURLs[u] = true
							cit := Citation{Title: stringField(cObj, "title"), URL: u}
							if !yield(StreamChunk{Kind: ChunkCitation, Citation: &cit}, nil) {
								return
							}
						}
					}
				}

			case "content_block_stop":
				idx := int(uint64Field(payload, "index"))
				st := blocks[idx]
				if st == nil {
					continue
				}
				block := st.finish()
				switch stringField(block, "type") {
				case "tool_use":
					rawArgs := strings.TrimSpace(st.inputJSON.String())
					if rawArgs == "" {
						rawArgs = "{}"
					}
					toolCalls = append(toolCalls, ToolCall{
						ID:        stringField(block, "id"),
						Name:      stringField(block, "name"),
						Arguments: jsontext.Value(rawArgs),
					})
				case "fallback":
					replay = dropDeclinedAnthropicBlocks(replay)
					toolCalls = nil
					if m := stringField(mapField(block, "to"), "model"); m != "" {
						model = m
					}
				}
				if canSendBackToAnthropic(block) {
					replay = append(replay, block)
				}
				delete(blocks, idx)

			case "message_delta":
				delta := mapField(payload, "delta")
				if sr := stringField(delta, "stop_reason"); sr != "" {
					finishReason = mapAnthropicStopReason(sr)
				}
				mergeAnthropicUsage(usage, mapField(payload, "usage"))
			}
		}

		if !finished {
			return
		}

		for _, block := range replay {
			rb := anthropicReplayBlock(p.name, block)
			if !yield(StreamChunk{Kind: ChunkReplayBlock, ReplayBlock: &rb}, nil) {
				return
			}
		}
		for _, tc := range toolCalls {
			if !yield(StreamChunk{Kind: ChunkToolCall, ToolCall: &tc}, nil) {
				return
			}
		}
		parsed := parseAnthropicUsage(usage)
		if !yield(StreamChunk{Kind: ChunkUsage, Usage: &parsed, RawUsage: rawUsage(usage)}, nil) {
			return
		}
		yield(StreamChunk{
			Kind:         ChunkFinish,
			FinishReason: finishReason,
			ResponseID:   responseID,
			Model:        model,
		}, nil)
	}
}

// anthropicStreamedBlock rebuilds a content block from its stream events.
type anthropicStreamedBlock struct {
	content   map[string]any
	text      strings.Builder
	signature string
	inputJSON strings.Builder
}

func (b *anthropicStreamedBlock) finish() map[string]any {
	switch kind := stringField(b.content, "type"); kind {
	case "text", "thinking":
		b.content[kind] = stringField(b.content, kind) + b.text.String()
		if b.signature != "" {
			b.content["signature"] = b.signature
		}
	case "tool_use", "server_tool_use":
		input := map[string]any{}
		if err := json.Unmarshal([]byte(b.inputJSON.String()), &input); err == nil || b.content["input"] == nil {
			b.content["input"] = input
		}
	}
	return b.content
}

func anthropicReplayBlock(provider string, block map[string]any) ReplayBlock {
	return ReplayBlock{Provider: provider, Kind: stringField(block, "type"), Data: mustMarshalRaw(block)}
}

// canSendBackToAnthropic reports whether Anthropic accepts block in a later
// request. It rejects empty text and unsigned thinking.
func canSendBackToAnthropic(block map[string]any) bool {
	switch stringField(block, "type") {
	case "text":
		return stringField(block, "text") != ""
	case "thinking":
		return stringField(block, "signature") != ""
	default:
		return true
	}
}

// dropDeclinedAnthropicBlocks returns the blocks to keep when a fallback block
// follows them, where one model declined and another continued its answer.
// Anthropic wants the declining model's text and finished server tool calls sent
// back, without its thinking or other tool calls.
func dropDeclinedAnthropicBlocks(blocks []map[string]any) []map[string]any {
	results := map[string]bool{}
	for _, block := range blocks {
		if id := stringField(block, "tool_use_id"); id != "" {
			results[id] = true
		}
	}
	return slices.DeleteFunc(blocks, func(block map[string]any) bool {
		switch stringField(block, "type") {
		case "tool_use", "thinking", "redacted_thinking", "connector_text":
			return true
		default:
			return isAnthropicServerToolCall(block) && !results[stringField(block, "id")]
		}
	})
}

func parseAnthropicResponse(provider, fallbackModel string, parsed map[string]any, raw []byte) TextStep {
	step := TextStep{
		Provider:     provider,
		Model:        stringField(parsed, "model"),
		ResponseID:   stringField(parsed, "id"),
		Usage:        parseAnthropicUsage(mapField(parsed, "usage")),
		RawUsage:     rawUsage(mapField(parsed, "usage")),
		FinishReason: mapAnthropicStopReason(stringField(parsed, "stop_reason")),
		Raw:          jsontext.Value(raw),
	}
	if step.Model == "" {
		step.Model = fallbackModel
	}

	var textBuf, reasonBuf strings.Builder
	var replay []map[string]any
	seenCitationURLs := map[string]bool{}
	for _, item := range sliceField(parsed, "content") {
		block, ok := item.(map[string]any)
		if !ok {
			continue
		}
		switch stringField(block, "type") {
		case "text":
			textBuf.WriteString(stringField(block, "text"))
			for _, citRaw := range sliceField(block, "citations") {
				if cm, ok := citRaw.(map[string]any); ok {
					if u := stringField(cm, "url"); u != "" && !seenCitationURLs[u] {
						seenCitationURLs[u] = true
						step.Citations = append(step.Citations, Citation{
							Title: stringField(cm, "title"),
							URL:   u,
						})
					}
				}
			}
		case "thinking":
			reasonBuf.WriteString(stringField(block, "thinking"))
		case "tool_use":
			step.ToolCalls = append(step.ToolCalls, ToolCall{
				ID:        stringField(block, "id"),
				Name:      stringField(block, "name"),
				Arguments: mustMarshalRaw(block["input"]),
			})
		case "fallback":
			replay = dropDeclinedAnthropicBlocks(replay)
			step.ToolCalls = nil
		}
		if canSendBackToAnthropic(block) {
			replay = append(replay, block)
		}
	}
	for _, block := range replay {
		step.ReplayBlocks = append(step.ReplayBlocks, anthropicReplayBlock(provider, block))
	}
	step.Text = textBuf.String()
	step.Reasoning = reasonBuf.String()
	return step
}

// mergeAnthropicUsage updates usage with the running totals a stream event reports.
func mergeAnthropicUsage(usage, reported map[string]any) {
	for key, value := range reported {
		if value == nil {
			continue
		}
		if details, ok := value.(map[string]any); ok {
			if existing := mapField(usage, key); existing != nil {
				mergeAnthropicUsage(existing, details)
				continue
			}
		}
		usage[key] = value
	}
}

func parseAnthropicUsage(u map[string]any) Usage {
	if u == nil {
		return Usage{}
	}
	input := uint64Field(u, "input_tokens")
	cacheRead := uint64Field(u, "cache_read_input_tokens")
	cacheWrite := uint64Field(u, "cache_creation_input_tokens")
	output := uint64Field(u, "output_tokens")
	var reasoning uint64
	if details := mapField(u, "output_tokens_details"); details != nil {
		reasoning = uint64Field(details, "thinking_tokens")
	}
	return Usage{
		// Anthropic reports uncached input separately from cache read/write tokens.
		InputTokens:      saturatingAdd(saturatingAdd(input, cacheRead), cacheWrite),
		OutputTokens:     output,
		CacheReadTokens:  cacheRead,
		CacheWriteTokens: cacheWrite,
		ReasoningTokens:  reasoning,
	}
}

func mapAnthropicStopReason(reason string) FinishReason {
	switch reason {
	case "end_turn", "stop_sequence":
		return FinishStop
	case "tool_use":
		return FinishToolCalls
	case "max_tokens", "model_context_window_exceeded":
		return FinishLength
	case "refusal":
		return FinishContentFilter
	case "pause_turn":
		return FinishContinue
	default:
		return FinishOther
	}
}

// anthropicReplay holds the original content blocks of each message in a
// history, leaving out the server tool blocks Anthropic would reject.
type anthropicReplay [][]map[string]any

func newAnthropicReplay(provider string, messages []Message) anthropicReplay {
	replay := make(anthropicReplay, len(messages))
	calls, results := map[string]bool{}, map[string]bool{}
	lastUser := -1
	for i, msg := range messages {
		if msg.Role == RoleUser {
			lastUser = i
		}
		for _, part := range msg.Parts {
			if part.Kind != PartReplay || part.Replay == nil || (part.Replay.Provider != "" && part.Replay.Provider != provider) {
				continue
			}
			var block map[string]any
			if err := json.Unmarshal(part.Replay.Data, &block); err != nil {
				continue
			}
			replay[i] = append(replay[i], block)
			if isAnthropicServerToolCall(block) {
				calls[stringField(block, "id")] = true
			}
			if id := stringField(block, "tool_use_id"); id != "" {
				results[id] = true
			}
		}
	}

	for i := range replay {
		replay[i] = slices.DeleteFunc(replay[i], func(block map[string]any) bool {
			if id := stringField(block, "tool_use_id"); id != "" {
				return !calls[id]
			}
			// An unanswered call can only run while Claude's turn is still open.
			return isAnthropicServerToolCall(block) && i < lastUser && !results[stringField(block, "id")]
		})
	}
	return replay
}

// isAnthropicServerToolCall reports whether block calls a tool Anthropic runs
// itself, such as web search.
func isAnthropicServerToolCall(block map[string]any) bool {
	return strings.HasSuffix(stringField(block, "type"), "_tool_use")
}

// encodeAnthropicAssistantContent keeps Claude's blocks in their original
// order. The message's own text and tool calls win, since they may have been
// edited or repaired.
func encodeAnthropicAssistantContent(msg Message, replayed []map[string]any) []any {
	var replayedText strings.Builder
	for _, block := range replayed {
		if stringField(block, "type") == "text" {
			replayedText.WriteString(stringField(block, "text"))
		}
	}
	text := msg.Text()
	textChanged := text != replayedText.String()
	textPending := textChanged && text != ""
	calls := msg.ToolCalls()

	var content []any
	for _, block := range replayed {
		switch stringField(block, "type") {
		case "text":
			if !textChanged {
				content = append(content, block)
			} else if textPending {
				content = append(content, map[string]any{"type": "text", "text": text})
				textPending = false
			}
		case "tool_use":
			i := slices.IndexFunc(calls, func(call ToolCall) bool { return call.ID == stringField(block, "id") })
			if i >= 0 {
				maps.Copy(block, encodeAnthropicToolCall(calls[i]))
				content = append(content, block)
				calls = slices.Delete(calls, i, i+1)
			}
		default:
			content = append(content, block)
		}
	}
	if textPending {
		content = append(content, map[string]any{"type": "text", "text": text})
	}
	for _, call := range calls {
		content = append(content, encodeAnthropicToolCall(call))
	}
	return content
}

func encodeAnthropicToolCall(call ToolCall) map[string]any {
	var input any = map[string]any{}
	if len(call.Arguments) > 0 {
		_ = json.Unmarshal(call.Arguments, &input)
	}
	return map[string]any{
		"type":  "tool_use",
		"id":    call.ID,
		"name":  call.Name,
		"input": input,
	}
}

func encodeAnthropicMessages(provider string, messages []Message) []map[string]any {
	replay := newAnthropicReplay(provider, messages)
	var out []map[string]any
	for i, msg := range messages {
		if msg.Role == RoleSystem {
			continue
		}
		var content []any
		switch msg.Role {
		case RoleUser:
			for _, part := range msg.Parts {
				switch part.Kind {
				case PartText:
					if part.Text != "" {
						content = append(content, map[string]any{"type": "text", "text": part.Text})
					}
				case PartAttachment:
					if part.Attachment != nil {
						content = append(content, encodeAnthropicAttachment(*part.Attachment))
					}
				}
			}
			if len(content) == 0 {
				content = append(content, map[string]any{"type": "text", "text": ""})
			}
			out = append(out, map[string]any{"role": "user", "content": content})

		case RoleAssistant:
			content = encodeAnthropicAssistantContent(msg, replay[i])
			if len(content) > 0 {
				out = append(out, map[string]any{"role": "assistant", "content": content})
			}

		case RoleTool:
			for _, part := range msg.Parts {
				if part.Kind == PartToolResult && part.ToolResult != nil {
					block := map[string]any{
						"type":        "tool_result",
						"tool_use_id": part.ToolResult.CallID,
						"content":     string(part.ToolResult.Output),
					}
					if part.ToolResult.IsError {
						block["is_error"] = true
					}
					content = append(content, block)
				}
			}
			if len(content) > 0 {
				out = append(out, map[string]any{"role": "user", "content": content})
			}
		}
	}
	return out
}

func encodeAnthropicAttachment(att Attachment) map[string]any {
	blockType := "document"
	if att.IsImage() {
		blockType = "image"
	}
	if att.Kind == AttachmentURL {
		return map[string]any{
			"type": blockType,
			"source": map[string]any{
				"type": "url",
				"url":  att.URL,
			},
		}
	}
	return map[string]any{
		"type": blockType,
		"source": map[string]any{
			"type":       "base64",
			"media_type": att.MediaType,
			"data":       att.Data,
		},
	}
}

func encodeAnthropicTools(tools []ToolSpec) []map[string]any {
	var out []map[string]any
	for _, t := range tools {
		switch t.Kind {
		case ToolKindFunction, ToolKindClient:
			schema := t.Schema.Raw
			if len(schema) == 0 {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			out = append(out, map[string]any{
				"name":         t.Name,
				"description":  t.Description,
				"input_schema": schema,
			})
		case ToolKindWebSearch:
			m := map[string]any{
				"type": "web_search_20250305",
				"name": "web_search",
			}
			maps.Copy(m, t.Config)
			out = append(out, m)
		case ToolKindWebFetch:
			m := map[string]any{
				"type": "web_fetch_20250910",
				"name": "web_fetch",
			}
			maps.Copy(m, t.Config)
			out = append(out, m)
		case ToolKindCodeExecution:
			out = append(out, map[string]any{
				"type": "code_execution_20250825",
				"name": "code_execution",
			})
		}
	}
	return out
}

func encodeAnthropicToolChoice(choice ToolChoice) map[string]any {
	switch choice.Kind {
	case "auto":
		return map[string]any{"type": "auto"}
	case "required":
		return map[string]any{"type": "any"}
	case "none":
		return map[string]any{"type": "none"}
	case "tool":
		return map[string]any{"type": "tool", "name": choice.Name}
	default:
		return nil
	}
}

func encodeAnthropicReasoning(model string, effort ReasoningEffort) (thinking map[string]any, outEffort string) {
	adaptive := usesAdaptiveAnthropicThinking(model)
	if adaptive {
		level := string(effort)
		if level == "minimal" {
			level = "low"
		}
		return map[string]any{"type": "adaptive"}, level
	}
	budget := 4096
	switch effort {
	case ReasoningMinimal, ReasoningLow:
		budget = 1024
	case ReasoningMedium:
		budget = 4096
	case ReasoningHigh:
		budget = 10240
	case ReasoningMax:
		budget = 24576
	}
	return map[string]any{"type": "enabled", "budget_tokens": budget}, ""
}

func usesAdaptiveAnthropicThinking(model string) bool {
	m := strings.ToLower(model)
	return strings.Contains(m, "claude-5") ||
		strings.Contains(m, "5-5") ||
		strings.Contains(m, "5-2") ||
		strings.Contains(m, "4-6") ||
		strings.Contains(m, "4.6") ||
		strings.Contains(m, "fable")
}

// anthropicSupportsSampling reports whether Anthropic accepts temperature/top_p
// for the given model and reasoning mode. Claude 5.x deprecates sampling
// parameters (returning 400), and thinking mode forbids custom temperature/top_p.
func anthropicSupportsSampling(model string, reasoning ReasoningEffort) bool {
	if reasoning != "" && reasoning != ReasoningNone {
		return false
	}
	m := strings.ToLower(model)
	if strings.Contains(m, "claude-5") || strings.Contains(m, "5-5") || strings.Contains(m, "5-2") || strings.Contains(m, "fable") {
		return false
	}
	return true
}

func messagesHaveToolHistory(messages []Message) bool {
	for _, msg := range messages {
		if msg.Role == RoleTool {
			return true
		}
		for _, p := range msg.Parts {
			if p.Kind == PartToolCall || p.Kind == PartToolResult {
				return true
			}
		}
	}
	return false
}

// stripAnthropicOutputSchemaConstraints removes JSON Schema constraint keywords
// that Anthropic's structured output grammar rejects (numeric bounds and array
// item count limits). Laravel still enforces all of these constraints locally
// before decoding and runs a repair retry if the model violates them.
func stripAnthropicOutputSchemaConstraints(node map[string]any) map[string]any {
	out := cloneMap(node)
	for _, key := range []string{
		"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf",
		"minItems", "maxItems",
	} {
		delete(out, key)
	}
	if props, ok := out["properties"].(map[string]any); ok {
		for k, v := range props {
			if sub, ok := v.(map[string]any); ok {
				props[k] = stripAnthropicOutputSchemaConstraints(sub)
			}
		}
	}
	if items, ok := out["items"].(map[string]any); ok {
		out["items"] = stripAnthropicOutputSchemaConstraints(items)
	}
	return out
}

func classifyAnthropicSSEError(provider string, sent map[string]string, errObj map[string]any) error {
	errType := strings.ToLower(stringField(errObj, "type"))
	msg := redactAPIKey(stringField(errObj, "message"), sent)
	if msg == "" {
		msg = "Anthropic stream error"
	}
	lowerMsg := strings.ToLower(msg)

	if errType == "billing_error" ||
		strings.Contains(lowerMsg, "credit balance is too low") ||
		strings.Contains(lowerMsg, "insufficient credits") {
		return &InsufficientCreditsError{Provider: provider, Message: msg}
	}

	switch errType {
	case "overloaded_error":
		return &OverloadedError{Provider: provider, Status: 529, Message: msg}
	case "rate_limit_error":
		return &RateLimitedError{Provider: provider, Message: msg}
	case "invalid_request_error":
		return &ProviderError{Provider: provider, Status: 400, Code: errType, Message: msg, Retryable: false}
	case "authentication_error":
		return &ProviderError{Provider: provider, Status: 401, Code: errType, Message: msg, Retryable: false}
	case "permission_error":
		return &ProviderError{Provider: provider, Status: 403, Code: errType, Message: msg, Retryable: false}
	case "not_found_error":
		return &ProviderError{Provider: provider, Status: 404, Code: errType, Message: msg, Retryable: false}
	case "request_too_large":
		return &ProviderError{Provider: provider, Status: 413, Code: errType, Message: msg, Retryable: false}
	default:
		return &ProviderError{Provider: provider, Status: 500, Code: errType, Message: msg, Retryable: true}
	}
}
