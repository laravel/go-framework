package ai

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"iter"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"go.laravel.com/cache"
	"go.laravel.com/db"
	"go.laravel.com/web"
)

// Embedding is a dense float32 vector returned by an embedding model. It aliases
// [db.Vector] so vectors can be inserted, scanned, and queried directly with
// [db.Query.WhereVectorSimilarTo] and [db.Query.OrderByVectorDistance].
type Embedding = db.Vector

// NewTextEmbedder returns a [db.TextEmbedder] backed by the AI SDK's configured
// embeddings provider (with document/query hints and caching). laravel.New
// attaches it to database connections and search automatically.
func NewTextEmbedder() db.TextEmbedder {
	return textEmbedder{}
}

type textEmbedder struct{}

func (textEmbedder) EmbedTexts(ctx context.Context, texts []string, dimensions int, forQuery bool) ([]db.Vector, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	req := Embeddings(texts...).Cache()
	if dimensions > 0 {
		req = req.Dimensions(dimensions)
	}
	if forQuery {
		req = req.ForQuery()
	} else {
		req = req.ForDocument()
	}
	res, err := req.Run(ctx)
	if err != nil {
		return nil, err
	}
	return res.Embeddings, nil
}

// CosineSimilarity computes the cosine similarity between two equal-length
// embeddings in [-1, 1]. Returns 0 when lengths differ or either vector is zero.
func CosineSimilarity(a, b Embedding) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		normA += x * x
		normB += y * y
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

// EmbeddingPurpose hints how generated embeddings will be used (consumed by
// models such as Gemini and Amazon Nova).
type EmbeddingPurpose string

const (
	PurposeDefault            EmbeddingPurpose = ""
	PurposeQuery              EmbeddingPurpose = "query"
	PurposeDocument           EmbeddingPurpose = "document"
	PurposeSemanticSimilarity EmbeddingPurpose = "semantic_similarity"
	PurposeClassification     EmbeddingPurpose = "classification"
	PurposeClustering         EmbeddingPurpose = "clustering"
	PurposeCodeQuery          EmbeddingPurpose = "code_query"
)

// EmbeddingInput is one item embedded into a single vector: plain text, a media
// [Attachment], or a multimodal combination of text and attachments.
type EmbeddingInput struct {
	Text        string       `json:"text,omitzero"`
	Attachments []Attachment `json:"attachments,omitzero"`
}

// TextEmbedding creates a plain-text [EmbeddingInput].
func TextEmbedding(text string) EmbeddingInput {
	return EmbeddingInput{Text: text}
}

// AttachmentEmbedding creates a single-attachment [EmbeddingInput].
func AttachmentEmbedding(att Attachment) EmbeddingInput {
	return EmbeddingInput{Attachments: []Attachment{att}}
}

// MultimodalEmbedding combines text and one or more attachments into a single
// joint [EmbeddingInput] (supported by Gemini `gemini-embedding-2`).
func MultimodalEmbedding(text string, attachments ...Attachment) EmbeddingInput {
	return EmbeddingInput{
		Text:        text,
		Attachments: append([]Attachment(nil), attachments...),
	}
}

// IsTextOnly reports whether the input contains only text and no attachments.
func (in EmbeddingInput) IsTextOnly() bool {
	return len(in.Attachments) == 0
}

// EmbeddingRequest is the normalized single-batch request handed to an
// [EmbeddingProvider].
type EmbeddingRequest struct {
	Model           string
	Inputs          []EmbeddingInput
	Dimensions      int
	Purpose         EmbeddingPurpose
	ProviderOptions map[string]any
	Headers         map[string]string
	Timeout         time.Duration
}

// EmbeddingProviderResponse is the raw response returned by an [EmbeddingProvider].
type EmbeddingProviderResponse struct {
	Embeddings []Embedding
	Usage      Usage
	Model      string
}

// EmbeddingProvider is implemented by providers that generate vector embeddings.
type EmbeddingProvider interface {
	Name() string
	DefaultEmbeddingModel() string
	DefaultEmbeddingDimensions() int
	MaxEmbeddingBatchSize() int
	Embed(ctx context.Context, req EmbeddingRequest) (*EmbeddingProviderResponse, error)
}

// EmbeddingFakeHook is implemented by aitest to intercept embedding requests.
type EmbeddingFakeHook interface {
	Embed(ctx context.Context, providerName string, req EmbeddingRequest) (*EmbeddingProviderResponse, bool, error)
	Cache() *cache.Cache
}

// EmbeddingResponse holds the vector and metadata for a single [Embed] call.
type EmbeddingResponse struct {
	Embedding Embedding `json:"embedding"`
	Usage     Usage     `json:"usage"`
	Provider  string    `json:"provider"`
	Model     string    `json:"model"`
	Cached    bool      `json:"cached"`
}

// EmbeddingsResponse holds the ordered vectors and metadata for an [Embeddings]
// batch call.
type EmbeddingsResponse struct {
	Embeddings []Embedding `json:"embeddings"`
	Usage      Usage       `json:"usage"`
	Provider   string      `json:"provider"`
	Model      string      `json:"model"`
	CacheHits  int         `json:"cache_hits"`
}

// EmbeddingBatch is one completed chunk yielded by [PendingEmbeddings.Stream].
type EmbeddingBatch struct {
	Offset     int         `json:"offset"`
	Embeddings []Embedding `json:"embeddings"`
	Usage      Usage       `json:"usage"`
	Provider   string      `json:"provider"`
	Model      string      `json:"model"`
}

type embeddingOptions struct {
	inputs          []EmbeddingInput
	provider        ProviderTarget
	model           string
	dimensions      int
	purpose         EmbeddingPurpose
	timeout         time.Duration
	headers         map[string]string
	providerOptions map[string]map[string]any
	cacheOverride   *bool
	cacheTTL        time.Duration
	cacheStore      string
	batchSize       int
	concurrency     int
	deduplicate     bool
}

func defaultEmbeddingOptions(inputs ...EmbeddingInput) embeddingOptions {
	return embeddingOptions{
		inputs:      inputs,
		concurrency: 1,
		deduplicate: true,
	}
}

func (o embeddingOptions) clone() embeddingOptions {
	cp := o
	cp.inputs = append([]EmbeddingInput(nil), o.inputs...)
	cp.headers = maps.Clone(o.headers)
	if o.providerOptions != nil {
		cp.providerOptions = make(map[string]map[string]any, len(o.providerOptions))
		for k, v := range o.providerOptions {
			cp.providerOptions[k] = maps.Clone(v)
		}
	}
	return cp
}

// PendingEmbedding configures and runs a single-vector embedding call.
type PendingEmbedding struct {
	opts embeddingOptions
}

// Embed starts a single-vector embedding call for text.
func Embed(text string) *PendingEmbedding {
	return &PendingEmbedding{opts: defaultEmbeddingOptions(TextEmbedding(text))}
}

// EmbedAttachment starts a single-vector embedding call for a media [Attachment].
func EmbedAttachment(att Attachment) *PendingEmbedding {
	return &PendingEmbedding{opts: defaultEmbeddingOptions(AttachmentEmbedding(att))}
}

// EmbedUpload starts a single-vector embedding call directly from a [*web.Upload].
func EmbedUpload(upload *web.Upload) *PendingEmbedding {
	return EmbedAttachment(FromUpload(upload))
}

// EmbedInput starts a single-vector embedding call for an explicit [EmbeddingInput].
func EmbedInput(input EmbeddingInput) *PendingEmbedding {
	return &PendingEmbedding{opts: defaultEmbeddingOptions(input)}
}

// Attach appends a media attachment to make this embedding multimodal.
func (p *PendingEmbedding) Attach(att Attachment) *PendingEmbedding {
	cp := p.opts.clone()
	if len(cp.inputs) == 0 {
		cp.inputs = []EmbeddingInput{{}}
	}
	cp.inputs[0].Attachments = append(cp.inputs[0].Attachments, att)
	return &PendingEmbedding{opts: cp}
}

// Dimensions sets the requested output vector dimensions.
func (p *PendingEmbedding) Dimensions(n int) *PendingEmbedding {
	cp := p.opts.clone()
	cp.dimensions = n
	return &PendingEmbedding{opts: cp}
}

// ForDocument hints that this embedding represents an indexed document.
func (p *PendingEmbedding) ForDocument() *PendingEmbedding { return p.Purpose(PurposeDocument) }

// ForQuery hints that this embedding represents a search query.
func (p *PendingEmbedding) ForQuery() *PendingEmbedding { return p.Purpose(PurposeQuery) }

// Purpose sets the [EmbeddingPurpose] hint sent to supporting models.
func (p *PendingEmbedding) Purpose(purpose EmbeddingPurpose) *PendingEmbedding {
	cp := p.opts.clone()
	cp.purpose = purpose
	return &PendingEmbedding{opts: cp}
}

// Provider selects the embedding provider (registered name or runtime BYOK).
// Embeddings do not support failover chains.
func (p *PendingEmbedding) Provider(target ProviderTarget) *PendingEmbedding {
	cp := p.opts.clone()
	cp.provider = target
	return &PendingEmbedding{opts: cp}
}

// Model overrides the embedding model ID.
func (p *PendingEmbedding) Model(model string) *PendingEmbedding {
	cp := p.opts.clone()
	cp.model = model
	return &PendingEmbedding{opts: cp}
}

// Timeout sets the per-request HTTP timeout.
func (p *PendingEmbedding) Timeout(d time.Duration) *PendingEmbedding {
	cp := p.opts.clone()
	cp.timeout = d
	return &PendingEmbedding{opts: cp}
}

// Header attaches a custom HTTP header (excluded from cache keys).
func (p *PendingEmbedding) Header(key, value string) *PendingEmbedding {
	cp := p.opts.clone()
	if cp.headers == nil {
		cp.headers = map[string]string{}
	}
	cp.headers[key] = value
	return &PendingEmbedding{opts: cp}
}

// ProviderOption merges a provider-specific option into the request payload.
func (p *PendingEmbedding) ProviderOption(provider, key string, value any) *PendingEmbedding {
	cp := p.opts.clone()
	if cp.providerOptions == nil {
		cp.providerOptions = map[string]map[string]any{}
	}
	if cp.providerOptions[provider] == nil {
		cp.providerOptions[provider] = map[string]any{}
	}
	cp.providerOptions[provider][key] = value
	return &PendingEmbedding{opts: cp}
}

// Cache enables embedding caching with the configured default TTL (30 days).
func (p *PendingEmbedding) Cache() *PendingEmbedding {
	cp := p.opts.clone()
	v := true
	cp.cacheOverride = &v
	return &PendingEmbedding{opts: cp}
}

// CacheFor enables embedding caching with an explicit TTL.
func (p *PendingEmbedding) CacheFor(ttl time.Duration) *PendingEmbedding {
	cp := p.opts.clone()
	v := true
	cp.cacheOverride = &v
	cp.cacheTTL = ttl
	return &PendingEmbedding{opts: cp}
}

// CacheStore selects a named cache store for this call.
func (p *PendingEmbedding) CacheStore(name string) *PendingEmbedding {
	cp := p.opts.clone()
	cp.cacheStore = name
	return &PendingEmbedding{opts: cp}
}

// WithoutCache disables caching for this call even when global caching is on.
func (p *PendingEmbedding) WithoutCache() *PendingEmbedding {
	cp := p.opts.clone()
	v := false
	cp.cacheOverride = &v
	return &PendingEmbedding{opts: cp}
}

// Run executes the single-vector embedding call.
func (p *PendingEmbedding) Run(ctx context.Context) (*EmbeddingResponse, error) {
	batch, err := (&PendingEmbeddings{opts: p.opts}).Run(ctx)
	if err != nil {
		return nil, err
	}
	if len(batch.Embeddings) == 0 {
		return nil, fmt.Errorf("ai: provider %q returned no embedding", batch.Provider)
	}
	return &EmbeddingResponse{
		Embedding: batch.Embeddings[0],
		Usage:     batch.Usage,
		Provider:  batch.Provider,
		Model:     batch.Model,
		Cached:    batch.CacheHits > 0,
	}, nil
}

// PendingEmbeddings configures and runs a multi-input embedding batch.
type PendingEmbeddings struct {
	opts embeddingOptions
}

// Embeddings starts a batch embedding call for one or more text inputs.
func Embeddings(texts ...string) *PendingEmbeddings {
	inputs := make([]EmbeddingInput, len(texts))
	for i, t := range texts {
		inputs[i] = TextEmbedding(t)
	}
	return &PendingEmbeddings{opts: defaultEmbeddingOptions(inputs...)}
}

// Input appends an [Attachment] as a separate item in the batch.
func (p *PendingEmbeddings) Input(att Attachment) *PendingEmbeddings {
	cp := p.opts.clone()
	cp.inputs = append(cp.inputs, AttachmentEmbedding(att))
	return &PendingEmbeddings{opts: cp}
}

// InputText appends a plain-text item to the batch.
func (p *PendingEmbeddings) InputText(text string) *PendingEmbeddings {
	cp := p.opts.clone()
	cp.inputs = append(cp.inputs, TextEmbedding(text))
	return &PendingEmbeddings{opts: cp}
}

// Multimodal appends a combined text+attachments item to the batch.
func (p *PendingEmbeddings) Multimodal(text string, attachments ...Attachment) *PendingEmbeddings {
	cp := p.opts.clone()
	cp.inputs = append(cp.inputs, MultimodalEmbedding(text, attachments...))
	return &PendingEmbeddings{opts: cp}
}

// Dimensions sets the requested output vector dimensions.
func (p *PendingEmbeddings) Dimensions(n int) *PendingEmbeddings {
	cp := p.opts.clone()
	cp.dimensions = n
	return &PendingEmbeddings{opts: cp}
}

// ForDocument hints that these embeddings represent indexed documents.
func (p *PendingEmbeddings) ForDocument() *PendingEmbeddings { return p.Purpose(PurposeDocument) }

// ForQuery hints that these embeddings represent search queries.
func (p *PendingEmbeddings) ForQuery() *PendingEmbeddings { return p.Purpose(PurposeQuery) }

// Purpose sets the [EmbeddingPurpose] hint.
func (p *PendingEmbeddings) Purpose(purpose EmbeddingPurpose) *PendingEmbeddings {
	cp := p.opts.clone()
	cp.purpose = purpose
	return &PendingEmbeddings{opts: cp}
}

// Provider selects the embedding provider (registered name or runtime BYOK).
// Embeddings do not support failover chains.
func (p *PendingEmbeddings) Provider(target ProviderTarget) *PendingEmbeddings {
	cp := p.opts.clone()
	cp.provider = target
	return &PendingEmbeddings{opts: cp}
}

// Model overrides the embedding model ID.
func (p *PendingEmbeddings) Model(model string) *PendingEmbeddings {
	cp := p.opts.clone()
	cp.model = model
	return &PendingEmbeddings{opts: cp}
}

// Timeout sets the per-request HTTP timeout.
func (p *PendingEmbeddings) Timeout(d time.Duration) *PendingEmbeddings {
	cp := p.opts.clone()
	cp.timeout = d
	return &PendingEmbeddings{opts: cp}
}

// Header attaches a custom HTTP header (excluded from cache keys).
func (p *PendingEmbeddings) Header(key, value string) *PendingEmbeddings {
	cp := p.opts.clone()
	if cp.headers == nil {
		cp.headers = map[string]string{}
	}
	cp.headers[key] = value
	return &PendingEmbeddings{opts: cp}
}

// ProviderOption merges a provider-specific option into the request payload.
func (p *PendingEmbeddings) ProviderOption(provider, key string, value any) *PendingEmbeddings {
	cp := p.opts.clone()
	if cp.providerOptions == nil {
		cp.providerOptions = map[string]map[string]any{}
	}
	if cp.providerOptions[provider] == nil {
		cp.providerOptions[provider] = map[string]any{}
	}
	cp.providerOptions[provider][key] = value
	return &PendingEmbeddings{opts: cp}
}

// Cache enables embedding caching with the configured default TTL (30 days).
func (p *PendingEmbeddings) Cache() *PendingEmbeddings {
	cp := p.opts.clone()
	v := true
	cp.cacheOverride = &v
	return &PendingEmbeddings{opts: cp}
}

// CacheFor enables embedding caching with an explicit TTL.
func (p *PendingEmbeddings) CacheFor(ttl time.Duration) *PendingEmbeddings {
	cp := p.opts.clone()
	v := true
	cp.cacheOverride = &v
	cp.cacheTTL = ttl
	return &PendingEmbeddings{opts: cp}
}

// CacheStore selects a named cache store for this batch.
func (p *PendingEmbeddings) CacheStore(name string) *PendingEmbeddings {
	cp := p.opts.clone()
	cp.cacheStore = name
	return &PendingEmbeddings{opts: cp}
}

// WithoutCache disables caching for this batch.
func (p *PendingEmbeddings) WithoutCache() *PendingEmbeddings {
	cp := p.opts.clone()
	v := false
	cp.cacheOverride = &v
	return &PendingEmbeddings{opts: cp}
}

// Batch sets the maximum number of inputs per provider request.
func (p *PendingEmbeddings) Batch(size int) *PendingEmbeddings {
	cp := p.opts.clone()
	cp.batchSize = size
	return &PendingEmbeddings{opts: cp}
}

// Concurrency sets the maximum number of batch requests executed in parallel.
func (p *PendingEmbeddings) Concurrency(n int) *PendingEmbeddings {
	cp := p.opts.clone()
	if n < 1 {
		n = 1
	}
	cp.concurrency = n
	return &PendingEmbeddings{opts: cp}
}

// Deduplicate toggles deduplicating identical inputs within a batch (true by
// default).
func (p *PendingEmbeddings) Deduplicate(enabled bool) *PendingEmbeddings {
	cp := p.opts.clone()
	cp.deduplicate = enabled
	return &PendingEmbeddings{opts: cp}
}

// Run generates all embeddings and returns them in the original input order.
func (p *PendingEmbeddings) Run(ctx context.Context) (*EmbeddingsResponse, error) {
	reg := From(ctx)
	cfg := reg.Config()

	prov, headers, err := reg.resolveEmbeddingProvider(p.opts.provider)
	if err != nil {
		return nil, err
	}

	model := p.opts.model
	if model == "" {
		model = prov.DefaultEmbeddingModel()
	}
	dimensions := p.opts.dimensions
	if dimensions <= 0 {
		dimensions = prov.DefaultEmbeddingDimensions()
	}
	if len(p.opts.inputs) == 0 {
		return &EmbeddingsResponse{
			Embeddings: []Embedding{},
			Provider:   prov.Name(),
			Model:      model,
		}, nil
	}

	inputs, err := resolveEmbeddingInputs(ctx, p.opts.inputs, reg.basePath)
	if err != nil {
		return nil, err
	}

	provOpts := mergeProviderOptions(p.opts.providerOptions, prov.Name())
	mergedHeaders := maps.Clone(headers)
	if mergedHeaders == nil {
		mergedHeaders = map[string]string{}
	}
	maps.Copy(mergedHeaders, p.opts.headers)

	started := time.Now()
	ctx, span := startSpan(ctx, "ai.embed",
		attribute.String("gen_ai.system", prov.Name()),
		attribute.String("gen_ai.request.model", model),
		attribute.Int("gen_ai.embeddings.dimension.count", dimensions),
	)
	dispatchEvent(ctx, GeneratingEmbeddings{
		Provider:   prov.Name(),
		Model:      model,
		InputCount: len(inputs),
		Dimensions: dimensions,
	})

	useCache := cfg.EmbeddingsCache
	if p.opts.cacheOverride != nil {
		useCache = *p.opts.cacheOverride
	}
	cacheTTL := p.opts.cacheTTL
	if cacheTTL <= 0 {
		cacheTTL = cfg.EmbeddingsCacheTTL
		if cacheTTL <= 0 {
			cacheTTL = 30 * 24 * time.Hour
		}
	}
	cacheStoreName := p.opts.cacheStore
	if cacheStoreName == "" {
		cacheStoreName = cfg.EmbeddingsCacheStore
	}

	var activeCache *cache.Cache
	if useCache {
		if fake := reg.EmbeddingFakeHook(); fake != nil && fake.Cache() != nil {
			activeCache = fake.Cache()
		} else if cacheStoreName != "" {
			activeCache = cache.Use(cacheStoreName).Resolve(ctx)
		} else {
			activeCache = cache.From(ctx)
		}
	}

	results := make([]Embedding, len(inputs))
	resolved := make([]bool, len(inputs))
	cacheHits := 0
	var totalUsage Usage
	resolvedModel := model

	// 1. Check cache if enabled.
	inputKeys := make([]string, len(inputs))
	if activeCache != nil {
		if cfg.EmbeddingsCacheIndividually || len(inputs) == 1 {
			for i, in := range inputs {
				inputKeys[i] = embeddingCacheKey(prov.Name(), model, dimensions, p.opts.purpose, provOpts, in)
			}
			uniqueKeys := dedupStrings(inputKeys)
			found, err := cacheManyEmbeddings(ctx, activeCache, uniqueKeys)
			if err == nil {
				for i, k := range inputKeys {
					if vec, ok := found[k]; ok {
						results[i] = vec
						resolved[i] = true
						cacheHits++
					}
				}
			}
		} else {
			batchKey := embeddingBatchCacheKey(prov.Name(), model, dimensions, p.opts.purpose, provOpts, inputs)
			if vecs, ok, err := cache.Get[[]Embedding](ctx, batchKey); err == nil && ok && len(vecs) == len(inputs) {
				copy(results, vecs)
				cacheHits = len(inputs)
				for i := range resolved {
					resolved[i] = true
				}
			}
		}
	}

	// 2. Collect cache misses and optionally deduplicate identical inputs.
	var missIndices []int
	for i, ok := range resolved {
		if !ok {
			missIndices = append(missIndices, i)
		}
	}
	cacheMisses := len(missIndices)

	if len(missIndices) > 0 {
		var uniqueInputs []EmbeddingInput
		var uniqueGroups [][]int

		if p.opts.deduplicate {
			indexByKey := map[string]int{}
			for _, origIdx := range missIndices {
				k := inputKeys[origIdx]
				if k == "" {
					k = embeddingCacheKey(prov.Name(), model, dimensions, p.opts.purpose, provOpts, inputs[origIdx])
					inputKeys[origIdx] = k
				}
				if uIdx, ok := indexByKey[k]; ok {
					uniqueGroups[uIdx] = append(uniqueGroups[uIdx], origIdx)
				} else {
					indexByKey[k] = len(uniqueInputs)
					uniqueInputs = append(uniqueInputs, inputs[origIdx])
					uniqueGroups = append(uniqueGroups, []int{origIdx})
				}
			}
		} else {
			uniqueInputs = make([]EmbeddingInput, len(missIndices))
			uniqueGroups = make([][]int, len(missIndices))
			for i, origIdx := range missIndices {
				uniqueInputs[i] = inputs[origIdx]
				uniqueGroups[i] = []int{origIdx}
			}
		}

		chunkSize := effectiveEmbeddingBatchSize(p.opts.batchSize, prov.MaxEmbeddingBatchSize())
		chunks := splitEmbeddingChunks(uniqueInputs, chunkSize)

		chunkResults, usage, finalModel, err := executeEmbeddingChunks(
			ctx, reg, prov, model, dimensions, p.opts.purpose, provOpts, mergedHeaders, p.opts.timeout, chunks, p.opts.concurrency,
		)
		if err != nil {
			endSpan(span, err)
			dispatchEvent(ctx, EmbeddingsFailed{
				Provider:   prov.Name(),
				Model:      model,
				InputCount: len(inputs),
				Err:        err,
				Duration:   time.Since(started),
			})
			return nil, err
		}
		totalUsage = usage
		if finalModel != "" {
			resolvedModel = finalModel
		}

		// Fan out results to original indices and populate cache.
		toCache := map[string]any{}
		for uIdx, vec := range chunkResults {
			for _, origIdx := range uniqueGroups[uIdx] {
				results[origIdx] = slices.Clone(vec)
				if activeCache != nil && (cfg.EmbeddingsCacheIndividually || len(inputs) == 1) {
					toCache[inputKeys[origIdx]] = vec
				}
			}
		}
		if activeCache != nil {
			if cfg.EmbeddingsCacheIndividually || len(inputs) == 1 {
				if len(toCache) > 0 {
					_ = activeCache.PutMany(ctx, toCache, cacheTTL)
				}
			} else {
				batchKey := embeddingBatchCacheKey(prov.Name(), model, dimensions, p.opts.purpose, provOpts, inputs)
				_ = activeCache.Put(ctx, batchKey, results, cacheTTL)
			}
		}
	}

	outDims := dimensions
	if outDims <= 0 && len(results) > 0 {
		outDims = len(results[0])
	}
	endSpan(span, nil,
		attribute.Int64("gen_ai.usage.input_tokens", int64(totalUsage.InputTokens)),
		attribute.Int("gen_ai.embeddings.dimension.count", outDims),
	)
	dispatchEvent(ctx, EmbeddingsGenerated{
		Provider:    prov.Name(),
		Model:       resolvedModel,
		InputCount:  len(inputs),
		Dimensions:  outDims,
		Usage:       totalUsage,
		CacheHits:   cacheHits,
		CacheMisses: cacheMisses,
		Duration:    time.Since(started),
	})

	return &EmbeddingsResponse{
		Embeddings: results,
		Usage:      totalUsage,
		Provider:   prov.Name(),
		Model:      resolvedModel,
		CacheHits:  cacheHits,
	}, nil
}

// Stream yields each completed [EmbeddingBatch] as soon as its chunk finishes.
// When [PendingEmbeddings.Concurrency] is greater than 1, batches may arrive
// out of order; use [EmbeddingBatch.Offset] to map vectors back to input items.
// Stream honors embedding caching and dispatches [GeneratingEmbeddings],
// [EmbeddingsGenerated], and [EmbeddingsFailed] events just like [Run].
func (p *PendingEmbeddings) Stream(ctx context.Context) iter.Seq2[EmbeddingBatch, error] {
	return func(yield func(EmbeddingBatch, error) bool) {
		reg := From(ctx)
		cfg := reg.Config()
		prov, headers, err := reg.resolveEmbeddingProvider(p.opts.provider)
		if err != nil {
			yield(EmbeddingBatch{}, err)
			return
		}
		model := p.opts.model
		if model == "" {
			model = prov.DefaultEmbeddingModel()
		}
		dimensions := p.opts.dimensions
		if dimensions <= 0 {
			dimensions = prov.DefaultEmbeddingDimensions()
		}
		if len(p.opts.inputs) == 0 {
			return
		}
		inputs, err := resolveEmbeddingInputs(ctx, p.opts.inputs, reg.basePath)
		if err != nil {
			yield(EmbeddingBatch{}, err)
			return
		}
		provOpts := mergeProviderOptions(p.opts.providerOptions, prov.Name())
		mergedHeaders := maps.Clone(headers)
		if mergedHeaders == nil {
			mergedHeaders = map[string]string{}
		}
		maps.Copy(mergedHeaders, p.opts.headers)

		started := time.Now()
		ctx, span := startSpan(ctx, "ai.embed",
			attribute.String("gen_ai.system", prov.Name()),
			attribute.String("gen_ai.request.model", model),
			attribute.Int("gen_ai.embeddings.dimension.count", dimensions),
		)
		dispatchEvent(ctx, GeneratingEmbeddings{
			Provider:   prov.Name(),
			Model:      model,
			InputCount: len(inputs),
			Dimensions: dimensions,
		})

		useCache := cfg.EmbeddingsCache
		if p.opts.cacheOverride != nil {
			useCache = *p.opts.cacheOverride
		}
		cacheTTL := p.opts.cacheTTL
		if cacheTTL <= 0 {
			cacheTTL = cfg.EmbeddingsCacheTTL
			if cacheTTL <= 0 {
				cacheTTL = 30 * 24 * time.Hour
			}
		}
		cacheStoreName := p.opts.cacheStore
		if cacheStoreName == "" {
			cacheStoreName = cfg.EmbeddingsCacheStore
		}

		var activeCache *cache.Cache
		if useCache {
			if fake := reg.EmbeddingFakeHook(); fake != nil && fake.Cache() != nil {
				activeCache = fake.Cache()
			} else if cacheStoreName != "" {
				activeCache = cache.Use(cacheStoreName).Resolve(ctx)
			} else {
				activeCache = cache.From(ctx)
			}
		}

		chunkSize := effectiveEmbeddingBatchSize(p.opts.batchSize, prov.MaxEmbeddingBatchSize())
		chunks := splitEmbeddingChunks(inputs, chunkSize)

		// Preload cache hits.
		individualCache := activeCache != nil && (cfg.EmbeddingsCacheIndividually || len(inputs) == 1)
		inputKeys := make([]string, len(inputs))
		cachedVecs := make([]Embedding, len(inputs))
		cachedMask := make([]bool, len(inputs))
		totalCacheHits := 0
		batchCached := false

		if activeCache != nil {
			if individualCache {
				for i, in := range inputs {
					inputKeys[i] = embeddingCacheKey(prov.Name(), model, dimensions, p.opts.purpose, provOpts, in)
				}
				uniqueKeys := dedupStrings(inputKeys)
				if found, cerr := cacheManyEmbeddings(ctx, activeCache, uniqueKeys); cerr == nil {
					for i, k := range inputKeys {
						if vec, ok := found[k]; ok {
							cachedVecs[i] = vec
							cachedMask[i] = true
							totalCacheHits++
						}
					}
				}
			} else {
				batchKey := embeddingBatchCacheKey(prov.Name(), model, dimensions, p.opts.purpose, provOpts, inputs)
				if vecs, ok, cerr := cache.Get[[]Embedding](ctx, batchKey); cerr == nil && ok && len(vecs) == len(inputs) {
					copy(cachedVecs, vecs)
					for i := range cachedMask {
						cachedMask[i] = true
					}
					totalCacheHits = len(inputs)
					batchCached = true
				}
			}
		}
		totalCacheMisses := len(inputs) - totalCacheHits

		type batchResult struct {
			batch EmbeddingBatch
			err   error
		}
		conc := max(1, min(p.opts.concurrency, len(chunks)))
		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		sem := make(chan struct{}, conc)
		resultsCh := make(chan batchResult, len(chunks))

		var wg sync.WaitGroup
		for _, ch := range chunks {
			wg.Add(1)
			go func(chunk embeddingChunk) {
				defer wg.Done()

				chunkVecs := make([]Embedding, len(chunk.inputs))
				var missRel []int
				for i := range chunk.inputs {
					globalIdx := chunk.offset + i
					if cachedMask[globalIdx] {
						chunkVecs[i] = slices.Clone(cachedVecs[globalIdx])
					} else {
						missRel = append(missRel, i)
					}
				}

				if len(missRel) == 0 {
					select {
					case resultsCh <- batchResult{batch: EmbeddingBatch{
						Offset:     chunk.offset,
						Embeddings: chunkVecs,
						Provider:   prov.Name(),
						Model:      model,
					}}:
					case <-runCtx.Done():
					}
					return
				}

				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-runCtx.Done():
					return
				}

				// Deduplicate misses within this chunk when enabled.
				var uniqueMissInputs []EmbeddingInput
				var uniqueGroups [][]int
				if p.opts.deduplicate {
					indexByKey := map[string]int{}
					for _, rel := range missRel {
						globalIdx := chunk.offset + rel
						k := inputKeys[globalIdx]
						if k == "" {
							k = embeddingCacheKey(prov.Name(), model, dimensions, p.opts.purpose, provOpts, chunk.inputs[rel])
						}
						if uIdx, ok := indexByKey[k]; ok {
							uniqueGroups[uIdx] = append(uniqueGroups[uIdx], rel)
						} else {
							indexByKey[k] = len(uniqueMissInputs)
							uniqueMissInputs = append(uniqueMissInputs, chunk.inputs[rel])
							uniqueGroups = append(uniqueGroups, []int{rel})
						}
					}
				} else {
					uniqueMissInputs = make([]EmbeddingInput, len(missRel))
					uniqueGroups = make([][]int, len(missRel))
					for i, rel := range missRel {
						uniqueMissInputs[i] = chunk.inputs[rel]
						uniqueGroups[i] = []int{rel}
					}
				}

				resp, callErr := invokeEmbeddingProvider(runCtx, reg, prov, EmbeddingRequest{
					Model:           model,
					Inputs:          uniqueMissInputs,
					Dimensions:      dimensions,
					Purpose:         p.opts.purpose,
					ProviderOptions: provOpts,
					Headers:         mergedHeaders,
					Timeout:         p.opts.timeout,
				})
				if callErr != nil {
					select {
					case resultsCh <- batchResult{err: callErr}:
					case <-runCtx.Done():
					}
					return
				}

				toCache := map[string]any{}
				for uIdx, vec := range resp.Embeddings {
					for _, rel := range uniqueGroups[uIdx] {
						chunkVecs[rel] = slices.Clone(vec)
						if individualCache {
							toCache[inputKeys[chunk.offset+rel]] = vec
						}
					}
				}
				if individualCache && len(toCache) > 0 {
					_ = activeCache.PutMany(runCtx, toCache, cacheTTL)
				}

				m := resp.Model
				if m == "" {
					m = model
				}
				select {
				case resultsCh <- batchResult{batch: EmbeddingBatch{
					Offset:     chunk.offset,
					Embeddings: chunkVecs,
					Usage:      resp.Usage,
					Provider:   prov.Name(),
					Model:      m,
				}}:
				case <-runCtx.Done():
				}
			}(ch)
		}

		go func() {
			wg.Wait()
			close(resultsCh)
		}()

		var totalUsage Usage
		resolvedModel := model
		outDims := dimensions
		var fullResults []Embedding
		if activeCache != nil && !individualCache && !batchCached {
			fullResults = make([]Embedding, len(inputs))
		}

		for item := range resultsCh {
			if item.err != nil {
				cancel()
				endSpan(span, item.err)
				dispatchEvent(ctx, EmbeddingsFailed{
					Provider:   prov.Name(),
					Model:      model,
					InputCount: len(inputs),
					Err:        item.err,
					Duration:   time.Since(started),
				})
				yield(EmbeddingBatch{}, item.err)
				return
			}
			totalUsage = totalUsage.Add(item.batch.Usage)
			if item.batch.Model != "" {
				resolvedModel = item.batch.Model
			}
			if outDims <= 0 && len(item.batch.Embeddings) > 0 {
				outDims = len(item.batch.Embeddings[0])
			}
			if fullResults != nil {
				for i, vec := range item.batch.Embeddings {
					fullResults[item.batch.Offset+i] = vec
				}
			}
			if !yield(item.batch, nil) {
				cancel()
				endSpan(span, nil)
				return
			}
		}

		if fullResults != nil {
			batchKey := embeddingBatchCacheKey(prov.Name(), model, dimensions, p.opts.purpose, provOpts, inputs)
			_ = activeCache.Put(ctx, batchKey, fullResults, cacheTTL)
		}

		endSpan(span, nil,
			attribute.Int64("gen_ai.usage.input_tokens", int64(totalUsage.InputTokens)),
			attribute.Int("gen_ai.embeddings.dimension.count", outDims),
		)
		dispatchEvent(ctx, EmbeddingsGenerated{
			Provider:    prov.Name(),
			Model:       resolvedModel,
			InputCount:  len(inputs),
			Dimensions:  outDims,
			Usage:       totalUsage,
			CacheHits:   totalCacheHits,
			CacheMisses: totalCacheMisses,
			Duration:    time.Since(started),
		})
	}
}

type embeddingChunk struct {
	offset int
	inputs []EmbeddingInput
}

func splitEmbeddingChunks(inputs []EmbeddingInput, chunkSize int) []embeddingChunk {
	if chunkSize <= 0 || chunkSize >= len(inputs) {
		return []embeddingChunk{{offset: 0, inputs: inputs}}
	}
	var chunks []embeddingChunk
	for off := 0; off < len(inputs); off += chunkSize {
		end := min(off+chunkSize, len(inputs))
		chunks = append(chunks, embeddingChunk{offset: off, inputs: inputs[off:end]})
	}
	return chunks
}

func effectiveEmbeddingBatchSize(requested, providerLimit int) int {
	switch {
	case requested > 0 && providerLimit > 0:
		return min(requested, providerLimit)
	case requested > 0:
		return requested
	case providerLimit > 0:
		return providerLimit
	default:
		return 2048
	}
}

func executeEmbeddingChunks(
	ctx context.Context,
	reg *Registry,
	prov EmbeddingProvider,
	model string,
	dimensions int,
	purpose EmbeddingPurpose,
	provOpts map[string]any,
	headers map[string]string,
	timeout time.Duration,
	chunks []embeddingChunk,
	concurrency int,
) ([]Embedding, Usage, string, error) {
	total := 0
	for _, ch := range chunks {
		total += len(ch.inputs)
	}
	out := make([]Embedding, total)

	if len(chunks) == 1 || concurrency <= 1 {
		var usage Usage
		resolvedModel := model
		for _, ch := range chunks {
			resp, err := invokeEmbeddingProvider(ctx, reg, prov, EmbeddingRequest{
				Model:           model,
				Inputs:          ch.inputs,
				Dimensions:      dimensions,
				Purpose:         purpose,
				ProviderOptions: provOpts,
				Headers:         headers,
				Timeout:         timeout,
			})
			if err != nil {
				return nil, Usage{}, "", err
			}
			if len(resp.Embeddings) != len(ch.inputs) {
				return nil, Usage{}, "", fmt.Errorf("ai: provider %q returned %d embeddings for %d inputs", prov.Name(), len(resp.Embeddings), len(ch.inputs))
			}
			copy(out[ch.offset:], resp.Embeddings)
			usage = usage.Add(resp.Usage)
			if resp.Model != "" {
				resolvedModel = resp.Model
			}
		}
		return out, usage, resolvedModel, nil
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	sem := make(chan struct{}, min(concurrency, len(chunks)))
	var (
		mu            sync.Mutex
		firstErr      error
		totalUsage    Usage
		resolvedModel = model
		wg            sync.WaitGroup
	)
	for _, ch := range chunks {
		wg.Add(1)
		go func(chunk embeddingChunk) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-runCtx.Done():
				return
			}
			resp, err := invokeEmbeddingProvider(runCtx, reg, prov, EmbeddingRequest{
				Model:           model,
				Inputs:          chunk.inputs,
				Dimensions:      dimensions,
				Purpose:         purpose,
				ProviderOptions: provOpts,
				Headers:         headers,
				Timeout:         timeout,
			})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
					cancel()
				}
				return
			}
			if len(resp.Embeddings) != len(chunk.inputs) {
				if firstErr == nil {
					firstErr = fmt.Errorf("ai: provider %q returned %d embeddings for %d inputs", prov.Name(), len(resp.Embeddings), len(chunk.inputs))
					cancel()
				}
				return
			}
			copy(out[chunk.offset:], resp.Embeddings)
			totalUsage = totalUsage.Add(resp.Usage)
			if resp.Model != "" {
				resolvedModel = resp.Model
			}
		}(ch)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, Usage{}, "", firstErr
	}
	return out, totalUsage, resolvedModel, nil
}

func invokeEmbeddingProvider(ctx context.Context, reg *Registry, prov EmbeddingProvider, req EmbeddingRequest) (*EmbeddingProviderResponse, error) {
	if fake := reg.EmbeddingFakeHook(); fake != nil {
		if resp, handled, err := fake.Embed(ctx, prov.Name(), req); handled {
			return resp, err
		}
	}
	return prov.Embed(ctx, req)
}

func resolveEmbeddingInputs(ctx context.Context, inputs []EmbeddingInput, basePath string) ([]EmbeddingInput, error) {
	out := make([]EmbeddingInput, len(inputs))
	for i, in := range inputs {
		cp := EmbeddingInput{Text: in.Text}
		if len(in.Attachments) > 0 {
			cp.Attachments = make([]Attachment, len(in.Attachments))
			for j, att := range in.Attachments {
				if err := att.resolve(ctx, basePath); err != nil {
					return nil, err
				}
				cp.Attachments[j] = att
			}
		}
		out[i] = cp
	}
	return out, nil
}

func cacheManyEmbeddings(ctx context.Context, c *cache.Cache, keys []string) (map[string]Embedding, error) {
	raw, err := c.Many[Embedding](ctx, keys...)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func embeddingCacheKey(provider, model string, dims int, purpose EmbeddingPurpose, opts map[string]any, in EmbeddingInput) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "v1|%s|%s|%d|%s|", provider, model, dims, purpose)
	if len(opts) > 0 {
		keys := make([]string, 0, len(opts))
		for k := range opts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b, _ := json.Marshal(opts[k])
			_, _ = fmt.Fprintf(h, "%s=%s;", k, b)
		}
	}
	_, _ = fmt.Fprintf(h, "|text=%s|", in.Text)
	for _, att := range in.Attachments {
		_, _ = fmt.Fprintf(h, "|att:%s:%s:%s:%s|", att.Kind, att.MediaType, att.URL, att.Data)
	}
	return "ai:emb:" + hex.EncodeToString(h.Sum(nil))
}

func embeddingBatchCacheKey(provider, model string, dims int, purpose EmbeddingPurpose, opts map[string]any, inputs []EmbeddingInput) string {
	h := sha256.New()
	for _, in := range inputs {
		_, _ = h.Write([]byte(embeddingCacheKey(provider, model, dims, purpose, opts, in)))
		_, _ = h.Write([]byte{'\n'})
	}
	return "ai:embbatch:" + hex.EncodeToString(h.Sum(nil))
}

func dedupStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func decodeEmbeddingJSONValue(provider string, raw any) (Embedding, error) {
	switch v := raw.(type) {
	case string:
		data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(v))
		if err != nil {
			return nil, &ProviderError{Provider: provider, Message: fmt.Sprintf("invalid base64 embedding: %v", err)}
		}
		if len(data)%4 != 0 {
			return nil, &ProviderError{Provider: provider, Message: "base64 embedding byte length isn't a multiple of 4"}
		}
		vec := make(Embedding, len(data)/4)
		for i := range vec {
			vec[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[i*4:]))
		}
		return vec, nil
	case []any:
		vec := make(Embedding, len(v))
		for i, item := range v {
			f, ok := item.(float64)
			if !ok {
				return nil, &ProviderError{Provider: provider, Message: "embedding array contains non-number"}
			}
			vec[i] = float32(f)
		}
		return vec, nil
	default:
		return nil, &ProviderError{Provider: provider, Message: "unexpected embedding value type"}
	}
}

func mergeProviderOptions(all map[string]map[string]any, provider string) map[string]any {
	if all == nil {
		return nil
	}
	out := map[string]any{}
	if specific, ok := all[provider]; ok {
		maps.Copy(out, specific)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
