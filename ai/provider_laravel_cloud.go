package ai

import (
	"context"
	"iter"
	"net/http"
	"strings"

	"go.laravel.com/config"
)

// laravelCloudProvider routes Claude models (`anthropic/*` and `claude-*`) to
// `<root>/v1/anthropic/v1/messages` and all other models (`openai/*`,
// `google/*`, `xai/*`, etc.) to `<root>/v1/openai/v1/responses`.
type laravelCloudProvider struct {
	name          string
	cfg           config.AILaravelCloud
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
		APIKey:        cfg.APIKey,
		BaseURL:       root + "/v1/openai/v1",
		DefaultModel:  cfg.DefaultModel,
		CheapestModel: cfg.CheapestModel,
		SmartestModel: cfg.SmartestModel,
		Headers:       cfg.Headers,
	}
	oa := newOpenAIProvider(name, oaCfg, client)

	return &laravelCloudProvider{
		name:          name,
		cfg:           cfg,
		anthropic:     anth,
		openResponses: oa,
	}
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
	if isCloudAnthropicModel(req.Model) {
		adapted := req
		adapted.Model = stripAnthropicPrefix(req.Model)
		step, err := p.anthropic.GenerateText(ctx, adapted)
		if err != nil {
			return TextStep{}, err
		}
		step.Provider = p.name
		return step, nil
	}
	step, err := p.openResponses.GenerateText(ctx, req)
	if err != nil {
		return TextStep{}, err
	}
	step.Provider = p.name
	return step, nil
}

func (p *laravelCloudProvider) StreamText(ctx context.Context, req TextRequest) iter.Seq2[StreamChunk, error] {
	if err := validateLaravelCloudAttachments(req.Messages); err != nil {
		return func(yield func(StreamChunk, error) bool) {
			yield(StreamChunk{}, err)
		}
	}
	if isCloudAnthropicModel(req.Model) {
		adapted := req
		adapted.Model = stripAnthropicPrefix(req.Model)
		return p.anthropic.StreamText(ctx, adapted)
	}
	return p.openResponses.StreamText(ctx, req)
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
