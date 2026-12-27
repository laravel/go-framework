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
	"go.laravel.com/str"
)

type geminiProvider struct {
	name   string
	cfg    config.AIGemini
	client *http.Client
}

func newGeminiProvider(name string, cfg config.AIGemini, client *http.Client) *geminiProvider {
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://generativelanguage.googleapis.com"
	}
	if cfg.DefaultModel == "" {
		cfg.DefaultModel = "gemini-4-hydrogen"
	}
	if cfg.CheapestModel == "" {
		cfg.CheapestModel = "gemini-3.5-flash-lite"
	}
	if cfg.SmartestModel == "" {
		cfg.SmartestModel = "gemini-4-carbon"
	}
	return &geminiProvider{name: name, cfg: cfg, client: client}
}

func (p *geminiProvider) Name() string { return p.name }

func (p *geminiProvider) DefaultModel(model Model) string {
	return model.selectTier(p.cfg.CheapestModel, p.cfg.DefaultModel, p.cfg.SmartestModel)
}

func (p *geminiProvider) v1betaBase() string {
	base := trimTrailingSlash(p.cfg.BaseURL)
	if !strings.HasSuffix(base, "/v1beta") {
		base += "/v1beta"
	}
	return base
}

func (p *geminiProvider) endpoint(stream bool) string {
	base := p.v1betaBase()
	if stream {
		return base + "/interactions?alt=sse"
	}
	return base + "/interactions"
}

func (p *geminiProvider) headers(req TextRequest) (map[string]string, error) {
	if p.cfg.APIKey == "" {
		return nil, fmt.Errorf("ai: provider %q has no API key configured", p.name)
	}
	h := map[string]string{
		"x-goog-api-key": p.cfg.APIKey,
	}
	maps.Copy(h, p.cfg.Headers)
	maps.Copy(h, req.Headers)
	return h, nil
}

func (p *geminiProvider) buildBody(req TextRequest, stream bool) (map[string]any, error) {
	body := map[string]any{
		"model": req.Model,
		"store": false,
		"input": encodeGeminiInput(p.name, req.Messages),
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
		body["system_instruction"] = strings.Join(sysParts, "\n\n")
	}

	if len(req.Tools) > 0 {
		tools, err := encodeGeminiTools(req.Tools)
		if err != nil {
			return nil, err
		}
		if len(tools) > 0 {
			body["tools"] = tools
		}
	}

	if req.OutputSchema != nil && len(req.OutputSchema.Raw) > 0 {
		body["response_format"] = map[string]any{
			"type":      "text",
			"mime_type": "application/json",
			"schema":    convertGeminiSchema(req.OutputSchema.Raw),
		}
	}

	genConfig := map[string]any{}
	if req.MaxOutputTokens != nil && *req.MaxOutputTokens > 0 {
		genConfig["max_output_tokens"] = *req.MaxOutputTokens
	}
	if req.Temperature != nil {
		genConfig["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		genConfig["top_p"] = *req.TopP
	}
	if len(req.StopSequences) > 0 {
		genConfig["stop_sequences"] = req.StopSequences
	}
	if level := encodeGeminiThinkingLevel(req.Reasoning); level != "" {
		genConfig["thinking_level"] = level
	}
	if tc := encodeGeminiToolChoice(req.ToolChoice); tc != nil {
		genConfig["tool_choice"] = tc
	}
	if len(genConfig) > 0 {
		body["generation_config"] = genConfig
	}

	req.applyOptions(body, p.name)

	return body, nil
}

func (p *geminiProvider) GenerateText(ctx context.Context, req TextRequest) (TextStep, error) {
	headers, err := p.headers(req)
	if err != nil {
		return TextStep{}, err
	}
	body, err := p.buildBody(req, false)
	if err != nil {
		return TextStep{}, err
	}
	raw, err := doJSONRequest(ctx, p.client, p.name, p.endpoint(false), headers, body, req.Timeout)
	if err != nil {
		return TextStep{}, err
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return TextStep{}, &ProviderError{Provider: p.name, Message: fmt.Sprintf("decoding Gemini response: %v", err), Err: err}
	}
	if errObj := mapField(parsed, "error"); errObj != nil {
		return TextStep{}, classifyHTTPError(p.name, headers, 500, nil, raw)
	}
	return parseGeminiResponse(p.name, req.Model, parsed, raw), nil
}

func (p *geminiProvider) StreamText(ctx context.Context, req TextRequest) iter.Seq2[StreamChunk, error] {
	return func(yield func(StreamChunk, error) bool) {
		headers, err := p.headers(req)
		if err != nil {
			yield(StreamChunk{}, err)
			return
		}
		body, err := p.buildBody(req, true)
		if err != nil {
			yield(StreamChunk{}, err)
			return
		}
		res, cancel, err := openSSERequest(ctx, p.client, p.name, p.endpoint(true), headers, body, req.Timeout)
		if err != nil {
			yield(StreamChunk{}, err)
			return
		}
		defer res.Body.Close()
		defer cancel()

		var (
			model            = req.Model
			responseID       string
			streamedText     strings.Builder
			emittedCalls     = map[string]bool{}
			finalInteraction map[string]any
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
				yield(StreamChunk{}, &ProviderError{Provider: p.name, Message: fmt.Sprintf("invalid Gemini SSE JSON: %v", err), Err: err})
				return
			}

			evType := stringField(payload, "event_type")
			if evType == "error" || mapField(payload, "error") != nil {
				yield(StreamChunk{}, classifyHTTPError(p.name, headers, 500, nil, []byte(data)))
				return
			}

			if inter := mapField(payload, "interaction"); inter != nil {
				if id := stringField(inter, "id"); id != "" {
					responseID = id
				}
				if m := stringField(inter, "model"); m != "" {
					model = m
				}
			}
			if m := stringField(payload, "model"); m != "" {
				model = m
			}

			if evType == "interaction.completed" || evType == "interaction.complete" {
				if inter := mapField(payload, "interaction"); inter != nil {
					finalInteraction = inter
				} else {
					finalInteraction = payload
				}
				break
			}

			if delta := mapField(payload, "delta"); delta != nil {
				switch stringField(delta, "type") {
				case "text":
					if t := stringField(delta, "text"); t != "" {
						streamedText.WriteString(t)
						if !yield(StreamChunk{Kind: ChunkTextDelta, Delta: t}, nil) {
							return
						}
					}
				case "thought", "thought_summary":
					piece := stringField(delta, "text")
					if piece == "" {
						if c := mapField(delta, "content"); c != nil {
							piece = stringField(c, "text")
						}
					}
					if piece != "" {
						if !yield(StreamChunk{Kind: ChunkReasoningDelta, Delta: piece}, nil) {
							return
						}
					}
				case "function_call":
					id := stringField(delta, "id")
					if id == "" {
						id = str.UUID7()
					}
					name := stringField(delta, "name")
					if name != "" && !emittedCalls[id] {
						emittedCalls[id] = true
						tc := ToolCall{
							ID:        id,
							Name:      name,
							Arguments: encodeGeminiArguments(delta["arguments"]),
						}
						if !yield(StreamChunk{Kind: ChunkToolCall, ToolCall: &tc}, nil) {
							return
						}
					}
				}
			}
		}

		if finalInteraction == nil {
			return
		}

		parsed := parseGeminiResponse(p.name, model, finalInteraction, nil)
		if parsed.ResponseID != "" {
			responseID = parsed.ResponseID
		}
		if parsed.Model != "" {
			model = parsed.Model
		}
		for _, tc := range parsed.ToolCalls {
			if !emittedCalls[tc.ID] {
				emittedCalls[tc.ID] = true
				c := tc
				if !yield(StreamChunk{Kind: ChunkToolCall, ToolCall: &c}, nil) {
					return
				}
			}
		}
		useStreamedText := streamedText.Len() > 0 && streamedText.String() != parsed.Text
		for _, rb := range parsed.ReplayBlocks {
			if useStreamedText && rb.Kind == "model_output" {
				continue
			}
			r := rb
			if !yield(StreamChunk{Kind: ChunkReplayBlock, ReplayBlock: &r}, nil) {
				return
			}
		}
		for _, cit := range parsed.Citations {
			c := cit
			if !yield(StreamChunk{Kind: ChunkCitation, Citation: &c}, nil) {
				return
			}
		}

		if !yield(StreamChunk{Kind: ChunkUsage, Usage: &parsed.Usage, RawUsage: parsed.RawUsage}, nil) {
			return
		}
		yield(StreamChunk{
			Kind:         ChunkFinish,
			FinishReason: parsed.FinishReason,
			ResponseID:   responseID,
			Model:        model,
		}, nil)
	}
}

func parseGeminiResponse(provider, fallbackModel string, payload map[string]any, raw []byte) TextStep {
	step := TextStep{
		Provider:   provider,
		Model:      stringField(payload, "model"),
		ResponseID: stringField(payload, "id"),
		Usage:      parseGeminiUsage(payload),
		RawUsage:   rawUsage(mapField(payload, "usage")),
		Raw:        jsontext.Value(raw),
	}
	if step.Model == "" {
		step.Model = fallbackModel
	}

	var textBuf, reasonBuf strings.Builder

	// Primary Gemini Interactions format: `steps` array.
	steps := sliceField(payload, "steps")
	for _, sRaw := range steps {
		sObj, ok := sRaw.(map[string]any)
		if !ok {
			continue
		}
		kind := stringField(sObj, "type")
		switch kind {
		case "user_input", "function_result":
			continue
		case "model_output":
			appendGeminiOutputText(&textBuf, sObj)
		case "thought":
			if blocks := sliceField(sObj, "summary"); len(blocks) > 0 {
				for _, blkRaw := range blocks {
					if blk, ok := blkRaw.(map[string]any); ok {
						reasonBuf.WriteString(stringField(blk, "text"))
					}
				}
			}
		case "function_call":
			id := stringField(sObj, "id")
			if id == "" {
				id = str.UUID7()
				sObj["id"] = id
			}
			step.ToolCalls = append(step.ToolCalls, ToolCall{
				ID:        id,
				Name:      stringField(sObj, "name"),
				Arguments: encodeGeminiArguments(sObj["arguments"]),
			})
		}
		step.ReplayBlocks = append(step.ReplayBlocks, ReplayBlock{Provider: provider, Kind: kind, Data: mustMarshalRaw(sObj)})
	}

	// Alternate / legacy Gemini Interactions `outputs` array fallback.
	outputs := sliceField(payload, "outputs")
	if len(steps) == 0 {
		for _, oRaw := range outputs {
			oObj, ok := oRaw.(map[string]any)
			if !ok {
				continue
			}
			switch stringField(oObj, "type") {
			case "text":
				textBuf.WriteString(stringField(oObj, "text"))
			case "thought":
				if blocks := sliceField(oObj, "summary"); len(blocks) > 0 {
					for _, blkRaw := range blocks {
						if blk, ok := blkRaw.(map[string]any); ok {
							reasonBuf.WriteString(stringField(blk, "text"))
						}
					}
				} else {
					reasonBuf.WriteString(stringField(oObj, "text"))
				}
			case "function_call":
				id := stringField(oObj, "id")
				if id == "" {
					id = str.UUID7()
				}
				step.ToolCalls = append(step.ToolCalls, ToolCall{
					ID:        id,
					Name:      stringField(oObj, "name"),
					Arguments: encodeGeminiArguments(oObj["arguments"]),
				})
			}
		}
	}

	step.Text = textBuf.String()
	step.Reasoning = reasonBuf.String()
	step.Citations = extractGeminiCitations(steps, outputs)
	step.FinishReason = mapGeminiFinishReason(payload, len(step.ToolCalls) > 0)
	return step
}

func appendGeminiOutputText(text *strings.Builder, output map[string]any) {
	for _, part := range sliceField(output, "content") {
		if block, ok := part.(map[string]any); ok {
			text.WriteString(stringField(block, "text"))
		}
	}
}

func extractGeminiCitations(groups ...[]any) []Citation {
	seen := map[string]bool{}
	var out []Citation
	collect := func(anns []any) {
		for _, aRaw := range anns {
			ann, ok := aRaw.(map[string]any)
			if !ok || stringField(ann, "type") != "url_citation" {
				continue
			}
			u := stringField(ann, "url")
			if u == "" || seen[u] {
				continue
			}
			seen[u] = true
			out = append(out, Citation{
				Title: stringField(ann, "title"),
				URL:   u,
			})
		}
	}
	for _, items := range groups {
		for _, sRaw := range items {
			sObj, ok := sRaw.(map[string]any)
			if !ok {
				continue
			}
			collect(sliceField(sObj, "annotations"))
			for _, blkRaw := range sliceField(sObj, "content") {
				if blk, ok := blkRaw.(map[string]any); ok {
					collect(sliceField(blk, "annotations"))
				}
			}
		}
	}
	return out
}

func parseGeminiUsage(payload map[string]any) Usage {
	u := mapField(payload, "usage")
	if u == nil {
		return Usage{}
	}
	thought := uint64Field(u, "total_thought_tokens")
	output := saturatingAdd(uint64Field(u, "total_output_tokens"), thought)
	return Usage{
		InputTokens:     uint64Field(u, "total_input_tokens"),
		OutputTokens:    output,
		CacheReadTokens: uint64Field(u, "total_cached_tokens"),
		ReasoningTokens: thought,
	}
}

func mapGeminiFinishReason(payload map[string]any, hasToolCalls bool) FinishReason {
	status := stringField(payload, "status")
	if status == "incomplete" {
		return FinishLength
	}
	if hasToolCalls {
		return FinishToolCalls
	}
	switch status {
	case "completed":
		return FinishStop
	case "requires_action":
		return FinishToolCalls
	case "failed":
		return FinishError
	default:
		return FinishStop
	}
}

func encodeGeminiArguments(v any) jsontext.Value {
	if v == nil {
		return jsontext.Value("{}")
	}
	if s, ok := v.(string); ok {
		s = strings.TrimSpace(s)
		if s == "" {
			return jsontext.Value("{}")
		}
		return jsontext.Value(s)
	}
	return mustMarshalRaw(v)
}

func encodeGeminiInput(provider string, messages []Message) []map[string]any {
	var input []map[string]any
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
						content = append(content, map[string]any{"type": "text", "text": part.Text})
					}
				case PartAttachment:
					if part.Attachment != nil {
						content = append(content, encodeGeminiAttachment(*part.Attachment))
					}
				}
			}
			if len(content) > 0 {
				input = append(input, map[string]any{
					"type":    "user_input",
					"content": content,
				})
			}
		case RoleAssistant:
			input = append(input, encodeGeminiAssistant(provider, msg)...)
		case RoleTool:
			for _, res := range msg.ToolResults() {
				input = append(input, map[string]any{
					"type":    "function_result",
					"name":    res.Name,
					"call_id": res.CallID,
					"result":  []any{map[string]any{"type": "text", "text": string(res.Output)}},
				})
			}
		}
	}
	return input
}

func encodeGeminiAssistant(provider string, msg Message) []map[string]any {
	var steps []map[string]any
	var replayedText strings.Builder
	calls := msg.ToolCalls()
	for _, part := range msg.Parts {
		if part.Kind != PartReplay || part.Replay == nil || (part.Replay.Provider != "" && part.Replay.Provider != provider) {
			continue
		}
		var block map[string]any
		if err := json.Unmarshal(part.Replay.Data, &block); err != nil || block == nil {
			continue
		}

		switch stringField(block, "type") {
		case "model_output":
			appendGeminiOutputText(&replayedText, block)
		case "function_call":
			if len(calls) > 0 {
				maps.Copy(block, encodeGeminiToolCall(calls[0]))
				calls = calls[1:]
			}
		}
		steps = append(steps, block)
	}

	if text := msg.Text(); text != replayedText.String() {
		pos := 0
		for pos < len(steps) && steps[pos]["type"] != "model_output" && steps[pos]["type"] != "function_call" {
			pos++
		}
		steps = slices.DeleteFunc(steps, func(block map[string]any) bool {
			return block["type"] == "model_output"
		})
		if text != "" {
			steps = slices.Insert(steps, pos, map[string]any{
				"type":    "model_output",
				"content": []any{map[string]any{"type": "text", "text": text}},
			})
		}
	}
	for _, call := range calls {
		steps = append(steps, encodeGeminiToolCall(call))
	}
	return steps
}

func encodeGeminiToolCall(call ToolCall) map[string]any {
	var args any = map[string]any{}
	if len(call.Arguments) > 0 {
		_ = json.Unmarshal(call.Arguments, &args)
	}
	return map[string]any{
		"type":      "function_call",
		"id":        call.ID,
		"name":      call.Name,
		"arguments": args,
	}
}

func geminiAttachmentType(att Attachment) string {
	switch {
	case att.IsImage():
		return "image"
	case strings.HasPrefix(att.MediaType, "audio/"):
		return "audio"
	case strings.HasPrefix(att.MediaType, "video/"):
		return "video"
	default:
		return "document"
	}
}

func encodeGeminiAttachment(att Attachment) map[string]any {
	kind := geminiAttachmentType(att)
	if att.Kind == AttachmentURL {
		return map[string]any{
			"type":      kind,
			"mime_type": att.MediaType,
			"uri":       att.URL,
		}
	}
	return map[string]any{
		"type":      kind,
		"mime_type": att.MediaType,
		"data":      att.Data,
	}
}

func encodeGeminiTools(tools []ToolSpec) ([]map[string]any, error) {
	var out []map[string]any
	for _, t := range tools {
		switch t.Kind {
		case ToolKindFunction, ToolKindClient:
			def := map[string]any{
				"type":        "function",
				"name":        t.Name,
				"description": t.Description,
			}
			if props, ok := t.Schema.Raw["properties"].(map[string]any); ok && len(props) > 0 {
				def["parameters"] = convertGeminiSchema(t.Schema.Raw)
			}
			out = append(out, def)
		case ToolKindWebSearch:
			if t.Config["allowed_domains"] != nil || t.Config["blocked_domains"] != nil {
				return nil, fmt.Errorf("ai: Gemini doesn't support domain filters for web search")
			}
			out = append(out, map[string]any{"type": "google_search"})
		case ToolKindWebFetch:
			out = append(out, map[string]any{"type": "url_context"})
		case ToolKindCodeExecution:
			out = append(out, map[string]any{"type": "code_execution"})
		case ToolKindFileSearch:
			if ids, ok := t.Config["vector_store_ids"]; ok {
				out = append(out, map[string]any{
					"type":                    "file_search",
					"file_search_store_names": ids,
				})
			}
		}
	}
	return out, nil
}

func encodeGeminiThinkingLevel(effort ReasoningEffort) string {
	switch effort {
	case ReasoningMinimal:
		return "minimal"
	case ReasoningLow:
		return "low"
	case ReasoningMedium:
		return "medium"
	case ReasoningHigh, ReasoningMax:
		return "high"
	default:
		return ""
	}
}

func encodeGeminiToolChoice(choice ToolChoice) any {
	switch choice.Kind {
	case "auto":
		return "auto"
	case "none":
		return "none"
	case "required":
		return "any"
	case "tool":
		return map[string]any{
			"allowed_tools": map[string]any{
				"mode":  "any",
				"tools": []string{choice.Name},
			},
		}
	default:
		return nil
	}
}

func convertGeminiSchema(node map[string]any) map[string]any {
	out := cloneMap(node)
	delete(out, "additionalProperties")
	if props, ok := out["properties"].(map[string]any); ok {
		for k, v := range props {
			if sub, ok := v.(map[string]any); ok {
				props[k] = convertGeminiSchema(sub)
			}
		}
	}
	if items, ok := out["items"].(map[string]any); ok {
		out["items"] = convertGeminiSchema(items)
	}
	return out
}
