package ai

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"iter"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/httpclient"
)

// openAIProvider implements the stateless OpenAI Responses API (/responses),
// also reused by xAI and Laravel Cloud's OpenAI route.
type openAIProvider struct {
	name           string
	replayProvider string
	cfg            config.AIOpenAI
	client         *http.Client
	extraHeaders   map[string]string
}

func newOpenAIProvider(name string, cfg config.AIOpenAI, client *http.Client) *openAIProvider {
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.openai.com/v1"
	}
	if cfg.DefaultModel == "" {
		cfg.DefaultModel = "gpt-6.2-sol"
	}
	if cfg.CheapestModel == "" {
		cfg.CheapestModel = "gpt-6-luna"
	}
	if cfg.SmartestModel == "" {
		cfg.SmartestModel = "gpt-6.3-astra"
	}
	return &openAIProvider{name: name, replayProvider: name, cfg: cfg, client: client, extraHeaders: maps.Clone(cfg.Headers)}
}

func (p *openAIProvider) Name() string { return p.name }

func (p *openAIProvider) DefaultModel(model Model) string {
	return model.selectTier(p.cfg.CheapestModel, p.cfg.DefaultModel, p.cfg.SmartestModel)
}

func (p *openAIProvider) endpoint() string {
	return trimTrailingSlash(p.cfg.BaseURL) + "/responses"
}

func (p *openAIProvider) headers(req TextRequest) (map[string]string, error) {
	if p.cfg.APIKey == "" {
		return nil, fmt.Errorf("ai: provider %q has no API key configured", p.name)
	}
	h := map[string]string{
		"Authorization": "Bearer " + p.cfg.APIKey,
	}
	if p.cfg.Organization != "" {
		h["OpenAI-Organization"] = p.cfg.Organization
	}
	if p.cfg.Project != "" {
		h["OpenAI-Project"] = p.cfg.Project
	}
	maps.Copy(h, p.extraHeaders)
	maps.Copy(h, req.Headers)
	return h, nil
}

func (p *openAIProvider) buildBody(req TextRequest, stream bool) map[string]any {
	body := map[string]any{
		"model": req.Model,
		"store": false,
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
		body["instructions"] = strings.Join(sysParts, "\n\n")
	}

	if req.Temperature != nil && openAISupportsSampling(req.Model) {
		body["temperature"] = *req.Temperature
	}
	if req.TopP != nil && openAISupportsSampling(req.Model) {
		body["top_p"] = *req.TopP
	}
	if req.MaxOutputTokens != nil && *req.MaxOutputTokens > 0 {
		body["max_output_tokens"] = *req.MaxOutputTokens
	}
	if req.Reasoning != "" && req.Reasoning != ReasoningNone {
		effort := string(req.Reasoning)
		if effort == "max" {
			effort = "high"
		}
		body["reasoning"] = map[string]any{"effort": effort}
	}

	if len(req.Tools) > 0 {
		tools := encodeResponsesTools(p.name, req.Tools)
		if len(tools) > 0 {
			body["tools"] = tools
		}
		if tc := encodeResponsesToolChoice(req.ToolChoice); tc != nil {
			body["tool_choice"] = tc
		}
	}

	if req.OutputSchema != nil && len(req.OutputSchema.Raw) > 0 {
		name := req.OutputSchema.Name
		if name == "" {
			name = "output"
		}
		schema, strict := normalizeStrictSchema(req.OutputSchema.Raw)
		body["text"] = map[string]any{
			"format": map[string]any{
				"type":   "json_schema",
				"name":   name,
				"schema": schema,
				"strict": strict,
			},
		}
	}

	req.applyOptions(body, "openai", p.name)
	if _, ok := body["input"]; !ok {
		body["input"] = encodeResponsesInput(p.replayProvider, req.Messages, body["store"] == true)
	}

	return body
}

func (p *openAIProvider) GenerateText(ctx context.Context, req TextRequest) (TextStep, error) {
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
	return p.parseResponsesPayload(req.Model, parsed, raw), nil
}

func (p *openAIProvider) StreamText(ctx context.Context, req TextRequest) iter.Seq2[StreamChunk, error] {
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

		type callBuf struct {
			id   string
			name string
			args strings.Builder
		}
		callsByItem := map[string]*callBuf{}
		var (
			completedItems []any
			responseID     string
			model          = req.Model
			hasToolCalls   bool
			refused        bool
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
				yield(StreamChunk{}, &ProviderError{Provider: p.name, Message: fmt.Sprintf("invalid OpenAI SSE JSON: %v", err), Err: err})
				return
			}

			evType := stringField(payload, "type")
			switch evType {
			case "error", "response.failed":
				yield(StreamChunk{}, classifyHTTPError(p.name, headers, 500, nil, []byte(data)))
				return

			case "response.created":
				if rObj := mapField(payload, "response"); rObj != nil {
					if id := stringField(rObj, "id"); id != "" {
						responseID = id
					}
					if m := stringField(rObj, "model"); m != "" {
						model = m
					}
				}

			case "response.output_text.delta", "response.refusal.delta":
				refused = refused || evType == "response.refusal.delta"
				if delta := stringField(payload, "delta"); delta != "" {
					if !yield(StreamChunk{Kind: ChunkTextDelta, Delta: delta}, nil) {
						return
					}
				}

			case "response.reasoning_summary_text.delta", "response.reasoning.delta":
				if delta := stringField(payload, "delta"); delta != "" {
					if !yield(StreamChunk{Kind: ChunkReasoningDelta, Delta: delta}, nil) {
						return
					}
				}

			case "response.output_item.added":
				item := mapField(payload, "item")
				if stringField(item, "type") == "function_call" {
					itemID := stringField(item, "id")
					callsByItem[itemID] = &callBuf{
						id:   responsesCallID(item),
						name: stringField(item, "name"),
					}
				}

			case "response.function_call_arguments.delta":
				itemID := stringField(payload, "item_id")
				delta := stringField(payload, "delta")
				cb := callsByItem[itemID]
				if cb != nil {
					cb.args.WriteString(delta)
					if !yield(StreamChunk{
						Kind:     ChunkToolCallDelta,
						CallID:   cb.id,
						ToolName: cb.name,
						Delta:    delta,
					}, nil) {
						return
					}
				}

			case "response.output_item.done":
				item := mapField(payload, "item")
				completedItems = append(completedItems, item)
				if stringField(item, "type") == "function_call" {
					itemID := stringField(item, "id")
					args := stringField(item, "arguments")
					if args == "" {
						if cb := callsByItem[itemID]; cb != nil {
							args = cb.args.String()
						}
					}
					if strings.TrimSpace(args) == "" {
						args = "{}"
					}
					hasToolCalls = true
					tc := ToolCall{
						ID:        responsesCallID(item),
						Name:      stringField(item, "name"),
						Arguments: jsontext.Value(args),
					}
					delete(callsByItem, itemID)
					if !yield(StreamChunk{Kind: ChunkToolCall, ToolCall: &tc}, nil) {
						return
					}
				}

			case "response.output_text.annotation.added":
				ann := mapField(payload, "annotation")
				if stringField(ann, "type") == "url_citation" {
					if u := stringField(ann, "url"); u != "" {
						cit := Citation{Title: stringField(ann, "title"), URL: u}
						if !yield(StreamChunk{Kind: ChunkCitation, Citation: &cit}, nil) {
							return
						}
					}
				}

			case "response.completed", "response.incomplete":
				rObj := mapField(payload, "response")
				// Prefer the final output order when the stream includes it.
				if output := sliceField(rObj, "output"); len(output) > 0 {
					completedItems = output
				}
				for _, raw := range completedItems {
					item, _ := raw.(map[string]any)
					if item == nil {
						continue
					}
					block := p.replayBlock(item)
					if !yield(StreamChunk{Kind: ChunkReplayBlock, ReplayBlock: &block}, nil) {
						return
					}
				}

				if id := stringField(rObj, "id"); id != "" {
					responseID = id
				}
				if m := stringField(rObj, "model"); m != "" {
					model = m
				}
				reported := mapField(rObj, "usage")
				usage := parseResponsesUsage(reported)
				if !yield(StreamChunk{Kind: ChunkUsage, Usage: &usage, RawUsage: rawUsage(reported)}, nil) {
					return
				}
				yield(StreamChunk{
					Kind:         ChunkFinish,
					FinishReason: mapResponsesFinishReason(rObj, hasToolCalls, refused),
					ResponseID:   responseID,
					Model:        model,
				}, nil)
				return
			}
		}
	}
}

func (p *openAIProvider) replayBlock(item map[string]any) ReplayBlock {
	return ReplayBlock{Provider: p.replayProvider, Kind: stringField(item, "type"), Data: mustMarshalRaw(item)}
}

func responsesCallID(item map[string]any) string {
	return cmp.Or(stringField(item, "call_id"), stringField(item, "id"))
}

func (p *openAIProvider) parseResponsesPayload(fallbackModel string, parsed map[string]any, raw []byte) TextStep {
	step := TextStep{
		Provider:   p.name,
		Model:      stringField(parsed, "model"),
		ResponseID: stringField(parsed, "id"),
		Usage:      parseResponsesUsage(mapField(parsed, "usage")),
		RawUsage:   rawUsage(mapField(parsed, "usage")),
		Raw:        jsontext.Value(raw),
	}
	if step.Model == "" {
		step.Model = fallbackModel
	}

	var textBuf, reasonBuf strings.Builder
	var refused bool
	for _, itemRaw := range sliceField(parsed, "output") {
		item, ok := itemRaw.(map[string]any)
		if !ok {
			continue
		}
		step.ReplayBlocks = append(step.ReplayBlocks, p.replayBlock(item))
		switch stringField(item, "type") {
		case "message":
			appendResponsesText(&textBuf, item)
			for _, partRaw := range sliceField(item, "content") {
				part, ok := partRaw.(map[string]any)
				if !ok {
					continue
				}
				switch stringField(part, "type") {
				case "refusal":
					refused = true
				case "output_text":
					for _, annRaw := range sliceField(part, "annotations") {
						if ann, ok := annRaw.(map[string]any); ok && stringField(ann, "type") == "url_citation" {
							if u := stringField(ann, "url"); u != "" {
								step.Citations = append(step.Citations, Citation{
									Title: stringField(ann, "title"),
									URL:   u,
								})
							}
						}
					}
				}
			}
		case "reasoning":
			for _, sumRaw := range sliceField(item, "summary") {
				if sum, ok := sumRaw.(map[string]any); ok {
					reasonBuf.WriteString(stringField(sum, "text"))
				}
			}
		case "function_call":
			args := strings.TrimSpace(stringField(item, "arguments"))
			if args == "" {
				args = "{}"
			}
			step.ToolCalls = append(step.ToolCalls, ToolCall{
				ID:        responsesCallID(item),
				Name:      stringField(item, "name"),
				Arguments: jsontext.Value(args),
			})
		}
	}

	step.Text = textBuf.String()
	step.Reasoning = reasonBuf.String()
	step.FinishReason = mapResponsesFinishReason(parsed, len(step.ToolCalls) > 0, refused)
	return step
}

func appendResponsesText(text *strings.Builder, item map[string]any) {
	for _, raw := range sliceField(item, "content") {
		part, _ := raw.(map[string]any)
		switch stringField(part, "type") {
		case "refusal":
			text.WriteString(stringField(part, "refusal"))
		case "output_text":
			text.WriteString(stringField(part, "text"))
		}
	}
}

func parseResponsesUsage(u map[string]any) Usage {
	if u == nil {
		return Usage{}
	}
	var cached, reasoning uint64
	if inDetails := mapField(u, "input_tokens_details"); inDetails != nil {
		cached = uint64Field(inDetails, "cached_tokens")
	}
	if outDetails := mapField(u, "output_tokens_details"); outDetails != nil {
		reasoning = uint64Field(outDetails, "reasoning_tokens")
	}
	return Usage{
		InputTokens:     uint64Field(u, "input_tokens"),
		OutputTokens:    uint64Field(u, "output_tokens"),
		CacheReadTokens: cached,
		ReasoningTokens: reasoning,
	}
}

func mapResponsesFinishReason(parsed map[string]any, hasToolCalls, refused bool) FinishReason {
	status := stringField(parsed, "status")
	switch {
	case status == "incomplete" && stringField(mapField(parsed, "incomplete_details"), "reason") != "content_filter":
		return FinishLength
	case hasToolCalls:
		return FinishToolCalls
	case status == "failed":
		return FinishError
	case status == "incomplete" || refused:
		return FinishContentFilter
	default:
		return FinishStop
	}
}

func encodeResponsesInput(provider string, messages []Message, store bool) []map[string]any {
	var items []map[string]any
	for _, msg := range messages {
		switch msg.Role {
		case RoleSystem:
			continue
		case RoleUser:
			var content []any
			for _, part := range msg.Parts {
				switch part.Kind {
				case PartText:
					if part.Text != "" {
						content = append(content, map[string]any{"type": "input_text", "text": part.Text})
					}
				case PartAttachment:
					if part.Attachment != nil {
						content = append(content, encodeResponsesAttachment(*part.Attachment))
					}
				}
			}
			if len(content) == 0 {
				content = append(content, map[string]any{"type": "input_text", "text": ""})
			}
			items = append(items, map[string]any{"role": "user", "content": content})

		case RoleAssistant:
			items = append(items, encodeResponsesAssistant(provider, msg, store)...)

		case RoleTool:
			for _, res := range msg.ToolResults() {
				items = append(items, map[string]any{
					"type":    "function_call_output",
					"call_id": res.CallID,
					"output":  string(res.Output),
				})
			}
		}
	}
	return items
}

func encodeResponsesAssistant(provider string, msg Message, store bool) []map[string]any {
	var items []map[string]any
	var replayedText strings.Builder
	calls := msg.ToolCalls()
	for _, part := range msg.Parts {
		if part.Kind != PartReplay || part.Replay == nil || part.Replay.Provider != provider {
			continue
		}
		var item map[string]any
		if err := json.Unmarshal(part.Replay.Data, &item); err != nil || item == nil {
			continue
		}

		switch stringField(item, "type") {
		case "file_search_call":
			// OpenAI looks up file searches by ID, which requires a stored response.
			if !store {
				continue
			}
		case "message":
			appendResponsesText(&replayedText, item)
		case "function_call":
			id := responsesCallID(item)
			i := slices.IndexFunc(calls, func(call ToolCall) bool { return call.ID == id })
			if i < 0 {
				continue
			}
			maps.Copy(item, encodeResponsesToolCall(calls[i]))
			calls = slices.Delete(calls, i, i+1)
		}
		items = append(items, item)
	}

	if text := msg.Text(); text != replayedText.String() {
		pos := 0
		for pos < len(items) && items[pos]["type"] != "message" && items[pos]["type"] != "function_call" {
			pos++
		}
		items = slices.DeleteFunc(items, func(item map[string]any) bool { return item["type"] == "message" })
		if text != "" {
			items = slices.Insert(items, pos, map[string]any{
				"role":    "assistant",
				"content": []any{map[string]any{"type": "output_text", "text": text}},
			})
		}
	}
	for _, call := range calls {
		items = append(items, encodeResponsesToolCall(call))
	}
	return items
}

func encodeResponsesToolCall(call ToolCall) map[string]any {
	return map[string]any{
		"type":      "function_call",
		"call_id":   call.ID,
		"name":      call.Name,
		"arguments": string(call.Arguments),
	}
}

func encodeResponsesAttachment(att Attachment) map[string]any {
	if att.IsImage() {
		url := att.URL
		if att.Kind == AttachmentBase64 {
			url = fmt.Sprintf("data:%s;base64,%s", att.MediaType, att.Data)
		}
		return map[string]any{
			"type":      "input_image",
			"image_url": url,
		}
	}
	if att.Kind == AttachmentURL {
		return map[string]any{
			"type":     "input_file",
			"file_url": att.URL,
		}
	}
	filename := att.Filename
	if filename == "" {
		filename = "attachment"
	}
	return map[string]any{
		"type":      "input_file",
		"filename":  filename,
		"file_data": fmt.Sprintf("data:%s;base64,%s", att.MediaType, att.Data),
	}
}

func encodeResponsesTools(provider string, tools []ToolSpec) []map[string]any {
	var out []map[string]any
	for _, t := range tools {
		switch t.Kind {
		case ToolKindFunction, ToolKindClient:
			schema := t.Schema.Raw
			if len(schema) == 0 {
				schema = map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}
			}
			schema, strict := normalizeStrictSchema(schema)
			out = append(out, map[string]any{
				"type":        "function",
				"name":        t.Name,
				"description": t.Description,
				"parameters":  schema,
				"strict":      strict,
			})
		case ToolKindWebSearch:
			m := map[string]any{"type": "web_search"}
			if loc, ok := t.Config["user_location"]; ok {
				m["user_location"] = loc
			}

			filters := map[string]any{}
			if domains, ok := t.Config["allowed_domains"]; ok {
				filters["allowed_domains"] = domains
			}
			if domains, ok := t.Config["blocked_domains"]; ok {
				key := "blocked_domains"
				if provider == "xai" {
					key = "excluded_domains"
				}
				filters[key] = domains
			}
			if len(filters) > 0 {
				m["filters"] = filters
			}
			out = append(out, m)
		case ToolKindCodeExecution:
			out = append(out, map[string]any{"type": "code_interpreter", "container": map[string]any{"type": "auto"}})
		case ToolKindFileSearch:
			m := map[string]any{"type": "file_search"}
			if ids, ok := t.Config["vector_store_ids"]; ok {
				m["vector_store_ids"] = ids
			}
			out = append(out, m)
		}
	}
	return out
}

func encodeResponsesToolChoice(choice ToolChoice) any {
	switch choice.Kind {
	case "auto":
		return "auto"
	case "required":
		return "required"
	case "none":
		return "none"
	case "tool":
		return map[string]any{"type": "function", "name": choice.Name}
	default:
		return nil
	}
}

// openAISupportsSampling reports whether the OpenAI Responses model accepts
// temperature and top_p. GPT-6 and o-series reasoning models return 400 when
// sampling parameters are supplied.
func openAISupportsSampling(model string) bool {
	m := strings.ToLower(strings.TrimPrefix(model, "openai/"))
	return !strings.HasPrefix(m, "gpt-6") &&
		!strings.HasPrefix(m, "o1") &&
		!strings.HasPrefix(m, "o3") &&
		!strings.HasPrefix(m, "o4")
}

// openAICompatibleProvider implements the Chat Completions API
// (/chat/completions) for Ollama, vLLM, Groq, OpenRouter, Together, and other
// OpenAI-compatible endpoints.
type openAICompatibleProvider struct {
	name   string
	cfg    config.AIOpenAICompatible
	client *http.Client
}

func newOpenAICompatibleProvider(name string, cfg config.AIOpenAICompatible, client *http.Client) *openAICompatibleProvider {
	if cfg.BaseURL == "" {
		cfg.BaseURL = "http://localhost:11434/v1"
	}
	if cfg.DefaultModel == "" {
		cfg.DefaultModel = "llama3.2"
	}
	if cfg.CheapestModel == "" {
		cfg.CheapestModel = cfg.DefaultModel
	}
	if cfg.SmartestModel == "" {
		cfg.SmartestModel = cfg.DefaultModel
	}
	return &openAICompatibleProvider{name: name, cfg: cfg, client: client}
}

func (p *openAICompatibleProvider) Name() string { return p.name }

func (p *openAICompatibleProvider) DefaultModel(model Model) string {
	return model.selectTier(p.cfg.CheapestModel, p.cfg.DefaultModel, p.cfg.SmartestModel)
}

func (p *openAICompatibleProvider) endpoint() string {
	return trimTrailingSlash(p.cfg.BaseURL) + "/chat/completions"
}

func (p *openAICompatibleProvider) headers(req TextRequest) map[string]string {
	h := map[string]string{}
	if p.cfg.APIKey != "" {
		h["Authorization"] = "Bearer " + p.cfg.APIKey
	}
	maps.Copy(h, p.cfg.Headers)
	maps.Copy(h, req.Headers)
	return h
}

func (p *openAICompatibleProvider) buildBody(req TextRequest, stream bool) (map[string]any, error) {
	var msgs []map[string]any
	if req.Instructions != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": req.Instructions})
	}
	for _, msg := range req.Messages {
		switch msg.Role {
		case RoleSystem:
			msgs = append(msgs, map[string]any{"role": "system", "content": msg.Text()})
		case RoleUser:
			var parts []any
			hasAtt := false
			for _, part := range msg.Parts {
				if part.Kind == PartAttachment && part.Attachment != nil {
					hasAtt = true
					break
				}
			}
			if !hasAtt {
				msgs = append(msgs, map[string]any{"role": "user", "content": msg.Text()})
			} else {
				for _, part := range msg.Parts {
					switch part.Kind {
					case PartText:
						if part.Text != "" {
							parts = append(parts, map[string]any{"type": "text", "text": part.Text})
						}
					case PartAttachment:
						if part.Attachment == nil {
							continue
						}
						content, err := p.encodeAttachment(*part.Attachment)
						if err != nil {
							return nil, err
						}
						parts = append(parts, content)
					}
				}
				msgs = append(msgs, map[string]any{"role": "user", "content": parts})
			}
		case RoleAssistant:
			text, calls := msg.Text(), msg.ToolCalls()
			if text == "" && len(calls) == 0 {
				continue
			}
			m := map[string]any{"role": "assistant"}
			if text != "" {
				m["content"] = text
			}
			if len(calls) > 0 {
				tcList := make([]map[string]any, len(calls))
				for i, tc := range calls {
					tcList[i] = map[string]any{
						"id":   tc.ID,
						"type": "function",
						"function": map[string]any{
							"name":      tc.Name,
							"arguments": string(tc.Arguments),
						},
					}
				}
				m["tool_calls"] = tcList
			}
			msgs = append(msgs, m)
		case RoleTool:
			for _, res := range msg.ToolResults() {
				msgs = append(msgs, map[string]any{
					"role":         "tool",
					"tool_call_id": res.CallID,
					"content":      string(res.Output),
				})
			}
		}
	}

	body := map[string]any{
		"model":    req.Model,
		"messages": msgs,
	}
	if stream {
		body["stream"] = true
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		body["top_p"] = *req.TopP
	}
	if req.MaxOutputTokens != nil && *req.MaxOutputTokens > 0 {
		body["max_tokens"] = *req.MaxOutputTokens
	}
	if len(req.StopSequences) > 0 {
		body["stop"] = req.StopSequences
	}
	if req.Seed != nil {
		body["seed"] = *req.Seed
	}
	if len(req.Tools) > 0 {
		var tools []map[string]any
		for _, t := range req.Tools {
			if t.Kind != ToolKindFunction && t.Kind != ToolKindClient {
				continue
			}
			schema := t.Schema.Raw
			if len(schema) == 0 {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        t.Name,
					"description": t.Description,
					"parameters":  schema,
				},
			})
		}
		if len(tools) > 0 {
			body["tools"] = tools
		}
		switch req.ToolChoice.Kind {
		case "auto", "none", "required":
			body["tool_choice"] = req.ToolChoice.Kind
		case "tool":
			body["tool_choice"] = map[string]any{
				"type":     "function",
				"function": map[string]any{"name": req.ToolChoice.Name},
			}
		}
	}
	if req.OutputSchema != nil && len(req.OutputSchema.Raw) > 0 {
		name := req.OutputSchema.Name
		if name == "" {
			name = "output"
		}
		schema, strict := normalizeStrictSchema(req.OutputSchema.Raw)
		body["response_format"] = map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name":   name,
				"schema": schema,
				"strict": strict,
			},
		}
	}

	req.applyOptions(body, p.name)

	return body, nil
}

func (p *openAICompatibleProvider) encodeAttachment(att Attachment) (map[string]any, error) {
	if att.IsImage() {
		url := att.URL
		if att.Kind == AttachmentBase64 {
			url = fmt.Sprintf("data:%s;base64,%s", att.MediaType, att.Data)
		}
		return map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}}, nil
	}
	if att.Kind == AttachmentURL {
		return nil, &UnsupportedAttachmentError{
			Provider: p.name,
			Message:  "only images can be attached by URL; attach the file contents instead",
		}
	}

	if subtype, ok := strings.CutPrefix(mimeTypeEssence(att.MediaType), "audio/"); ok {
		format := extensionForMime(att.MediaType)
		if format == "bin" {
			format = subtype
		}
		return map[string]any{
			"type":        "input_audio",
			"input_audio": map[string]any{"data": att.Data, "format": format},
		}, nil
	}

	return map[string]any{
		"type": "file",
		"file": map[string]any{
			"filename":  cmp.Or(att.Filename, "attachment"),
			"file_data": fmt.Sprintf("data:%s;base64,%s", att.MediaType, att.Data),
		},
	}, nil
}

func (p *openAICompatibleProvider) GenerateText(ctx context.Context, req TextRequest) (TextStep, error) {
	body, err := p.buildBody(req, false)
	if err != nil {
		return TextStep{}, err
	}

	headers := p.headers(req)
	raw, err := doJSONRequest(ctx, p.client, p.name, p.endpoint(), headers, body, req.Timeout)
	if err != nil {
		return TextStep{}, err
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return TextStep{}, &ProviderError{Provider: p.name, Message: fmt.Sprintf("decoding response: %v", err), Err: err}
	}
	if err := p.responseError(headers, parsed); err != nil {
		return TextStep{}, err
	}

	step := TextStep{
		Provider:   p.name,
		Model:      stringField(parsed, "model"),
		ResponseID: stringField(parsed, "id"),
		Usage:      parseChatCompletionsUsage(mapField(parsed, "usage")),
		RawUsage:   rawUsage(mapField(parsed, "usage")),
		Raw:        jsontext.Value(raw),
	}
	if step.Model == "" {
		step.Model = req.Model
	}

	if choices := sliceField(parsed, "choices"); len(choices) > 0 {
		if ch, ok := choices[0].(map[string]any); ok {
			msg := mapField(ch, "message")
			text, refused := chatContent(msg)
			step.Text = text
			step.FinishReason = mapChatFinishReason(stringField(ch, "finish_reason"), refused)
			if msg != nil {
				step.Reasoning = stringField(msg, "reasoning_content")
				for _, tcRaw := range sliceField(msg, "tool_calls") {
					if tc, ok := tcRaw.(map[string]any); ok {
						fn := mapField(tc, "function")
						args := strings.TrimSpace(stringField(fn, "arguments"))
						if args == "" {
							args = "{}"
						}
						step.ToolCalls = append(step.ToolCalls, ToolCall{
							ID:        stringField(tc, "id"),
							Name:      stringField(fn, "name"),
							Arguments: jsontext.Value(args),
						})
					}
				}
			}
		}
	}
	return step, nil
}

func (p *openAICompatibleProvider) StreamText(ctx context.Context, req TextRequest) iter.Seq2[StreamChunk, error] {
	return func(yield func(StreamChunk, error) bool) {
		body, err := p.buildBody(req, true)
		if err != nil {
			yield(StreamChunk{}, err)
			return
		}

		headers := p.headers(req)
		res, cancel, err := openSSERequest(ctx, p.client, p.name, p.endpoint(), headers, body, req.Timeout)
		if err != nil {
			yield(StreamChunk{}, err)
			return
		}
		defer res.Body.Close()
		defer cancel()

		var (
			calls        []*partialToolCall
			responseID   string
			model        = req.Model
			usage        map[string]any
			finishReason = "stop"
			refused      bool
			finished     bool
		)

		for ev, sseErr := range httpclient.Events(res.Body) {
			if sseErr != nil {
				yield(StreamChunk{}, &ProviderError{Provider: p.name, Message: sseErr.Error(), Retryable: errors.Is(sseErr, errTimedOut), Err: sseErr})
				return
			}
			data := strings.TrimSpace(ev.Data)
			if data == "" {
				continue
			}
			if data == "[DONE]" {
				finished = true
				break
			}

			var payload map[string]any
			if err := json.Unmarshal([]byte(data), &payload); err != nil {
				yield(StreamChunk{}, &ProviderError{Provider: p.name, Message: fmt.Sprintf("invalid SSE JSON: %v", err), Err: err})
				return
			}
			if err := p.responseError(headers, payload); err != nil {
				yield(StreamChunk{}, err)
				return
			}

			if id := stringField(payload, "id"); id != "" {
				responseID = id
			}
			if m := stringField(payload, "model"); m != "" {
				model = m
			}
			if u := mapField(payload, "usage"); u != nil {
				usage = u
			}

			for _, chRaw := range sliceField(payload, "choices") {
				ch, ok := chRaw.(map[string]any)
				if !ok {
					continue
				}
				if fr := stringField(ch, "finish_reason"); fr != "" {
					finishReason = fr
					finished = true
				}
				delta := mapField(ch, "delta")
				content, isRefusal := chatContent(delta)
				refused = refused || isRefusal
				if content != "" {
					if !yield(StreamChunk{Kind: ChunkTextDelta, Delta: content}, nil) {
						return
					}
				}
				if reason := stringField(delta, "reasoning_content"); reason != "" {
					if !yield(StreamChunk{Kind: ChunkReasoningDelta, Delta: reason}, nil) {
						return
					}
				}
				for _, tcRaw := range sliceField(delta, "tool_calls") {
					tc, ok := tcRaw.(map[string]any)
					if !ok {
						continue
					}
					fn := mapField(tc, "function")
					id, name := stringField(tc, "id"), stringField(fn, "name")
					index, hasIndex := tc["index"].(float64)

					call := continuedToolCall(calls, index, hasIndex, id, name)
					if call == nil {
						if !hasIndex {
							index = float64(len(calls))
						}
						call = &partialToolCall{index: index}
						calls = append(calls, call)
					}
					if call.id == "" {
						call.id = id
					}
					if name != "" {
						call.name = name
					}
					if argDelta := stringField(fn, "arguments"); argDelta != "" {
						call.args.WriteString(argDelta)
						if !yield(StreamChunk{
							Kind:     ChunkToolCallDelta,
							CallID:   call.id,
							ToolName: call.name,
							Delta:    argDelta,
						}, nil) {
							return
						}
					}
				}
			}
		}

		if !finished {
			return
		}

		for _, call := range calls {
			args := strings.TrimSpace(call.args.String())
			if args == "" {
				args = "{}"
			}
			tc := ToolCall{ID: call.id, Name: call.name, Arguments: jsontext.Value(args)}
			if !yield(StreamChunk{Kind: ChunkToolCall, ToolCall: &tc}, nil) {
				return
			}
		}

		parsed := parseChatCompletionsUsage(usage)
		if !yield(StreamChunk{Kind: ChunkUsage, Usage: &parsed, RawUsage: rawUsage(usage)}, nil) {
			return
		}
		yield(StreamChunk{
			Kind:         ChunkFinish,
			FinishReason: mapChatFinishReason(finishReason, refused),
			ResponseID:   responseID,
			Model:        model,
		}, nil)
	}
}

func (p *openAICompatibleProvider) responseError(headers map[string]string, payload map[string]any) error {
	classify := func(body map[string]any) error {
		status := int(floatField(mapField(body, "error"), "code"))
		if status < 400 || status > 599 {
			status = http.StatusInternalServerError
		}

		return classifyHTTPError(p.name, headers, status, nil, mustMarshalRaw(body))
	}

	if payload["error"] != nil || stringField(payload, "type") == "error" {
		return classify(payload)
	}
	for _, raw := range sliceField(payload, "choices") {
		if choice, ok := raw.(map[string]any); ok && choice["error"] != nil {
			return classify(choice)
		}
	}

	return nil
}

type partialToolCall struct {
	index float64
	id    string
	name  string
	args  strings.Builder
}

// continuedToolCall returns the call a delta continues, or nil when the delta starts a new call.
// Some servers omit index or send the same one for every call, so a function named under a new ID is a new call.
func continuedToolCall(calls []*partialToolCall, index float64, hasIndex bool, id, name string) *partialToolCall {
	var latest *partialToolCall
	for _, call := range calls {
		if hasIndex && call.index != index {
			continue
		}
		if id != "" && call.id == id {
			return call
		}
		latest = call
	}

	if id != "" && name != "" {
		return nil
	}
	return latest
}

func parseChatCompletionsUsage(u map[string]any) Usage {
	if u == nil {
		return Usage{}
	}
	var cached, reasoning uint64
	if d := mapField(u, "prompt_tokens_details"); d != nil {
		cached = uint64Field(d, "cached_tokens")
	}
	if d := mapField(u, "completion_tokens_details"); d != nil {
		reasoning = uint64Field(d, "reasoning_tokens")
	}
	return Usage{
		InputTokens:     uint64Field(u, "prompt_tokens"),
		OutputTokens:    uint64Field(u, "completion_tokens"),
		CacheReadTokens: cached,
		ReasoningTokens: reasoning,
	}
}

func chatContent(message map[string]any) (text string, refused bool) {
	if refusal := stringField(message, "refusal"); refusal != "" {
		return refusal, true
	}
	// Some endpoints, such as Cloudflare Workers AI, send numeric text as a JSON number.
	if number, ok := message["content"].(float64); ok {
		return strconv.FormatFloat(number, 'f', -1, 64), false
	}
	return stringField(message, "content"), false
}

func mapChatFinishReason(r string, refused bool) FinishReason {
	switch {
	case r == "tool_calls" || r == "function_call":
		return FinishToolCalls
	case r == "length":
		return FinishLength
	case r == "content_filter" || refused:
		return FinishContentFilter
	case r == "stop":
		return FinishStop
	default:
		return FinishOther
	}
}
