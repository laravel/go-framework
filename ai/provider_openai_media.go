package ai

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/http"
	"sort"
	"strings"

	"go.laravel.com/config"
)

// xaiProvider generates text through openAIProvider (/v1/responses) and
// implements xAI's native image generation/editing (/v1/images/generations &
// /edits). It embeds [TextProvider] rather than openAIProvider, whose audio,
// transcription, and embedding methods would make xAI appear to support them.
type xaiProvider struct {
	TextProvider
	name   string
	cfg    config.AIXAI
	client *http.Client
}

func newXAIWrapper(name string, cfg config.AIXAI, client *http.Client) *xaiProvider {
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.x.ai/v1"
	}
	if cfg.DefaultModel == "" {
		cfg.DefaultModel = "grok-4.7"
	}
	if cfg.CheapestModel == "" {
		cfg.CheapestModel = "grok-4.20-non-reasoning"
	}
	if cfg.SmartestModel == "" {
		cfg.SmartestModel = "grok-4.7"
	}
	if cfg.ImageModel == "" {
		cfg.ImageModel = "grok-imagine-image-2.0"
	}
	text := newOpenAIProvider(name, config.AIOpenAI{
		APIKey:        cfg.APIKey,
		BaseURL:       cfg.BaseURL,
		DefaultModel:  cfg.DefaultModel,
		CheapestModel: cfg.CheapestModel,
		SmartestModel: cfg.SmartestModel,
		Headers:       cfg.Headers,
	}, client)
	return &xaiProvider{TextProvider: text, name: name, cfg: cfg, client: client}
}

func (p *xaiProvider) DefaultImageModel() string { return p.cfg.ImageModel }

func (p *xaiProvider) GenerateImage(ctx context.Context, req ImageRequest) (*ImageProviderResponse, error) {
	if req.Mask != nil {
		return nil, fmt.Errorf("ai: xAI image editing doesn't support transparency masks; use openai instead")
	}
	if p.cfg.APIKey == "" {
		return nil, fmt.Errorf("ai: provider %q has no XAI_API_KEY configured", p.name)
	}

	isEdit := len(req.Attachments) > 0
	body := maps.Clone(req.ProviderOptions)
	if body == nil {
		body = map[string]any{}
	}
	body["model"] = req.Model
	body["prompt"] = req.Prompt
	if _, ok := body["response_format"]; !ok {
		body["response_format"] = "b64_json"
	}
	if req.Size != "" {
		body["aspect_ratio"] = string(req.Size)
	}
	if req.Quality != "" {
		switch req.Quality {
		case ImageQualityLow:
			body["resolution"] = "1k"
		default:
			body["resolution"] = "2k"
		}
	}

	if len(req.Attachments) == 1 {
		u, err := xaiImageURL(req.Attachments[0])
		if err != nil {
			return nil, err
		}
		body["image"] = map[string]any{"url": u, "type": "image_url"}
	} else if len(req.Attachments) > 1 {
		imgs := make([]map[string]any, 0, len(req.Attachments))
		for _, att := range req.Attachments {
			u, err := xaiImageURL(att)
			if err != nil {
				return nil, err
			}
			imgs = append(imgs, map[string]any{"url": u, "type": "image_url"})
		}
		body["images"] = imgs
	}

	endpoint := trimTrailingSlash(p.cfg.BaseURL) + "/images/generations"
	if isEdit {
		endpoint = trimTrailingSlash(p.cfg.BaseURL) + "/images/edits"
	}
	headers := mergeHeaders(p.cfg.Headers, req.Headers, map[string]string{"Authorization": "Bearer " + p.cfg.APIKey})
	raw, err := doJSONRequest(ctx, p.client, p.name, endpoint, headers, body, req.Timeout)
	if err != nil {
		return nil, err
	}

	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, &ProviderError{Provider: p.name, Message: fmt.Sprintf("invalid xAI image JSON: %v", err)}
	}
	items := sliceField(payload, "data")
	if len(items) == 0 {
		return nil, &ProviderError{Provider: p.name, Message: "xAI image response missing `data` array"}
	}
	images := make([]GeneratedImage, 0, len(items))
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		if mod, ok := item["respect_moderation"].(bool); ok && !mod {
			return nil, &ProviderError{Provider: p.name, Message: "xAI image generation was blocked by moderation"}
		}
		encoded := stringField(item, "b64_json")
		if encoded == "" {
			return nil, &ProviderError{Provider: p.name, Message: "xAI image item missing `b64_json` field"}
		}
		data, err := decodeBase64Payload(p.name, encoded, "image")
		if err != nil {
			return nil, err
		}
		mime := stringField(item, "mime_type")
		if mime == "" {
			mime = "image/jpeg"
		}
		images = append(images, NewGeneratedImage(data, mime))
	}

	return &ImageProviderResponse{
		Images: images,
		Model:  req.Model,
	}, nil
}

func xaiImageURL(att Attachment) (string, error) {
	if att.URL != "" && att.Data == "" {
		return att.URL, nil
	}
	if att.Data != "" {
		mime := att.MediaType
		if mime == "" {
			mime = "image/png"
		}
		return "data:" + mime + ";base64," + att.Data, nil
	}
	return "", fmt.Errorf("ai: xAI image attachment was not resolved before sending")
}

// --- OpenAI Embeddings, Images, Audio, Transcriptions ---

func (p *openAIProvider) DefaultEmbeddingModel() string {
	if p.cfg.EmbeddingModel != "" {
		return p.cfg.EmbeddingModel
	}
	return "text-embedding-3-small"
}

func (p *openAIProvider) DefaultEmbeddingDimensions() int { return p.cfg.EmbeddingDimensions }
func (p *openAIProvider) MaxEmbeddingBatchSize() int      { return 2048 }

func (p *openAIProvider) DefaultImageModel() string {
	if p.cfg.ImageModel != "" {
		return p.cfg.ImageModel
	}
	return "gpt-image-2.6-flare"
}

func (p *openAIProvider) DefaultAudioModel() string {
	if p.cfg.AudioModel != "" {
		return p.cfg.AudioModel
	}
	return "gpt-4o-mini-tts"
}

func (p *openAIProvider) DefaultTranscriptionModel() string {
	if p.cfg.TranscriptionModel != "" {
		return p.cfg.TranscriptionModel
	}
	return "gpt-transcribe"
}

func (p *openAIProvider) authHeaders(reqHeaders map[string]string) (map[string]string, error) {
	if p.cfg.APIKey == "" {
		return nil, fmt.Errorf("ai: provider %q has no API key configured", p.name)
	}
	h := mergeHeaders(p.extraHeaders, reqHeaders, map[string]string{"Authorization": "Bearer " + p.cfg.APIKey})
	if p.cfg.Organization != "" {
		h["OpenAI-Organization"] = p.cfg.Organization
	}
	if p.cfg.Project != "" {
		h["OpenAI-Project"] = p.cfg.Project
	}
	return h, nil
}

func (p *openAIProvider) Embed(ctx context.Context, req EmbeddingRequest) (*EmbeddingProviderResponse, error) {
	texts, err := requireTextEmbeddingInputs(p.name, req.Inputs)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"input":           texts,
		"encoding_format": "base64",
	}
	return p.sendEmbeddings(ctx, req, body)
}

func (p *openAIProvider) sendEmbeddings(ctx context.Context, req EmbeddingRequest, body map[string]any) (*EmbeddingProviderResponse, error) {
	headers, err := p.authHeaders(req.Headers)
	if err != nil {
		return nil, err
	}
	merged := maps.Clone(req.ProviderOptions)
	if merged == nil {
		merged = map[string]any{}
	}
	maps.Copy(merged, body)
	merged["model"] = req.Model
	if req.Dimensions > 0 {
		merged["dimensions"] = req.Dimensions
	}

	endpoint := trimTrailingSlash(p.cfg.BaseURL) + "/embeddings"
	raw, err := doJSONRequest(ctx, p.client, p.name, endpoint, headers, merged, req.Timeout)
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, &ProviderError{Provider: p.name, Message: fmt.Sprintf("invalid embeddings JSON: %v", err)}
	}
	return parseOpenAIEmbeddingsResponse(p.name, req.Model, payload)
}

func (p *openAIProvider) GenerateImage(ctx context.Context, req ImageRequest) (*ImageProviderResponse, error) {
	headers, err := p.authHeaders(req.Headers)
	if err != nil {
		return nil, err
	}
	return generateOpenAIImage(ctx, p.client, p.name, p.cfg.BaseURL, headers, req)
}

func (p *openAIProvider) GenerateAudio(ctx context.Context, req AudioRequest) (*AudioProviderResponse, error) {
	headers, err := p.authHeaders(req.Headers)
	if err != nil {
		return nil, err
	}
	return generateOpenAIAudio(ctx, p.client, p.name, p.cfg.BaseURL, headers, req)
}

func (p *openAIProvider) Transcribe(ctx context.Context, req TranscriptionRequest) (*TranscriptionProviderResponse, error) {
	headers, err := p.authHeaders(req.Headers)
	if err != nil {
		return nil, err
	}
	return transcribeOpenAI(ctx, p.client, p.name, p.cfg.BaseURL, headers, req)
}

// --- OpenAI-compatible provider media & embeddings ---

func (p *openAICompatibleProvider) DefaultEmbeddingModel() string {
	if p.cfg.EmbeddingModel != "" {
		return p.cfg.EmbeddingModel
	}
	return p.cfg.DefaultModel
}

func (p *openAICompatibleProvider) DefaultEmbeddingDimensions() int { return p.cfg.EmbeddingDimensions }
func (p *openAICompatibleProvider) MaxEmbeddingBatchSize() int      { return 2048 }

func (p *openAICompatibleProvider) DefaultImageModel() string {
	if p.cfg.ImageModel != "" {
		return p.cfg.ImageModel
	}
	return p.cfg.DefaultModel
}

func (p *openAICompatibleProvider) DefaultAudioModel() string {
	if p.cfg.AudioModel != "" {
		return p.cfg.AudioModel
	}
	return p.cfg.DefaultModel
}

func (p *openAICompatibleProvider) DefaultTranscriptionModel() string {
	if p.cfg.TranscriptionModel != "" {
		return p.cfg.TranscriptionModel
	}
	return p.cfg.DefaultModel
}

func (p *openAICompatibleProvider) compatHeaders(reqHeaders map[string]string) map[string]string {
	h := mergeHeaders(p.cfg.Headers, reqHeaders)
	if p.cfg.APIKey != "" {
		h["Authorization"] = "Bearer " + p.cfg.APIKey
	}
	return h
}

func (p *openAICompatibleProvider) Embed(ctx context.Context, req EmbeddingRequest) (*EmbeddingProviderResponse, error) {
	texts, err := requireTextEmbeddingInputs(p.name, req.Inputs)
	if err != nil {
		return nil, err
	}
	body := maps.Clone(req.ProviderOptions)
	if body == nil {
		body = map[string]any{}
	}
	body["model"] = req.Model
	body["input"] = texts
	if req.Dimensions > 0 {
		body["dimensions"] = req.Dimensions
	}

	endpoint := trimTrailingSlash(p.cfg.BaseURL) + "/embeddings"
	raw, err := doJSONRequest(ctx, p.client, p.name, endpoint, p.compatHeaders(req.Headers), body, req.Timeout)
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, &ProviderError{Provider: p.name, Message: fmt.Sprintf("invalid embeddings JSON: %v", err)}
	}
	return parseOpenAIEmbeddingsResponse(p.name, req.Model, payload)
}

func (p *openAICompatibleProvider) GenerateImage(ctx context.Context, req ImageRequest) (*ImageProviderResponse, error) {
	return generateOpenAIImage(ctx, p.client, p.name, p.cfg.BaseURL, p.compatHeaders(req.Headers), req)
}

func (p *openAICompatibleProvider) GenerateAudio(ctx context.Context, req AudioRequest) (*AudioProviderResponse, error) {
	return generateOpenAIAudio(ctx, p.client, p.name, p.cfg.BaseURL, p.compatHeaders(req.Headers), req)
}

func (p *openAICompatibleProvider) Transcribe(ctx context.Context, req TranscriptionRequest) (*TranscriptionProviderResponse, error) {
	return transcribeOpenAI(ctx, p.client, p.name, p.cfg.BaseURL, p.compatHeaders(req.Headers), req)
}

// --- Shared OpenAI-format helpers ---

func requireTextEmbeddingInputs(provider string, inputs []EmbeddingInput) ([]string, error) {
	texts := make([]string, 0, len(inputs))
	for _, in := range inputs {
		if !in.IsTextOnly() {
			return nil, &ProviderError{
				Provider: provider,
				Message:  fmt.Sprintf("provider %q only supports text embeddings; use gemini or laravel-cloud for multimodal inputs", provider),
			}
		}
		texts = append(texts, in.Text)
	}
	return texts, nil
}

func parseOpenAIEmbeddingsResponse(provider, requestedModel string, payload map[string]any) (*EmbeddingProviderResponse, error) {
	items := sliceField(payload, "data")
	if items == nil {
		return nil, &ProviderError{Provider: provider, Message: "embeddings response missing `data` array"}
	}

	type indexedVec struct {
		index int
		vec   Embedding
	}
	indexed := make([]indexedVec, 0, len(items))
	for i, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		idx := i
		if v, ok := item["index"].(float64); ok {
			idx = int(v)
		}
		vec, err := decodeEmbeddingJSONValue(provider, item["embedding"])
		if err != nil {
			return nil, err
		}
		indexed = append(indexed, indexedVec{index: idx, vec: vec})
	}
	sort.Slice(indexed, func(i, j int) bool { return indexed[i].index < indexed[j].index })
	embeddings := make([]Embedding, len(indexed))
	for i, item := range indexed {
		embeddings[i] = item.vec
	}

	var inputTokens uint64
	if u := mapField(payload, "usage"); u != nil {
		inputTokens = firstUint64Field(u, "prompt_tokens", "total_tokens")
	}
	model := stringField(payload, "model")
	if model == "" {
		model = requestedModel
	}
	return &EmbeddingProviderResponse{
		Embeddings: embeddings,
		Usage:      Usage{InputTokens: inputTokens},
		Model:      model,
	}, nil
}

func generateOpenAIImage(
	ctx context.Context,
	client *http.Client,
	provider string,
	baseURL string,
	headers map[string]string,
	req ImageRequest,
) (*ImageProviderResponse, error) {
	isGPTImage := strings.HasPrefix(req.Model, "gpt-image") || strings.HasPrefix(req.Model, "chatgpt-image")
	mappedSize := ""
	switch req.Size {
	case ImageSizeSquare:
		mappedSize = "1024x1024"
	case ImageSizePortrait:
		mappedSize = "1024x1536"
	case ImageSizeLandscape:
		mappedSize = "1536x1024"
	default:
		mappedSize = string(req.Size)
	}
	outputFmt, _ := req.ProviderOptions["output_format"].(string)
	defaultMime := imageMimeForFormat(outputFmt)

	var raw []byte
	var err error
	if len(req.Attachments) == 0 {
		body := maps.Clone(req.ProviderOptions)
		if body == nil {
			body = map[string]any{}
		}
		body["model"] = req.Model
		body["prompt"] = req.Prompt
		if mappedSize != "" {
			body["size"] = mappedSize
		}
		if req.Quality != "" {
			body["quality"] = string(req.Quality)
		}
		if isGPTImage {
			if _, ok := body["moderation"]; !ok {
				body["moderation"] = "low"
			}
		} else {
			if _, ok := body["response_format"]; !ok {
				body["response_format"] = "b64_json"
			}
		}
		endpoint := trimTrailingSlash(baseURL) + "/images/generations"
		raw, err = doJSONRequest(ctx, client, provider, endpoint, headers, body, req.Timeout)
	} else {
		fieldName := "image"
		if isGPTImage {
			fieldName = "image[]"
		}
		var files []multipartFile
		for _, att := range req.Attachments {
			data, filename, rerr := resolvedAttachmentBytes(att)
			if rerr != nil {
				return nil, rerr
			}
			files = append(files, multipartFile{field: fieldName, filename: filename, mimeType: att.MediaType, data: data})
		}
		if req.Mask != nil {
			data, filename, rerr := resolvedAttachmentBytes(*req.Mask)
			if rerr != nil {
				return nil, rerr
			}
			files = append(files, multipartFile{field: "mask", filename: filename, mimeType: req.Mask.MediaType, data: data})
		}
		var fields []formField
		for k, v := range req.ProviderOptions {
			appendFormOption(&fields, k, v)
		}
		fields = append(fields,
			formField{key: "model", value: req.Model},
			formField{key: "prompt", value: req.Prompt},
		)
		if mappedSize != "" {
			fields = append(fields, formField{key: "size", value: mappedSize})
		}
		if req.Quality != "" {
			fields = append(fields, formField{key: "quality", value: string(req.Quality)})
		}
		if isGPTImage {
			if _, ok := req.ProviderOptions["moderation"]; !ok {
				fields = append(fields, formField{key: "moderation", value: "low"})
			}
		} else if _, ok := req.ProviderOptions["response_format"]; !ok {
			fields = append(fields, formField{key: "response_format", value: "b64_json"})
		}

		mpBody, contentType, berr := buildMultipartBody(fields, files)
		if berr != nil {
			return nil, berr
		}
		endpoint := trimTrailingSlash(baseURL) + "/images/edits"
		raw, _, err = doRawRequest(ctx, client, provider, endpoint, contentType, headers, mpBody, req.Timeout)
	}
	if err != nil {
		return nil, err
	}

	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, &ProviderError{Provider: provider, Message: fmt.Sprintf("invalid image response JSON: %v", err)}
	}
	items := sliceField(payload, "data")
	if len(items) == 0 {
		return nil, &ProviderError{Provider: provider, Message: "image response missing `data` array"}
	}
	images := make([]GeneratedImage, 0, len(items))
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		encoded := stringField(item, "b64_json")
		if encoded == "" {
			return nil, &ProviderError{Provider: provider, Message: "image response item missing `b64_json` field"}
		}
		data, derr := decodeBase64Payload(provider, encoded, "image")
		if derr != nil {
			return nil, derr
		}
		images = append(images, NewGeneratedImage(data, defaultMime))
	}

	var usage ImageUsage
	if u := mapField(payload, "usage"); u != nil {
		usage.InputTokens = uint64Field(u, "input_tokens")
		usage.OutputTokens = uint64Field(u, "output_tokens")
		if inDet := mapField(u, "input_tokens_details"); inDet != nil {
			usage.CacheReadTokens = uint64Field(inDet, "cached_tokens")
			usage.ImageInputTokens = uint64Field(inDet, "image_tokens")
		}
		if outDet := mapField(u, "output_tokens_details"); outDet != nil {
			usage.ImageOutputTokens = uint64Field(outDet, "image_tokens")
		}
	}

	return &ImageProviderResponse{
		Images: images,
		Usage:  usage,
		Model:  req.Model,
	}, nil
}

func generateOpenAIAudio(
	ctx context.Context,
	client *http.Client,
	provider string,
	baseURL string,
	headers map[string]string,
	req AudioRequest,
) (*AudioProviderResponse, error) {
	var voice any = "alloy"
	switch {
	case req.Voice.IsMale():
		voice = "ash"
	case req.Voice.kind == voiceCustom && req.Voice.custom != "":
		if strings.HasPrefix(req.Voice.custom, "voice_") {
			voice = map[string]any{"id": req.Voice.custom}
		} else {
			voice = req.Voice.custom
		}
	}

	body := map[string]any{"speed": 1.0}
	maps.Copy(body, req.ProviderOptions)
	body["model"] = req.Model
	body["input"] = req.Text
	body["voice"] = voice
	respFmt, _ := body["response_format"].(string)
	if respFmt == "" {
		respFmt = "mp3"
		body["response_format"] = respFmt
	}
	if strings.TrimSpace(req.Instructions) != "" {
		body["instructions"] = req.Instructions
	}

	rawBody, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	endpoint := trimTrailingSlash(baseURL) + "/audio/speech"
	audioBytes, respHeader, err := doRawRequest(ctx, client, provider, endpoint, "application/json", headers, rawBody, req.Timeout)
	if err != nil {
		return nil, err
	}
	mimeType := respHeader.Get("Content-Type")
	if !strings.HasPrefix(mimeType, "audio/") {
		mimeType = audioMimeForFormat(respFmt)
	}
	return &AudioProviderResponse{
		Bytes:    audioBytes,
		MimeType: mimeType,
		Model:    req.Model,
	}, nil
}

func transcribeOpenAI(
	ctx context.Context,
	client *http.Client,
	provider string,
	baseURL string,
	headers map[string]string,
	req TranscriptionRequest,
) (*TranscriptionProviderResponse, error) {
	usesLanguages := strings.HasPrefix(req.Model, "gpt-transcribe")
	if usesLanguages && req.Diarize {
		return nil, fmt.Errorf("ai: OpenAI model %q doesn't support diarization; use a diarization model such as gpt-4o-transcribe-diarize", req.Model)
	}
	if req.Diarize {
		if prompt, ok := req.ProviderOptions["prompt"].(string); ok && strings.TrimSpace(prompt) != "" {
			return nil, fmt.Errorf("ai: OpenAI doesn't support the `prompt` option for diarized transcriptions")
		}
	}

	model := req.Model
	if !req.Diarize {
		model = strings.ReplaceAll(model, "-diarize", "")
	}

	data, filename, err := resolvedAttachmentBytes(req.Audio)
	if err != nil {
		return nil, err
	}

	var fields []formField
	for k, v := range req.ProviderOptions {
		if usesLanguages && (k == "language" || k == "languages") {
			continue
		}
		appendFormOption(&fields, k, v)
	}

	if usesLanguages {
		if req.Language != "" {
			fields = append(fields, formField{key: "languages[]", value: req.Language})
		} else if langs, ok := req.ProviderOptions["languages"]; ok {
			appendFormOption(&fields, "languages[]", langs)
		} else if lang, ok := req.ProviderOptions["language"]; ok {
			appendFormOption(&fields, "languages[]", lang)
		}
	} else if req.Language != "" {
		fields = append(fields, formField{key: "language", value: req.Language})
	}

	fields = append(fields, formField{key: "model", value: model})
	if _, ok := req.ProviderOptions["response_format"]; !ok {
		if req.Diarize {
			fields = append(fields, formField{key: "response_format", value: "diarized_json"})
		} else {
			fields = append(fields, formField{key: "response_format", value: "json"})
		}
	}
	if req.Diarize {
		if _, ok := req.ProviderOptions["chunking_strategy"]; !ok {
			fields = append(fields, formField{key: "chunking_strategy", value: "auto"})
		}
	}

	mpBody, contentType, err := buildMultipartBody(fields, []multipartFile{{
		field:    "file",
		filename: filename,
		mimeType: req.Audio.MediaType,
		data:     data,
	}})
	if err != nil {
		return nil, err
	}

	endpoint := trimTrailingSlash(baseURL) + "/audio/transcriptions"
	raw, _, err := doRawRequest(ctx, client, provider, endpoint, contentType, headers, mpBody, req.Timeout)
	if err != nil {
		return nil, err
	}

	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, &ProviderError{Provider: provider, Message: fmt.Sprintf("invalid transcription JSON: %v", err)}
	}

	text := stringField(payload, "text")
	var segments []TranscriptionSegment
	for _, rawSeg := range sliceField(payload, "segments") {
		seg, ok := rawSeg.(map[string]any)
		if !ok {
			continue
		}
		segments = append(segments, TranscriptionSegment{
			Text:         strings.TrimSpace(stringField(seg, "text")),
			Speaker:      stringField(seg, "speaker"),
			StartSeconds: roundSeconds(floatField(seg, "start")),
			EndSeconds:   roundSeconds(floatField(seg, "end")),
		})
	}

	var usage TranscriptionUsage
	if u := mapField(payload, "usage"); u != nil {
		usage.InputTokens = firstUint64Field(u, "input_tokens", "prompt_tokens")
		usage.OutputTokens = firstUint64Field(u, "output_tokens", "completion_tokens")
		if secs, ok := u["seconds"].(float64); ok {
			usage.AudioSeconds = &secs
		}
	}
	if usage.AudioSeconds == nil {
		if dur, ok := payload["duration"].(float64); ok {
			usage.AudioSeconds = &dur
		}
	}

	return &TranscriptionProviderResponse{
		Text:     text,
		Segments: segments,
		Usage:    usage,
		Model:    model,
	}, nil
}
