package ai

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"iter"
	"maps"
	"net/http"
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
	switch model.tier {
	case modelTierCheapest:
		return p.cfg.CheapestModel
	case modelTierSmartest:
		return p.cfg.SmartestModel
	default:
		return p.cfg.DefaultModel
	}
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
		outputConfig["format"] = map[string]any{
			"type":   "json_schema",
			"schema": stripAnthropicOutputSchemaConstraints(normalizeStrictSchema(req.OutputSchema.Raw)),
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

		type blockState struct {
			kind      string
			id        string
			name      string
			inputJSON strings.Builder
			thinking  strings.Builder
			signature string
		}

		blocks := map[int]*blockState{}
		seenCitationURLs := map[string]bool{}
		var (
			responseID   string
			model        = req.Model
			usage        Usage
			finishReason = FinishStop
			text         strings.Builder
			// A later fallback block changes these, so they are yielded once the message ends.
			replayBlocks []ReplayBlock
			toolCalls    []ToolCall
		)

		for ev, sseErr := range httpclient.Events(res.Body) {
			if sseErr != nil {
				yield(StreamChunk{}, &ProviderError{Provider: p.name, Message: sseErr.Error(), Err: sseErr})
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
				if u := mapField(msgObj, "usage"); u != nil {
					usage = parseAnthropicUsage(u)
				}

			case "content_block_start":
				idx := int(uint64Field(payload, "index"))
				cb := mapField(payload, "content_block")
				kind := stringField(cb, "type")
				st := &blockState{
					kind: kind,
					id:   stringField(cb, "id"),
					name: stringField(cb, "name"),
				}
				blocks[idx] = st
				switch kind {
				case "redacted_thinking":
					replayBlocks = append(replayBlocks, newAnthropicReplayBlock(p.name, cb))
				case "fallback":
					replayBlocks = handOffToFallback(p.name, cb, text.String(), replayBlocks)
					toolCalls = nil
					if m := stringField(mapField(cb, "to"), "model"); m != "" {
						model = m
					}
				}

			case "content_block_delta":
				idx := int(uint64Field(payload, "index"))
				st := blocks[idx]
				delta := mapField(payload, "delta")
				deltaType := stringField(delta, "type")
				switch deltaType {
				case "text_delta":
					if t := stringField(delta, "text"); t != "" {
						text.WriteString(t)
						if !yield(StreamChunk{Kind: ChunkTextDelta, Delta: t}, nil) {
							return
						}
					}
				case "thinking_delta":
					if t := stringField(delta, "thinking"); t != "" {
						if st != nil {
							st.thinking.WriteString(t)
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
							CallID:   st.id,
							ToolName: st.name,
							Delta:    partial,
						}, nil) {
							return
						}
					}
				case "citations_delta":
					if cObj := mapField(delta, "citation"); cObj != nil {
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
				switch st.kind {
				case "tool_use":
					rawArgs := strings.TrimSpace(st.inputJSON.String())
					if rawArgs == "" {
						rawArgs = "{}"
					}
					toolCalls = append(toolCalls, ToolCall{
						ID:        st.id,
						Name:      st.name,
						Arguments: jsontext.Value(rawArgs),
					})
				case "thinking":
					if st.signature != "" {
						replayBlocks = append(replayBlocks, newAnthropicReplayBlock(p.name, map[string]any{
							"type":      "thinking",
							"thinking":  st.thinking.String(),
							"signature": st.signature,
						}))
					}
				}
				delete(blocks, idx)

			case "message_delta":
				delta := mapField(payload, "delta")
				if sr := stringField(delta, "stop_reason"); sr != "" {
					finishReason = mapAnthropicStopReason(sr)
				}
				if u := mapField(payload, "usage"); u != nil {
					if out := uint64Field(u, "output_tokens"); out > 0 {
						usage.OutputTokens = out
					}
					if in := uint64Field(u, "input_tokens"); in > 0 {
						usage = parseAnthropicUsage(u)
					}
				}
			}
		}

		for _, rb := range replayBlocks {
			if !yield(StreamChunk{Kind: ChunkReplayBlock, ReplayBlock: &rb}, nil) {
				return
			}
		}
		for _, tc := range toolCalls {
			if !yield(StreamChunk{Kind: ChunkToolCall, ToolCall: &tc}, nil) {
				return
			}
		}
		uCopy := usage
		if !yield(StreamChunk{Kind: ChunkUsage, Usage: &uCopy}, nil) {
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

func parseAnthropicResponse(provider, fallbackModel string, parsed map[string]any, raw []byte) TextStep {
	step := TextStep{
		Provider:     provider,
		Model:        stringField(parsed, "model"),
		ResponseID:   stringField(parsed, "id"),
		Usage:        parseAnthropicUsage(mapField(parsed, "usage")),
		FinishReason: mapAnthropicStopReason(stringField(parsed, "stop_reason")),
		Raw:          jsontext.Value(raw),
	}
	if step.Model == "" {
		step.Model = fallbackModel
	}

	var textBuf, reasonBuf strings.Builder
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
			if stringField(block, "signature") != "" {
				step.ReplayBlocks = append(step.ReplayBlocks, newAnthropicReplayBlock(provider, block))
			}
		case "redacted_thinking":
			step.ReplayBlocks = append(step.ReplayBlocks, newAnthropicReplayBlock(provider, block))
		case "fallback":
			step.ReplayBlocks = handOffToFallback(provider, block, textBuf.String(), step.ReplayBlocks)
			step.ToolCalls = nil
		case "tool_use":
			step.ToolCalls = append(step.ToolCalls, ToolCall{
				ID:        stringField(block, "id"),
				Name:      stringField(block, "name"),
				Arguments: mustMarshalRaw(block["input"]),
			})
		}
	}
	step.Text = textBuf.String()
	step.Reasoning = reasonBuf.String()
	return step
}

func newAnthropicReplayBlock(provider string, block map[string]any) ReplayBlock {
	return ReplayBlock{Provider: provider, Kind: stringField(block, "type"), Data: mustMarshalRaw(block)}
}

// handOffToFallback records a fallback block, where one model declined and
// another continued its answer. Anthropic wants the block sent back between the
// text of both models, without the declining model's thinking. The caller drops
// the declining model's tool calls.
func handOffToFallback(provider string, block map[string]any, text string, replayBlocks []ReplayBlock) []ReplayBlock {
	var kept []ReplayBlock
	for _, rb := range replayBlocks {
		switch rb.Kind {
		case "text":
			text = strings.TrimPrefix(text, replayedAnthropicText(rb))
			kept = append(kept, rb)
		case "fallback":
			kept = append(kept, rb)
		}
	}
	if text != "" {
		kept = append(kept, newAnthropicReplayBlock(provider, map[string]any{"type": "text", "text": text}))
	}
	return append(kept, newAnthropicReplayBlock(provider, block))
}

// replayedAnthropicText returns the part of a reply's text that rb already
// contains, which is empty unless rb is a text block.
func replayedAnthropicText(rb ReplayBlock) string {
	var block struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(rb.Data, &block)
	return block.Text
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
	case "max_tokens":
		return FinishLength
	case "refusal":
		return FinishContentFilter
	default:
		return FinishOther
	}
}

func encodeAnthropicMessages(provider string, messages []Message) []map[string]any {
	var out []map[string]any
	for _, msg := range messages {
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
			var replayed string
			for _, part := range msg.Parts {
				switch part.Kind {
				case PartReplay:
					if part.Replay != nil && (part.Replay.Provider == "" || part.Replay.Provider == provider) {
						var decoded any
						if err := json.Unmarshal(part.Replay.Data, &decoded); err == nil {
							content = append(content, decoded)
							replayed += replayedAnthropicText(*part.Replay)
						}
					}
				case PartText:
					text := strings.TrimPrefix(part.Text, replayed)
					replayed = ""
					if text != "" {
						content = append(content, map[string]any{"type": "text", "text": text})
					}
				case PartToolCall:
					if part.ToolCall != nil {
						var input any = map[string]any{}
						if len(part.ToolCall.Arguments) > 0 {
							_ = json.Unmarshal(part.ToolCall.Arguments, &input)
						}
						content = append(content, map[string]any{
							"type":  "tool_use",
							"id":    part.ToolCall.ID,
							"name":  part.ToolCall.Name,
							"input": input,
						})
					}
				}
			}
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
