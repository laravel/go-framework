package ai

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"
)

func (p *geminiProvider) DefaultEmbeddingModel() string {
	if p.cfg.EmbeddingModel != "" {
		return p.cfg.EmbeddingModel
	}
	return "gemini-embedding-2"
}

func (p *geminiProvider) DefaultEmbeddingDimensions() int { return p.cfg.EmbeddingDimensions }
func (p *geminiProvider) MaxEmbeddingBatchSize() int      { return 100 }

func (p *geminiProvider) DefaultClassificationModel() string {
	if p.cfg.ClassificationModel != "" {
		return p.cfg.ClassificationModel
	}
	return "gemini-decision-2"
}

func (p *geminiProvider) DefaultImageModel() string {
	if p.cfg.ImageModel != "" {
		return p.cfg.ImageModel
	}
	return "gemini-nano-banana-3"
}

func (p *geminiProvider) DefaultAudioModel() string {
	if p.cfg.AudioModel != "" {
		return p.cfg.AudioModel
	}
	return "gemini-3.8-flash-lite-tts"
}

func (p *geminiProvider) DefaultTranscriptionModel() string {
	if p.cfg.TranscriptionModel != "" {
		return p.cfg.TranscriptionModel
	}
	return "gemini-3.5-transcribe"
}

func (p *geminiProvider) v1betaBase() string {
	base := trimTrailingSlash(p.cfg.BaseURL)
	if !strings.HasSuffix(base, "/v1beta") {
		base += "/v1beta"
	}
	return base
}

func (p *geminiProvider) apiKeyHeaders(reqHeaders map[string]string) (map[string]string, error) {
	if p.cfg.APIKey == "" {
		return nil, fmt.Errorf("ai: provider %q has no GEMINI_API_KEY configured", p.name)
	}
	return mergeHeaders(p.cfg.Headers, reqHeaders, map[string]string{"x-goog-api-key": p.cfg.APIKey}), nil
}

// --- Gemini Embeddings ---

func (p *geminiProvider) Embed(ctx context.Context, req EmbeddingRequest) (*EmbeddingProviderResponse, error) {
	headers, err := p.apiKeyHeaders(req.Headers)
	if err != nil {
		return nil, err
	}
	if len(req.Inputs) == 0 {
		return &EmbeddingProviderResponse{Embeddings: []Embedding{}, Model: req.Model}, nil
	}

	batch := len(req.Inputs) > 1
	modelPath := strings.TrimPrefix(req.Model, "models/")
	modelName := "models/" + modelPath

	var body any
	if batch {
		items := make([]map[string]any, 0, len(req.Inputs))
		for _, in := range req.Inputs {
			entry, err := p.buildGeminiEmbedEntry(modelName, in, req)
			if err != nil {
				return nil, err
			}
			items = append(items, entry)
		}
		body = map[string]any{"requests": items}
	} else {
		entry, err := p.buildGeminiEmbedEntry(modelName, req.Inputs[0], req)
		if err != nil {
			return nil, err
		}
		body = entry
	}

	action := "embedContent"
	if batch {
		action = "batchEmbedContents"
	}
	endpoint := fmt.Sprintf("%s/models/%s:%s", p.v1betaBase(), modelPath, action)
	raw, err := doJSONRequest(ctx, p.client, p.name, endpoint, headers, body, req.Timeout)
	if err != nil {
		return nil, err
	}

	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, &ProviderError{Provider: p.name, Message: fmt.Sprintf("invalid Gemini embeddings JSON: %v", err)}
	}

	var embeddings []Embedding
	if batch {
		list := sliceField(payload, "embeddings")
		if len(list) == 0 {
			return nil, &ProviderError{Provider: p.name, Message: "Gemini batch embeddings response missing `embeddings` array"}
		}
		embeddings = make([]Embedding, 0, len(list))
		for _, item := range list {
			obj, _ := item.(map[string]any)
			vec, err := parseGeminiEmbeddingValues(p.name, obj)
			if err != nil {
				return nil, err
			}
			embeddings = append(embeddings, vec)
		}
	} else {
		obj := mapField(payload, "embedding")
		if obj == nil {
			return nil, &ProviderError{Provider: p.name, Message: "Gemini embeddings response missing `embedding` object"}
		}
		vec, err := parseGeminiEmbeddingValues(p.name, obj)
		if err != nil {
			return nil, err
		}
		embeddings = []Embedding{vec}
	}

	var inputTokens uint64
	if um := mapField(payload, "usageMetadata"); um != nil {
		inputTokens = firstUint64Field(um, "promptTokenCount", "totalTokenCount")
	}

	return &EmbeddingProviderResponse{
		Embeddings: embeddings,
		Usage:      Usage{InputTokens: inputTokens},
		Model:      req.Model,
	}, nil
}

func (p *geminiProvider) buildGeminiEmbedEntry(modelName string, input EmbeddingInput, req EmbeddingRequest) (map[string]any, error) {
	entry := maps.Clone(req.ProviderOptions)
	if entry == nil {
		entry = map[string]any{}
	}

	var parts []map[string]any
	switch modelName {
	case "models/gemini-embedding-2", "models/gemini-embedding-2-preview":
		title, _ := entry["title"].(string)
		delete(entry, "title")
		delete(entry, "taskType")
		if input.IsTextOnly() {
			if title == "" {
				title = "none"
			}
			parts = []map[string]any{{"text": geminiEmbeddingPrompt(req.Purpose, input.Text, title)}}
		} else {
			var err error
			parts, err = encodeGeminiEmbeddingParts(p.name, input)
			if err != nil {
				return nil, err
			}
		}
	default:
		if modelName == "models/gemini-embedding-001" && !input.IsTextOnly() {
			return nil, &ProviderError{Provider: p.name, Message: "gemini-embedding-001 only supports text; use gemini-embedding-2 for attachments"}
		}
		if tt := encodeGeminiTaskType(req.Purpose); tt != "" {
			if _, ok := entry["taskType"]; !ok {
				entry["taskType"] = tt
			}
		}
		var err error
		parts, err = encodeGeminiEmbeddingParts(p.name, input)
		if err != nil {
			return nil, err
		}
	}

	entry["model"] = modelName
	entry["content"] = map[string]any{"parts": parts}
	if req.Dimensions > 0 {
		entry["outputDimensionality"] = req.Dimensions
	}
	return entry, nil
}

func geminiEmbeddingPrompt(purpose EmbeddingPurpose, text, title string) string {
	switch purpose {
	case PurposeDefault:
		return text
	case PurposeDocument:
		return fmt.Sprintf("title: %s | text: %s", title, text)
	case PurposeQuery:
		return fmt.Sprintf("task: search result | query: %s", text)
	case PurposeCodeQuery:
		return fmt.Sprintf("task: code retrieval | query: %s", text)
	case PurposeSemanticSimilarity:
		return fmt.Sprintf("task: sentence similarity | query: %s", text)
	case PurposeClassification:
		return fmt.Sprintf("task: classification | query: %s", text)
	case PurposeClustering:
		return fmt.Sprintf("task: clustering | query: %s", text)
	default:
		return text
	}
}

func encodeGeminiTaskType(purpose EmbeddingPurpose) string {
	switch purpose {
	case PurposeQuery:
		return "RETRIEVAL_QUERY"
	case PurposeDocument:
		return "RETRIEVAL_DOCUMENT"
	case PurposeSemanticSimilarity:
		return "SEMANTIC_SIMILARITY"
	case PurposeClassification:
		return "CLASSIFICATION"
	case PurposeClustering:
		return "CLUSTERING"
	case PurposeCodeQuery:
		return "CODE_RETRIEVAL_QUERY"
	default:
		return ""
	}
}

func encodeGeminiEmbeddingParts(provider string, in EmbeddingInput) ([]map[string]any, error) {
	var parts []map[string]any
	if in.Text != "" {
		parts = append(parts, map[string]any{"text": in.Text})
	}
	for _, att := range in.Attachments {
		if att.Data != "" {
			parts = append(parts, map[string]any{
				"inline_data": map[string]any{
					"mime_type": att.MediaType,
					"data":      att.Data,
				},
			})
		} else if att.URL != "" {
			parts = append(parts, map[string]any{
				"file_data": map[string]any{
					"mime_type": att.MediaType,
					"file_uri":  att.URL,
				},
			})
		} else {
			return nil, &ProviderError{Provider: provider, Message: "embedding attachment was not resolved before encoding"}
		}
	}
	return parts, nil
}

func parseGeminiEmbeddingValues(provider string, obj map[string]any) (Embedding, error) {
	if obj == nil {
		return nil, &ProviderError{Provider: provider, Message: "Gemini embedding entry missing values"}
	}
	return decodeEmbeddingJSONValue(provider, obj["values"])
}

// --- Gemini Classification ---

func (p *geminiProvider) Classify(ctx context.Context, req ClassificationRequest) (*ClassificationProviderResponse, error) {
	headers, err := p.apiKeyHeaders(req.Headers)
	if err != nil {
		return nil, err
	}
	input, err := encodeGeminiDecisionInput(p.name, req.Input)
	if err != nil {
		return nil, err
	}
	body := maps.Clone(req.ProviderOptions)
	if body == nil {
		body = map[string]any{}
	}
	body["model"] = req.Model
	body["input"] = input
	body["questions"] = encodeQuestionsMap(req.Questions)

	endpoint := p.v1betaBase() + "/decisions"
	raw, err := doJSONRequest(ctx, p.client, p.name, endpoint, headers, body, req.Timeout)
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, &ProviderError{Provider: p.name, Message: fmt.Sprintf("invalid Gemini decisions JSON: %v", err)}
	}
	return parseClassificationResponse(p.name, req.Model, req.Questions, payload)
}

func encodeGeminiDecisionInput(provider string, in ClassificationInput) (any, error) {
	stateText := func() string {
		sv := in.StateValue()
		if s, ok := sv.(string); ok {
			return s
		}
		raw, _ := json.Marshal(sv)
		return string(raw)
	}
	if len(in.Attachments) == 0 {
		return stateText(), nil
	}
	var parts []map[string]any
	if txt := stateText(); txt != "" {
		parts = append(parts, map[string]any{"type": "text", "text": txt})
	}
	for _, att := range in.Attachments {
		blk, err := encodeGeminiInteractionMedia(provider, att)
		if err != nil {
			return nil, err
		}
		parts = append(parts, blk)
	}
	return parts, nil
}

// --- Gemini Images, Audio, Transcriptions ---

func (p *geminiProvider) sendInteraction(ctx context.Context, body map[string]any, reqHeaders map[string]string, timeout time.Duration) (map[string]any, error) {
	headers, err := p.apiKeyHeaders(reqHeaders)
	if err != nil {
		return nil, err
	}
	endpoint := p.v1betaBase() + "/interactions"
	raw, err := doJSONRequest(ctx, p.client, p.name, endpoint, headers, body, timeout)
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, &ProviderError{Provider: p.name, Message: fmt.Sprintf("invalid Gemini interaction JSON: %v", err)}
	}
	return payload, nil
}

func (p *geminiProvider) GenerateImage(ctx context.Context, req ImageRequest) (*ImageProviderResponse, error) {
	content := []map[string]any{{"type": "text", "text": req.Prompt}}
	for _, att := range req.Attachments {
		blk, err := encodeGeminiInteractionMedia(p.name, att)
		if err != nil {
			return nil, err
		}
		content = append(content, blk)
	}

	imageSize := "1K"
	switch req.Quality {
	case ImageQualityMedium:
		imageSize = "2K"
	case ImageQualityHigh:
		imageSize = "4K"
	}

	respFormat := map[string]any{}
	if existing, ok := req.ProviderOptions["response_format"].(map[string]any); ok {
		maps.Copy(respFormat, existing)
	}
	respFormat["type"] = "image"
	respFormat["image_size"] = imageSize
	if req.Size != "" {
		respFormat["aspect_ratio"] = string(req.Size)
	}

	body := map[string]any{"store": false}
	maps.Copy(body, req.ProviderOptions)
	body["model"] = req.Model
	body["input"] = content
	body["response_format"] = respFormat

	payload, err := p.sendInteraction(ctx, body, req.Headers, req.Timeout)
	if err != nil {
		return nil, err
	}

	blocks := geminiOutputBlocks(payload, "image")
	if len(blocks) == 0 {
		return nil, &ProviderError{Provider: p.name, Message: "no image data received from Gemini API"}
	}
	images := make([]GeneratedImage, 0, len(blocks))
	for _, blk := range blocks {
		data, err := decodeBase64Payload(p.name, stringField(blk, "data"), "image")
		if err != nil {
			return nil, err
		}
		mime := stringField(blk, "mime_type")
		if mime == "" {
			mime = "image/png"
		}
		images = append(images, NewGeneratedImage(data, mime))
	}

	return &ImageProviderResponse{
		Images: images,
		Usage:  parseGeminiImageUsage(payload),
		Model:  req.Model,
	}, nil
}

func (p *geminiProvider) GenerateAudio(ctx context.Context, req AudioRequest) (*AudioProviderResponse, error) {
	voice := "Kore"
	switch {
	case req.Voice.IsMale():
		voice = "Puck"
	case req.Voice.kind == voiceCustom && req.Voice.custom != "":
		voice = req.Voice.custom
	}

	input := req.Text
	if inst := strings.TrimSpace(req.Instructions); inst != "" {
		input = inst + "\n\n" + req.Text
	}

	genCfg := map[string]any{}
	if existing, ok := req.ProviderOptions["generation_config"].(map[string]any); ok {
		maps.Copy(genCfg, existing)
	}
	genCfg["speech_config"] = []map[string]any{{"voice": voice}}

	body := map[string]any{"store": false}
	maps.Copy(body, req.ProviderOptions)
	body["model"] = req.Model
	body["input"] = input
	body["response_format"] = map[string]any{"type": "audio"}
	body["generation_config"] = genCfg

	payload, err := p.sendInteraction(ctx, body, req.Headers, req.Timeout)
	if err != nil {
		return nil, err
	}

	blocks := geminiOutputBlocks(payload, "audio")
	if len(blocks) == 0 {
		return nil, &ProviderError{Provider: p.name, Message: "no audio data received from Gemini API"}
	}
	audioBlk := blocks[0]
	encoded := stringField(audioBlk, "data")
	if encoded == "" {
		return nil, &ProviderError{Provider: p.name, Message: "no audio data received from Gemini API"}
	}
	pcm, err := decodeBase64Payload(p.name, encoded, "audio")
	if err != nil {
		return nil, err
	}
	sampleRate := uint32(24000)
	if sr := uint64Field(audioBlk, "sample_rate"); sr > 0 {
		sampleRate = uint32(sr)
	}
	channels := uint16(1)
	if ch := uint64Field(audioBlk, "channels"); ch > 0 {
		channels = uint16(ch)
	}

	return &AudioProviderResponse{
		Bytes:    pcmToWAV(pcm, sampleRate, channels, 16),
		MimeType: "audio/wav",
		Usage:    parseGeminiUsage(payload),
		Model:    req.Model,
	}, nil
}

func (p *geminiProvider) Transcribe(ctx context.Context, req TranscriptionRequest) (*TranscriptionProviderResponse, error) {
	audioBlock, err := encodeGeminiInteractionMedia(p.name, req.Audio)
	if err != nil {
		return nil, err
	}

	if strings.Contains(req.Model, "transcribe") {
		transCfg := map[string]any{}
		if req.Language != "" {
			transCfg["language_codes"] = []string{req.Language}
		}
		if req.Diarize {
			transCfg["mode"] = map[string]any{
				"type":                    "verbatim",
				"diarization_mode":        "speaker",
				"timestamp_granularities": []string{"word"},
			}
		}
		genCfg := map[string]any{}
		if existing, ok := req.ProviderOptions["generation_config"].(map[string]any); ok {
			maps.Copy(genCfg, existing)
		}
		if len(transCfg) > 0 {
			genCfg["transcription_config"] = transCfg
		}

		body := map[string]any{"store": false}
		maps.Copy(body, req.ProviderOptions)
		body["model"] = req.Model
		body["input"] = []map[string]any{audioBlock}
		if len(genCfg) > 0 {
			body["generation_config"] = genCfg
		}

		payload, err := p.sendInteraction(ctx, body, req.Headers, req.Timeout)
		if err != nil {
			return nil, err
		}
		parsedStep := parseGeminiResponse(p.name, req.Model, payload, nil)
		steps := sliceField(payload, "steps")
		return &TranscriptionProviderResponse{
			Text:     strings.TrimSpace(parsedStep.Text),
			Segments: parseGeminiSpeakerSegments(steps),
			Usage:    TranscriptionUsage{Usage: parseGeminiUsage(payload)},
			Model:    req.Model,
		}, nil
	}

	if req.Diarize {
		prompt := "Transcribe this audio with timestamps. Return the full transcript and a list of segments. Use MM:SS or HH:MM:SS timestamps, with optional fractional seconds, for start_time and end_time."
		if req.Language != "" {
			prompt = fmt.Sprintf("Transcribe this audio with timestamps in %s. Return the full transcript and a list of segments. Use MM:SS or HH:MM:SS timestamps, with optional fractional seconds, for start_time and end_time.", req.Language)
		}
		body := map[string]any{"store": false}
		maps.Copy(body, req.ProviderOptions)
		body["model"] = req.Model
		body["input"] = []map[string]any{{"type": "text", "text": prompt}, audioBlock}
		body["response_format"] = map[string]any{
			"type":      "text",
			"mime_type": "application/json",
			"schema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"transcript": map[string]any{"type": "string"},
					"segments": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"text":       map[string]any{"type": "string"},
								"start_time": map[string]any{"type": "string"},
								"end_time":   map[string]any{"type": "string"},
							},
							"required": []string{"text", "start_time", "end_time"},
						},
					},
				},
				"required": []string{"transcript", "segments"},
			},
		}
		payload, err := p.sendInteraction(ctx, body, req.Headers, req.Timeout)
		if err != nil {
			return nil, err
		}
		parsedStep := parseGeminiResponse(p.name, req.Model, payload, nil)
		var out map[string]any
		_ = json.Unmarshal([]byte(parsedStep.Text), &out)
		var segments []TranscriptionSegment
		for _, rawSeg := range sliceField(out, "segments") {
			seg, ok := rawSeg.(map[string]any)
			if !ok {
				continue
			}
			segments = append(segments, TranscriptionSegment{
				Text:         stringField(seg, "text"),
				StartSeconds: parseGeminiTimestamp(stringField(seg, "start_time")),
				EndSeconds:   parseGeminiTimestamp(stringField(seg, "end_time")),
			})
		}
		return &TranscriptionProviderResponse{
			Text:     strings.TrimSpace(stringField(out, "transcript")),
			Segments: segments,
			Usage:    TranscriptionUsage{Usage: parseGeminiUsage(payload)},
			Model:    req.Model,
		}, nil
	}

	prompt := "Transcribe this audio. Output only the transcription text."
	if req.Language != "" {
		prompt = fmt.Sprintf("Transcribe this audio. Output only the transcription in %s.", req.Language)
	}
	body := map[string]any{"store": false}
	maps.Copy(body, req.ProviderOptions)
	body["model"] = req.Model
	body["input"] = []map[string]any{{"type": "text", "text": prompt}, audioBlock}

	payload, err := p.sendInteraction(ctx, body, req.Headers, req.Timeout)
	if err != nil {
		return nil, err
	}
	parsedStep := parseGeminiResponse(p.name, req.Model, payload, nil)
	return &TranscriptionProviderResponse{
		Text:  strings.TrimSpace(parsedStep.Text),
		Usage: TranscriptionUsage{Usage: parseGeminiUsage(payload)},
		Model: req.Model,
	}, nil
}

func encodeGeminiInteractionMedia(provider string, att Attachment) (map[string]any, error) {
	kind := "document"
	switch {
	case att.IsImage():
		kind = "image"
	case strings.HasPrefix(att.MediaType, "audio/"):
		kind = "audio"
	case strings.HasPrefix(att.MediaType, "video/"):
		kind = "video"
	}
	if att.Data != "" {
		return map[string]any{
			"type":      kind,
			"data":      att.Data,
			"mime_type": att.MediaType,
		}, nil
	}
	if att.URL != "" {
		return map[string]any{
			"type":      kind,
			"uri":       att.URL,
			"mime_type": att.MediaType,
		}, nil
	}
	return nil, &ProviderError{Provider: provider, Message: "media attachment was not resolved before encoding for Gemini"}
}

func geminiOutputBlocks(payload map[string]any, kind string) []map[string]any {
	var blocks []map[string]any
	for _, sRaw := range sliceField(payload, "steps") {
		sObj, ok := sRaw.(map[string]any)
		if !ok {
			continue
		}
		for _, bRaw := range sliceField(sObj, "content") {
			if blk, ok := bRaw.(map[string]any); ok && stringField(blk, "type") == kind && blk["data"] != nil {
				blocks = append(blocks, blk)
			}
		}
	}
	if len(blocks) == 0 {
		for _, oRaw := range sliceField(payload, "outputs") {
			if blk, ok := oRaw.(map[string]any); ok && stringField(blk, "type") == kind && blk["data"] != nil {
				blocks = append(blocks, blk)
			}
		}
	}
	return blocks
}

func parseGeminiImageUsage(payload map[string]any) ImageUsage {
	out := ImageUsage{Usage: parseGeminiUsage(payload)}
	u := mapField(payload, "usage")
	if u == nil {
		return out
	}
	findModality := func(list []any, mod string) uint64 {
		for _, item := range list {
			if m, ok := item.(map[string]any); ok && strings.EqualFold(stringField(m, "modality"), mod) {
				return uint64Field(m, "tokens")
			}
		}
		return 0
	}
	out.ImageInputTokens = findModality(sliceField(u, "input_tokens_by_modality"), "IMAGE")
	out.ImageOutputTokens = findModality(sliceField(u, "output_tokens_by_modality"), "IMAGE")
	return out
}

func parseGeminiSpeakerSegments(steps []any) []TranscriptionSegment {
	var segments []TranscriptionSegment
	for _, sRaw := range steps {
		sObj, ok := sRaw.(map[string]any)
		if !ok {
			continue
		}
		for _, bRaw := range sliceField(sObj, "content") {
			blk, ok := bRaw.(map[string]any)
			if !ok {
				continue
			}
			for _, aRaw := range sliceField(blk, "annotations") {
				ann, ok := aRaw.(map[string]any)
				if !ok || stringField(ann, "type") != "word_info" {
					continue
				}
				txt := stringField(ann, "text")
				speaker := stringField(ann, "speaker")
				start := parseGeminiTimestamp(strings.TrimSuffix(stringField(ann, "start_offset"), "s"))
				end := parseGeminiTimestamp(strings.TrimSuffix(stringField(ann, "end_offset"), "s"))

				if n := len(segments); n > 0 && segments[n-1].Speaker == speaker {
					if segments[n-1].Text != "" && txt != "" {
						segments[n-1].Text += " "
					}
					segments[n-1].Text += txt
					segments[n-1].EndSeconds = end
					continue
				}
				segments = append(segments, TranscriptionSegment{
					Text:         txt,
					Speaker:      speaker,
					StartSeconds: start,
					EndSeconds:   end,
				})
			}
		}
	}
	return segments
}

func parseGeminiTimestamp(raw string) float64 {
	s := strings.ReplaceAll(strings.TrimSpace(raw), ",", ".")
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f
	}
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0
	}
	var secs, mins, hrs float64
	secs, _ = strconv.ParseFloat(parts[len(parts)-1], 64)
	mins, _ = strconv.ParseFloat(parts[len(parts)-2], 64)
	if len(parts) == 3 {
		hrs, _ = strconv.ParseFloat(parts[0], 64)
	}
	return secs + mins*60 + hrs*3600
}
