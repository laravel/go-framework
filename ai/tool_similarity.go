package ai

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"strings"

	"go.laravel.com/db"
)

// SimilaritySearchTool is a built-in agent [Tool] that embeds the model's
// search query and runs a vector similarity query against a database table,
// stripping the vector column from returned records.
type SimilaritySearchTool[T any] struct {
	table         string
	column        string
	name          string
	description   string
	minSimilarity float64
	limit         int
	scopeQuery    func(*db.Query) *db.Query
	provider      ProviderTarget
	model         string
	dimensions    int
}

// SimilaritySearch builds a [Tool] that searches table by cosine similarity on
// its vector column.
func SimilaritySearch[T any](table, column string) *SimilaritySearchTool[T] {
	return &SimilaritySearchTool[T]{
		table:         table,
		column:        column,
		name:          "similarity_search",
		description:   fmt.Sprintf("Search %s by semantic similarity.", table),
		minSimilarity: 0.6,
		limit:         10,
	}
}

// Name overrides the tool name exposed to the model (default "similarity_search").
func (s *SimilaritySearchTool[T]) Name(name string) *SimilaritySearchTool[T] {
	cp := *s
	cp.name = name
	return &cp
}

// Description overrides the tool description shown to the model.
func (s *SimilaritySearchTool[T]) Description(desc string) *SimilaritySearchTool[T] {
	cp := *s
	cp.description = desc
	return &cp
}

// MinSimilarity sets the minimum cosine similarity threshold in [0, 1] (default 0.6).
func (s *SimilaritySearchTool[T]) MinSimilarity(minSim float64) *SimilaritySearchTool[T] {
	cp := *s
	cp.minSimilarity = minSim
	return &cp
}

// Limit sets the maximum number of matching rows returned (default 10).
func (s *SimilaritySearchTool[T]) Limit(n int) *SimilaritySearchTool[T] {
	cp := *s
	if n > 0 {
		cp.limit = n
	}
	return &cp
}

// Query restricts which records the agent may search (for example filtering by
// tenant or published status).
func (s *SimilaritySearchTool[T]) Query(fn func(*db.Query) *db.Query) *SimilaritySearchTool[T] {
	cp := *s
	cp.scopeQuery = fn
	return &cp
}

// Provider overrides the embedding provider used for search queries.
func (s *SimilaritySearchTool[T]) Provider(target ProviderTarget) *SimilaritySearchTool[T] {
	cp := *s
	cp.provider = target
	return &cp
}

// Model overrides the embedding model used for search queries.
func (s *SimilaritySearchTool[T]) Model(model string) *SimilaritySearchTool[T] {
	cp := *s
	cp.model = model
	return &cp
}

// Dimensions overrides the embedding dimensions used for search queries.
func (s *SimilaritySearchTool[T]) Dimensions(n int) *SimilaritySearchTool[T] {
	cp := *s
	cp.dimensions = n
	return &cp
}

type similaritySearchInput struct {
	Query string `json:"query" description:"The natural-language search query to match against stored records."`
}

// Spec returns the wire-level [ToolSpec] sent to providers.
func (s *SimilaritySearchTool[T]) Spec() ToolSpec {
	return s.toolDef().spec
}

func (s *SimilaritySearchTool[T]) toolDef() toolDefinition {
	return s.Tool().toolDef()
}

// Tool materializes the configured similarity search as an agent [Tool].
// Since *SimilaritySearchTool already satisfies [Tool], calling Tool is optional.
func (s *SimilaritySearchTool[T]) Tool() Tool {
	cfg := *s
	return Function(cfg.name, cfg.description, func(ctx context.Context, in similaritySearchInput) (any, error) {
		if strings.TrimSpace(in.Query) == "" {
			return []any{}, nil
		}
		req := Embed(in.Query).ForQuery().Cache()
		if !cfg.provider.IsZero() {
			req = req.Provider(cfg.provider)
		}
		if cfg.model != "" {
			req = req.Model(cfg.model)
		}
		if cfg.dimensions > 0 {
			req = req.Dimensions(cfg.dimensions)
		}
		emb, err := req.Run(ctx)
		if err != nil {
			return nil, err
		}

		q := db.Table(cfg.table)
		if cfg.scopeQuery != nil {
			q = cfg.scopeQuery(q)
		}
		rows, err := q.WhereVectorSimilarTo(cfg.column, emb.Embedding, cfg.minSimilarity).
			Limit(cfg.limit).
			Get[T](ctx)
		if err != nil {
			return nil, err
		}
		return stripVectorColumn(rows, cfg.column), nil
	})
}

// SimilaritySearchUsing builds a custom search [Tool] backed by an application
// closure that receives the model's query string.
func SimilaritySearchUsing[R any](name, description string, fn func(ctx context.Context, query string) (R, error)) DynamicTool {
	return DynamicTool{
		def: Function(name, description, func(ctx context.Context, in similaritySearchInput) (R, error) {
			return fn(ctx, in.Query)
		}).toolDef(),
	}
}

// SimilarTo embeds text as a cached search query (via [Embed] with [ForQuery]
// and [Cache]) and applies [db.Query.WhereVectorSimilarTo] to q.
func SimilarTo(ctx context.Context, q *db.Query, column, text string, minSimilarity float64) (*db.Query, error) {
	res, err := Embed(text).ForQuery().Cache().Run(ctx)
	if err != nil {
		return nil, err
	}
	return q.WhereVectorSimilarTo(column, res.Embedding, minSimilarity), nil
}

// OrderBySimilarity embeds text as a cached search query and applies
// [db.Query.OrderByVectorDistance] to q.
func OrderBySimilarity(ctx context.Context, q *db.Query, column, text string) (*db.Query, error) {
	res, err := Embed(text).ForQuery().Cache().Run(ctx)
	if err != nil {
		return nil, err
	}
	return q.OrderByVectorDistance(column, res.Embedding), nil
}

// stripVectorColumn removes the raw float vector field from JSON-serialized
// rows so hundreds of floats aren't wasted in the LLM's context window.
func stripVectorColumn[T any](rows []T, column string) any {
	raw, err := json.Marshal(rows)
	if err != nil {
		return rows
	}
	var list []map[string]any
	if err := json.Unmarshal(raw, &list); err != nil {
		return rows
	}
	lowerCol := strings.ToLower(column)
	for _, row := range list {
		for k := range row {
			if strings.EqualFold(k, column) || strings.ToLower(k) == lowerCol {
				delete(row, k)
			}
		}
	}
	return list
}
