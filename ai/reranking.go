package ai

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"go.opentelemetry.io/otel/attribute"
)

// RankedDocument is one document of a [RerankingResponse], with its score.
type RankedDocument struct {
	// Index is the document's zero-based position in the documents passed to
	// [Rerank].
	Index int `json:"index"`
	// Document is the document's text.
	Document string `json:"document"`
	// Score is how relevant the document is to the query. Higher is more
	// relevant. Scores from different models aren't comparable.
	Score float64 `json:"score"`
}

// RerankingResponse holds the ranked documents, most relevant first, and
// provider metadata.
type RerankingResponse struct {
	Results  []RankedDocument `json:"results"`
	Usage    Usage            `json:"usage"`
	Provider string           `json:"provider"`
	Model    string           `json:"model"`
}

// RerankingRequest is the normalized request passed to a [RerankingProvider].
type RerankingRequest struct {
	Model     string
	Documents []string
	Query     string
	// Limit is the maximum number of results, or zero to rank every document.
	Limit           int
	ProviderOptions map[string]any
	Headers         map[string]string
	Timeout         time.Duration
}

// RerankingProviderResponse is the raw response returned by a
// [RerankingProvider]. Results need only an Index and a Score, because
// [PendingReranking.Run] fills in each Document.
type RerankingProviderResponse struct {
	Results []RankedDocument
	Usage   Usage
	Model   string
}

// RerankingProvider is implemented by providers that order documents by how
// well they answer a query (Cohere, Voyage AI, Jina).
type RerankingProvider interface {
	Name() string
	DefaultRerankingModel() string
	Rerank(ctx context.Context, req RerankingRequest) (*RerankingProviderResponse, error)
}

// RerankingFakeHook is implemented by aitest to intercept reranking calls.
type RerankingFakeHook interface {
	Rerank(ctx context.Context, providerName string, req RerankingRequest) (*RerankingProviderResponse, bool, error)
}

// PendingReranking configures and runs a reranking request.
type PendingReranking struct {
	documents       []string
	query           string
	limit           int
	provider        ProviderTarget
	model           string
	timeout         time.Duration
	headers         map[string]string
	providerOptions map[string]map[string]any
}

// Rerank starts a request that orders documents by how well they answer query,
// most relevant first. Reranking no documents returns no results without
// calling the provider.
func Rerank(documents []string, query string) *PendingReranking {
	return &PendingReranking{
		documents: slices.Clone(documents),
		query:     query,
		timeout:   30 * time.Second,
	}
}

func (p *PendingReranking) clone() *PendingReranking {
	cp := *p
	cp.headers = maps.Clone(p.headers)
	if p.providerOptions != nil {
		cp.providerOptions = make(map[string]map[string]any, len(p.providerOptions))
		for k, v := range p.providerOptions {
			cp.providerOptions[k] = maps.Clone(v)
		}
	}
	return &cp
}

// Limit returns only the n most relevant documents.
func (p *PendingReranking) Limit(n int) *PendingReranking {
	cp := p.clone()
	cp.limit = n
	return cp
}

// Provider selects the reranking provider or [Failover] chain.
func (p *PendingReranking) Provider(target ProviderTarget) *PendingReranking {
	cp := p.clone()
	cp.provider = target
	return cp
}

// Failover configures an ordered list of reranking providers to try on retryable errors.
func (p *PendingReranking) Failover(targets ...ProviderTarget) *PendingReranking {
	return p.Provider(Failover(targets...))
}

// Model overrides the reranking model ID.
func (p *PendingReranking) Model(model string) *PendingReranking {
	cp := p.clone()
	cp.model = model
	return cp
}

// Timeout sets the HTTP request timeout (defaults to 30 seconds).
func (p *PendingReranking) Timeout(d time.Duration) *PendingReranking {
	cp := p.clone()
	cp.timeout = d
	return cp
}

// Header attaches a custom HTTP header.
func (p *PendingReranking) Header(key, value string) *PendingReranking {
	cp := p.clone()
	if cp.headers == nil {
		cp.headers = map[string]string{}
	}
	cp.headers[key] = value
	return cp
}

// ProviderOption merges a provider-specific option into the request payload.
func (p *PendingReranking) ProviderOption(provider, key string, value any) *PendingReranking {
	cp := p.clone()
	if cp.providerOptions == nil {
		cp.providerOptions = map[string]map[string]any{}
	}
	if cp.providerOptions[provider] == nil {
		cp.providerOptions[provider] = map[string]any{}
	}
	cp.providerOptions[provider][key] = value
	return cp
}

// Run executes the reranking request.
func (p *PendingReranking) Run(ctx context.Context) (*RerankingResponse, error) {
	reg := From(ctx)
	candidates, err := reg.resolveRerankingProviders(p.provider)
	if err != nil {
		return nil, err
	}

	if len(p.documents) == 0 {
		return &RerankingResponse{
			Provider: candidates[0].provider.Name(),
			Model:    p.modelFor(candidates[0]),
		}, nil
	}

	var lastErr error
	for _, cand := range candidates {
		resp, err := p.attempt(ctx, reg, cand)
		if err == nil {
			return resp, nil
		}
		if !isFailoverEligible(err) {
			return nil, err
		}
		lastErr = err
	}
	return nil, lastErr
}

func (p *PendingReranking) modelFor(cand serviceCandidate[RerankingProvider]) string {
	if cand.model.tier == modelTierNamed && cand.model.id != "" {
		return cand.model.id
	}
	if p.model != "" {
		return p.model
	}
	return cand.provider.DefaultRerankingModel()
}

func (p *PendingReranking) attempt(ctx context.Context, reg *Registry, cand serviceCandidate[RerankingProvider]) (*RerankingResponse, error) {
	provider := cand.provider.Name()
	req := RerankingRequest{
		Model:           p.modelFor(cand),
		Documents:       p.documents,
		Query:           p.query,
		Limit:           p.limit,
		ProviderOptions: mergeProviderOptions(p.providerOptions, provider),
		Headers:         mergeHeaders(cand.headers, p.headers),
		Timeout:         p.timeout,
	}

	started := time.Now()
	ctx, span := startSpan(ctx, "laravel.ai.rerank",
		attribute.String("gen_ai.system", provider),
		attribute.String("gen_ai.request.model", req.Model),
	)
	dispatchEvent(ctx, Reranking{Provider: provider, Model: req.Model, DocumentCount: len(req.Documents)})

	resp, err := callRerankingProvider(ctx, reg, cand.provider, req)
	endSpan(span, err)
	if err != nil {
		dispatchEvent(ctx, RerankingFailed{Provider: provider, Model: req.Model, Err: err, Duration: time.Since(started)})
		return nil, err
	}

	dispatchEvent(ctx, Reranked{
		Provider:    provider,
		Model:       resp.Model,
		ResultCount: len(resp.Results),
		Usage:       resp.Usage,
		Duration:    time.Since(started),
	})
	return resp, nil
}

func callRerankingProvider(ctx context.Context, reg *Registry, provider RerankingProvider, req RerankingRequest) (*RerankingResponse, error) {
	var raw *RerankingProviderResponse
	var err error
	handled := false
	if fake := reg.RerankingFakeHook(); fake != nil {
		raw, handled, err = fake.Rerank(ctx, provider.Name(), req)
	}
	if !handled {
		raw, err = provider.Rerank(ctx, req)
	}
	if err != nil {
		return nil, err
	}

	resp := &RerankingResponse{
		Results:  slices.Clone(raw.Results),
		Usage:    raw.Usage,
		Provider: provider.Name(),
		Model:    raw.Model,
	}
	if resp.Model == "" {
		resp.Model = req.Model
	}
	for i := range resp.Results {
		result := &resp.Results[i]
		if result.Index < 0 || result.Index >= len(req.Documents) {
			return nil, &ProviderError{
				Provider: provider.Name(),
				Message:  fmt.Sprintf("reranking response ranked document %d of %d", result.Index, len(req.Documents)),
			}
		}
		result.Document = req.Documents[result.Index]
	}
	return resp, nil
}
