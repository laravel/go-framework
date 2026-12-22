package ai

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/http"

	"go.laravel.com/config"
)

// rerankProvider serves Cohere, Voyage AI, and Jina, whose /rerank endpoints
// share one format and differ only in the names of two fields.
type rerankProvider struct {
	name         string
	apiKey       string
	apiKeyEnv    string
	baseURL      string
	model        string
	headers      map[string]string
	limitField   string
	resultsField string
	client       *http.Client
}

func newCohereProvider(name string, cfg config.AICohere, client *http.Client) *rerankProvider {
	return &rerankProvider{
		name:         name,
		apiKey:       cfg.APIKey,
		apiKeyEnv:    "COHERE_API_KEY",
		baseURL:      cmp.Or(cfg.BaseURL, "https://api.cohere.com/v2"),
		model:        cmp.Or(cfg.RerankingModel, "rerank-v5.0-pro"),
		headers:      cfg.Headers,
		limitField:   "top_n",
		resultsField: "results",
		client:       client,
	}
}

func newVoyageAIProvider(name string, cfg config.AIVoyageAI, client *http.Client) *rerankProvider {
	return &rerankProvider{
		name:         name,
		apiKey:       cfg.APIKey,
		apiKeyEnv:    "VOYAGEAI_API_KEY",
		baseURL:      cmp.Or(cfg.BaseURL, "https://api.voyageai.com/v1"),
		model:        cmp.Or(cfg.RerankingModel, "rerank-3"),
		headers:      cfg.Headers,
		limitField:   "top_k",
		resultsField: "data",
		client:       client,
	}
}

func newJinaProvider(name string, cfg config.AIJina, client *http.Client) *rerankProvider {
	return &rerankProvider{
		name:         name,
		apiKey:       cfg.APIKey,
		apiKeyEnv:    "JINA_API_KEY",
		baseURL:      cmp.Or(cfg.BaseURL, "https://api.jina.ai/v1"),
		model:        cmp.Or(cfg.RerankingModel, "jina-reranker-v3.5"),
		headers:      cfg.Headers,
		limitField:   "top_n",
		resultsField: "results",
		client:       client,
	}
}

func (p *rerankProvider) Name() string                  { return p.name }
func (p *rerankProvider) DefaultRerankingModel() string { return p.model }

func (p *rerankProvider) Rerank(ctx context.Context, req RerankingRequest) (*RerankingProviderResponse, error) {
	if p.apiKey == "" {
		return nil, fmt.Errorf("ai: provider %q has no %s configured", p.name, p.apiKeyEnv)
	}

	body := map[string]any{}
	maps.Copy(body, req.ProviderOptions)
	body["model"] = req.Model
	body["query"] = req.Query
	body["documents"] = req.Documents
	if req.Limit > 0 {
		body[p.limitField] = req.Limit
	}

	headers := mergeHeaders(p.headers, req.Headers, map[string]string{"Authorization": "Bearer " + p.apiKey})
	raw, err := doJSONRequest(ctx, p.client, p.name, trimTrailingSlash(p.baseURL)+"/rerank", headers, body, req.Timeout)
	if err != nil {
		return nil, err
	}

	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, &ProviderError{Provider: p.name, Message: fmt.Sprintf("invalid reranking response JSON: %v", err)}
	}
	return p.parseResponse(payload)
}

func (p *rerankProvider) parseResponse(payload map[string]any) (*RerankingProviderResponse, error) {
	items, ok := payload[p.resultsField].([]any)
	if !ok {
		return nil, &ProviderError{Provider: p.name, Message: fmt.Sprintf("reranking response missing %q array", p.resultsField)}
	}

	results := make([]RankedDocument, 0, len(items))
	for _, item := range items {
		fields, _ := item.(map[string]any)
		index, hasIndex := fields["index"].(float64)
		score, hasScore := fields["relevance_score"].(float64)
		if !hasIndex || !hasScore {
			return nil, &ProviderError{Provider: p.name, Message: "reranking result missing index or relevance_score"}
		}
		results = append(results, RankedDocument{Index: int(index), Score: score})
	}

	return &RerankingProviderResponse{
		Results: results,
		Usage: Usage{InputTokens: cmp.Or(
			uint64Field(mapField(payload, "usage"), "total_tokens"),
			uint64Field(mapField(mapField(payload, "meta"), "billed_units"), "input_tokens"),
		)},
		Model: stringField(payload, "model"),
	}, nil
}
