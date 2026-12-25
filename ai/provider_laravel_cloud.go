package ai

import (
	"context"
	"fmt"
	"iter"
	"net/http"
	"strings"

	"go.laravel.com/config"
)

const laravelCloudNovaEmbeddingModel = "amazon/nova-2-multimodal-embeddings"

// laravelCloudProvider routes Claude models (`anthropic/*` and `claude-*`) to
// `<root>/v1/anthropic/v1/messages` and all other models (`openai/*`,
// `google/*`, `xai/*`, etc.) to `<root>/v1/openai/v1/responses`.
type laravelCloudProvider struct {
	name          string
	root          string
	cfg           config.AILaravelCloud
	client        *http.Client
	anthropic     *anthropicProvider
	openResponses *openAIProvider
}

func newLaravelCloudProvider(name string, cfg config.AILaravelCloud, client *http.Client) *laravelCloudProvider {
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://gateway.laravel.cloud"
	}
	if cfg.DefaultModel == "" {
		cfg.DefaultModel = "anthropic/claude-sonnet-5-5"
	}
	if cfg.CheapestModel == "" {
		cfg.CheapestModel = "anthropic/claude-haiku-5-5"
	}
	if cfg.SmartestModel == "" {
		cfg.SmartestModel = "anthropic/claude-fable-5-2"
	}
	if cfg.EmbeddingModel == "" {
		cfg.EmbeddingModel = laravelCloudNovaEmbeddingModel
	}
	if cfg.ClassificationModel == "" {
		cfg.ClassificationModel = "cloudflare/clef-2"
	}
	root := normalizeLaravelCloudRoot(cfg.BaseURL)

	anthCfg := config.AIAnthropic{
		APIKey:        cfg.APIKey,
		BaseURL:       root + "/v1/anthropic/v1",
		Version:       "2023-06-01",
		DefaultModel:  stripAnthropicPrefix(cfg.DefaultModel),
		CheapestModel: stripAnthropicPrefix(cfg.CheapestModel),
		SmartestModel: stripAnthropicPrefix(cfg.SmartestModel),
		Headers:       cfg.Headers,
	}
	anth := newAnthropicProvider(name, anthCfg, client)
	anth.useBearerAuth = true

	oaCfg := config.AIOpenAI{
		APIKey:              cfg.APIKey,
		BaseURL:             root + "/v1/openai/v1",
		DefaultModel:        cfg.DefaultModel,
		CheapestModel:       cfg.CheapestModel,
		SmartestModel:       cfg.SmartestModel,
		EmbeddingModel:      cfg.EmbeddingModel,
		EmbeddingDimensions: cfg.EmbeddingDimensions,
		Headers:             cfg.Headers,
	}
	oa := newOpenAIProvider(name, oaCfg, client)

	return &laravelCloudProvider{
		name:          name,
		root:          root,
		cfg:           cfg,
		client:        client,
		anthropic:     anth,
		openResponses: oa,
	}
}

func (p *laravelCloudProvider) DefaultEmbeddingModel() string      { return p.cfg.EmbeddingModel }
func (p *laravelCloudProvider) DefaultEmbeddingDimensions() int    { return p.cfg.EmbeddingDimensions }
func (p *laravelCloudProvider) MaxEmbeddingBatchSize() int         { return 96 }
func (p *laravelCloudProvider) DefaultClassificationModel() string { return p.cfg.ClassificationModel }

func (p *laravelCloudProvider) Embed(ctx context.Context, req EmbeddingRequest) (*EmbeddingProviderResponse, error) {
	nova := req.Model == laravelCloudNovaEmbeddingModel
	inputs := make([]any, 0, len(req.Inputs))
	encodedBytes := 0

	for _, in := range req.Inputs {
		if in.IsTextOnly() {
			inputs = append(inputs, in.Text)
			continue
		}
		if in.Text != "" || len(in.Attachments) > 1 {
			return nil, fmt.Errorf("ai: pass separate inputs to ai.Embeddings on Laravel Cloud, or use gemini to combine text and attachments into one vector")
		}
		if !nova {
			return nil, fmt.Errorf("ai: use %q to embed files on Laravel Cloud", laravelCloudNovaEmbeddingModel)
		}
		att := in.Attachments[0]
		if att.URL != "" && len(att.Data) == 0 {
			return nil, &UnsupportedAttachmentError{
				Provider: p.name,
				Message:  "Laravel Cloud can't embed remote URLs; attach the file contents instead",
			}
		}
		if !strings.HasPrefix(att.MediaType, "image/") &&
			!strings.HasPrefix(att.MediaType, "audio/") &&
			!strings.HasPrefix(att.MediaType, "video/") {
			return nil, fmt.Errorf("ai: Amazon Nova can't embed %q files; attach an image, audio clip, or video", att.MediaType)
		}
		b64 := att.Data
		encodedBytes += len(b64)
		if encodedBytes > 10*1024*1024 {
			return nil, fmt.Errorf("ai: Laravel Cloud accepts 10 MiB of base64 data per request; use smaller files or reduce the batch size")
		}
		inputs = append(inputs, map[string]any{
			"content_type": att.MediaType,
			"base64":       b64,
		})
	}

	body := map[string]any{"input": inputs}
	if nova {
		switch req.Purpose {
		case PurposeQuery, PurposeCodeQuery:
			body["input_type"] = "search_query"
		case PurposeDocument:
			body["input_type"] = "search_document"
		case PurposeClassification:
			body["input_type"] = "classification"
		case PurposeClustering:
			body["input_type"] = "clustering"
		}
	}

	resp, err := p.openResponses.sendEmbeddings(ctx, req, body)
	if err != nil {
		return nil, err
	}
	resp.Model = req.Model
	return resp, nil
}

func (p *laravelCloudProvider) Classify(ctx context.Context, req ClassificationRequest) (*ClassificationProviderResponse, error) {
	if p.cfg.APIKey == "" {
		return nil, fmt.Errorf("ai: provider %q has no LARAVEL_CLOUD_MODEL_GATEWAY_API_KEY configured", p.name)
	}
	if err := validateLaravelCloudClassification(p.name, req); err != nil {
		return nil, err
	}
	endpoint := p.root + "/v1/cloudflare/v1/evaluate"
	body, err := classificationBody(p.name, req)
	if err != nil {
		return nil, err
	}
	if len(req.Input.Attachments) > 0 {
		images := make([]string, 0, len(req.Input.Attachments))
		for _, att := range req.Input.Attachments {
			if att.Data == "" {
				return nil, fmt.Errorf("ai: classification attachment was not resolved before encoding")
			}
			images = append(images, "data:"+att.MediaType+";base64,"+att.Data)
		}
		body["images"] = images
	}
	return sendClassificationRequest(ctx, p.client, p.name, endpoint, p.cfg.APIKey, p.cfg.Headers, req, body)
}

func (p *laravelCloudProvider) Name() string { return p.name }

func (p *laravelCloudProvider) DefaultModel(model Model) string {
	switch model.tier {
	case modelTierCheapest:
		return p.cfg.CheapestModel
	case modelTierSmartest:
		return p.cfg.SmartestModel
	default:
		return p.cfg.DefaultModel
	}
}

func (p *laravelCloudProvider) GenerateText(ctx context.Context, req TextRequest) (TextStep, error) {
	if err := validateLaravelCloudAttachments(req.Messages); err != nil {
		return TextStep{}, err
	}
	if err := validateLaravelCloudTools(req.Tools); err != nil {
		return TextStep{}, err
	}
	if isCloudAnthropicModel(req.Model) {
		adapted := req
		adapted.Model = stripAnthropicPrefix(req.Model)
		step, err := p.anthropic.GenerateText(ctx, adapted)
		if err != nil {
			return TextStep{}, err
		}
		step.Provider = p.name
		if strings.HasPrefix(req.Model, "anthropic/") && step.Model != "" && !strings.HasPrefix(step.Model, "anthropic/") {
			step.Model = "anthropic/" + step.Model
		}
		return step, nil
	}
	step, err := p.openResponses.GenerateText(ctx, req)
	if err != nil {
		return TextStep{}, err
	}
	step.Provider = p.name
	if prefix, _, hasPrefix := strings.Cut(req.Model, "/"); hasPrefix && step.Model != "" && !strings.Contains(step.Model, "/") {
		step.Model = prefix + "/" + step.Model
	}
	return step, nil
}

func (p *laravelCloudProvider) StreamText(ctx context.Context, req TextRequest) iter.Seq2[StreamChunk, error] {
	if err := validateLaravelCloudAttachments(req.Messages); err != nil {
		return func(yield func(StreamChunk, error) bool) {
			yield(StreamChunk{}, err)
		}
	}
	if err := validateLaravelCloudTools(req.Tools); err != nil {
		return func(yield func(StreamChunk, error) bool) {
			yield(StreamChunk{}, err)
		}
	}
	if isCloudAnthropicModel(req.Model) {
		adapted := req
		adapted.Model = stripAnthropicPrefix(req.Model)
		inner := p.anthropic.StreamText(ctx, adapted)
		if !strings.HasPrefix(req.Model, "anthropic/") {
			return inner
		}
		return func(yield func(StreamChunk, error) bool) {
			for chunk, err := range inner {
				if err == nil && chunk.Model != "" && !strings.HasPrefix(chunk.Model, "anthropic/") {
					chunk.Model = "anthropic/" + chunk.Model
				}
				if !yield(chunk, err) {
					return
				}
			}
		}
	}
	inner := p.openResponses.StreamText(ctx, req)
	prefix, _, hasPrefix := strings.Cut(req.Model, "/")
	if !hasPrefix {
		return inner
	}
	return func(yield func(StreamChunk, error) bool) {
		for chunk, err := range inner {
			if err == nil && chunk.Model != "" && !strings.Contains(chunk.Model, "/") {
				chunk.Model = prefix + "/" + chunk.Model
			}
			if !yield(chunk, err) {
				return
			}
		}
	}
}

func normalizeLaravelCloudRoot(u string) string {
	trimmed := trimTrailingSlash(u)
	for _, suffix := range []string{"/v1/anthropic/v1", "/v1/anthropic", "/v1/openai/v1", "/v1/openai"} {
		if strings.HasSuffix(trimmed, suffix) {
			return strings.TrimSuffix(trimmed, suffix)
		}
	}
	return trimmed
}

func isCloudAnthropicModel(model string) bool {
	return strings.HasPrefix(model, "anthropic/") || strings.HasPrefix(model, "claude-")
}

func stripAnthropicPrefix(model string) string {
	return strings.TrimPrefix(model, "anthropic/")
}

func validateLaravelCloudAttachments(messages []Message) error {
	for _, msg := range messages {
		for _, part := range msg.Parts {
			if part.Kind == PartAttachment && part.Attachment != nil && part.Attachment.Kind == AttachmentURL {
				return &UnsupportedAttachmentError{
					Provider: "laravel-cloud",
					Message:  "the Laravel Cloud AI gateway does not support remote file URLs; attach file contents instead",
				}
			}
		}
	}
	return nil
}

func validateLaravelCloudTools(tools []ToolSpec) error {
	for _, tool := range tools {
		switch tool.Kind {
		case ToolKindWebSearch, ToolKindWebFetch, ToolKindCodeExecution, ToolKindFileSearch:
			name := tool.Name
			if name == "" {
				name = string(tool.Kind)
			}
			return fmt.Errorf("ai: the Laravel Cloud AI gateway does not support provider tools such as %q; use your own tools instead", name)
		}
	}
	return nil
}

func validateLaravelCloudClassification(provider string, req ClassificationRequest) error {
	state := req.Input.StateValue()
	if state == nil {
		return fmt.Errorf("ai: Cloudflare Clef 2 needs text or structured data to classify, not attachments alone")
	}
	if s, ok := state.(string); ok && s == "" {
		return fmt.Errorf("ai: Cloudflare Clef 2 needs text or structured data to classify, not attachments alone")
	}
	for _, att := range req.Input.Attachments {
		if att.Kind == AttachmentURL || (att.URL != "" && att.Data == "") {
			return &UnsupportedAttachmentError{
				Provider: provider,
				Message:  "the Laravel Cloud AI gateway does not support remote file URLs; attach file contents instead",
			}
		}
		switch strings.ToLower(att.MediaType) {
		case "image/png", "image/jpeg", "image/webp":
		default:
			return fmt.Errorf("ai: Cloudflare Clef 2 can't classify %q files; attach PNG, JPEG, or WebP images", att.MediaType)
		}
	}
	return nil
}
