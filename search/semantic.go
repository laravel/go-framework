package search

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/pagination"
)

// Embedder turns text into embeddings, the vectors that semantic and hybrid
// searches compare. Set laravel.Options.SearchEmbedder to one that calls your
// embedding provider:
//
//	type Embedder struct{ Client *openai.Client }
//
//	func (e Embedder) Embed(ctx context.Context, texts []string) ([]db.Vector, error) {
//		// Ask the provider for one embedding of each text...
//	}
//
// Laravel embeds a searchable model's text when it syncs the model, and a
// search's terms when the search runs. An Embedder is safe for concurrent use.
type Embedder interface {
	// Embed returns one embedding for each of texts, in order, each with
	// the dimensions of the model's embedding field. Laravel passes at most
	// 100 texts at a time.
	Embed(ctx context.Context, texts []string) ([]db.Vector, error)
}

const (
	// embedBatch is how many texts Laravel embeds at once.
	embedBatch = 100
	// defaultMinSimilarity is a semantic search's least similarity without
	// MinSimilarity.
	defaultMinSimilarity = 0.6
	// fusedHits is how many of the text matches and of the semantic
	// matches a hybrid search fuses, and so how many matches it has at most.
	fusedHits = 1000
	// rankConstant damps reciprocal rank fusion, so the first few ranks
	// don't outweigh the rest.
	rankConstant = 60
)

// Semantic makes the search rank the models by meaning, through their
// embedding field's similarity to the terms' embedding, most similar first,
// and returns a new Builder. A semantic search doesn't match the text fields,
// so "pasta recipes" finds a post titled "How I make carbonara":
//
//	posts, err := search.Query[models.Post](q).Semantic().MinSimilarity(0.7).Limit(10).Get(r)
//
// The model needs a db.Vector field tagged search:"embedding,dimensions=N",
// and the application an [Embedder] in laravel.Options.SearchEmbedder. The
// matches are the models whose similarity is at least [Builder.MinSimilarity],
// 0.6 by default. The search's terminals return an error when it also has an
// order, because similarity is the order.
func (b *Builder[T]) Semantic() *Builder[T] {
	c := *b
	c.mode = SemanticSearch

	return &c
}

// Hybrid makes the search rank the models by both their text and their
// meaning, and returns a new Builder. It fuses the first 1,000 text matches
// and the first 1,000 semantic matches, so the models that both rankings
// place high come first, and each ranking counts as [Builder.Weights] says:
//
//	posts, err := search.Query[models.Post](q).Hybrid().Weights(1, 2).Paginate(r, r.Page(15))
//
// It needs what [Builder.Semantic] needs. A hybrid search has at most 1,000
// matches, and its terminals return an error when it also has an order.
func (b *Builder[T]) Hybrid() *Builder[T] {
	c := *b
	c.mode = HybridSearch

	return &c
}

// MinSimilarity sets the least cosine similarity, from 0 to 1, of a semantic
// search's matches, or of a hybrid search's semantic matches, and returns a
// new Builder. It's 0.6 by default. The search's terminals return an error
// when the search isn't semantic or hybrid.
func (b *Builder[T]) MinSimilarity(similarity float64) *Builder[T] {
	c := *b
	c.minSimilarity = &similarity

	return &c
}

// Weights sets how much a hybrid search's text ranking and semantic ranking
// count, each a positive number, and returns a new Builder. Both count as 1
// by default, so Weights(1, 2) counts the semantic ranking twice as much. The
// search's terminals return an error when the search isn't hybrid.
func (b *Builder[T]) Weights(text, semantic float64) *Builder[T] {
	c := *b
	c.weights = &[2]float64{text, semantic}

	return &c
}

// checkMode returns an error unless the search's mode, orders, similarity,
// and weights agree, and the model and application can run a semantic or
// hybrid search.
func (b *Builder[T]) checkMode(s *Searcher, ix *index, dialect db.Dialect) error {
	name := [...]string{"text", "semantic", "hybrid"}[b.mode]
	var errs []error
	if b.mode == TextSearch {
		if b.minSimilarity != nil {
			errs = append(errs, fmt.Errorf("search: MinSimilarity sets the least similarity of a semantic or hybrid search, but the search of `%s` is a text search; call Semantic or Hybrid, or remove MinSimilarity", ix.Model))
		}
		if b.weights != nil {
			errs = append(errs, fmt.Errorf("search: Weights weighs a hybrid search's text and semantic rankings, but the search of `%s` is a text search; call Hybrid, or remove Weights", ix.Model))
		}
		return errors.Join(errs...)
	}

	if len(b.orders) > 0 {
		errs = append(errs, fmt.Errorf("search: a %s search of `%s` ranks its matches by similarity, so it can't also order them by `%s`; remove OrderBy, Latest, or Oldest, or search with text alone", name, ix.Model, b.orders[0].Column))
	}
	if b.minSimilarity != nil && (*b.minSimilarity < 0 || *b.minSimilarity > 1) {
		errs = append(errs, fmt.Errorf("search: MinSimilarity takes a cosine similarity from 0 to 1, but the search of `%s` passed %v", ix.Model, *b.minSimilarity))
	}
	if b.weights != nil {
		if b.mode != HybridSearch {
			errs = append(errs, fmt.Errorf("search: Weights weighs a hybrid search's text and semantic rankings, but the search of `%s` is a semantic search; call Hybrid in place of Semantic, or remove Weights", ix.Model))
		} else if b.weights[0] <= 0 || b.weights[1] <= 0 {
			errs = append(errs, fmt.Errorf("search: Weights takes positive weights, but the search of `%s` passed %v and %v", ix.Model, b.weights[0], b.weights[1]))
		}
	}
	// An engine that keeps an index may embed a model without an embedding
	// field itself, and says so when it can't...
	if _, ok := ix.Embedding(); !ok && s.engine() == nil {
		errs = append(errs, fmt.Errorf(`search: a %s search of `+"`%s`"+` compares embeddings, but `+"`%[3]s`"+` has no embedding field; add a db.Vector field tagged search:"embedding,dimensions=N", such as Embedding db.Vector `+"`json:\"embedding\" search:\"embedding,dimensions=1536\"`", name, ix.Model, ix.tagged()))
	}
	if _, discards := s.engine().(Discard); s.cfg.Embedder == nil && !discards && (s.engine() == nil || ix.embeds()) {
		errs = append(errs, s.noEmbedder(ix, name+" search"))
	}
	if s.engine() == nil && dialect != db.Postgres && dialect != db.MariaDB {
		database := map[db.Dialect]string{db.SQLite: "SQLite", db.MySQL: "MySQL"}[dialect]
		errs = append(errs, fmt.Errorf("search: the `database` engine runs a %s search of `%s` on PostgreSQL with pgvector and on MariaDB 11.7 or later, but the database is %s; use one of them, or set SEARCH_ENGINE to an engine that keeps an index", name, ix.Model, database))
	}

	return errors.Join(errs...)
}

// noEmbedder is the error of a search or sync of ix that needs embeddings,
// as what describes, when the application has no embedder.
func (s *Searcher) noEmbedder(ix *index, what string) error {
	return fmt.Errorf("search: a %s of `%s` needs embeddings, and the application has no embedder; set laravel.Options.SearchEmbedder to a search.Embedder that calls your embedding provider", what, ix.Model)
}

// similarity returns the search's least similarity.
func (b *Builder[T]) similarity() float64 {
	if b.minSimilarity == nil {
		return defaultMinSimilarity
	}

	return *b.minSimilarity
}

// weighed returns the hybrid search's text and semantic weights.
func (b *Builder[T]) weighed() (float64, float64) {
	if b.weights == nil {
		return 1, 1
	}

	return b.weights[0], b.weights[1]
}

// vector returns the embedding of the search's terms, or nil for a text
// search, for a model without an embedding field, whose engine embeds the
// terms itself, and on the discard engine, which finds nothing.
func (b *Builder[T]) vector(ctx context.Context, s *Searcher, ix *index) (db.Vector, error) {
	if _, discards := s.engine().(Discard); b.mode == TextSearch || !ix.embeds() || discards {
		return nil, nil
	}
	vectors, err := s.embed(ctx, ix, []string{b.terms})
	if err != nil {
		return nil, err
	}

	return vectors[0], nil
}

// embed returns the embeddings of texts from the application's embedder, at
// most embedBatch at a time, and checks that there's one of the dimensions of
// ix's embedding field for each text.
func (s *Searcher) embed(ctx context.Context, ix *index, texts []string) ([]db.Vector, error) {
	if s.cfg.Embedder == nil {
		return nil, s.noEmbedder(ix, "sync")
	}
	f, _ := ix.Embedding()
	all := make([]db.Vector, 0, len(texts))
	for batch := range slices.Chunk(texts, embedBatch) {
		vectors, err := s.cfg.Embedder.Embed(ctx, batch)
		if err != nil {
			return nil, fmt.Errorf("search: embedding %d texts for `%s`: %w", len(batch), ix.Model, err)
		}
		if len(vectors) != len(batch) {
			return nil, fmt.Errorf("search: the embedder returned %d embeddings for %d texts of `%s`; return one embedding for each text, in order", len(vectors), len(batch), ix.Model)
		}
		for _, v := range vectors {
			if len(v) != f.Dimensions {
				return nil, fmt.Errorf("search: the embedder returned an embedding of %d dimensions for `%s`, whose `%s` field is tagged dimensions=%d; tag the dimensions your embedding model returns", len(v), ix.Model, f.Column, f.Dimensions)
			}
		}
		all = append(all, vectors...)
	}

	return all, nil
}

// semantic returns the database engine's semantic search: a model query of
// the rows SearchIndexed keeps whose embedding is at least the search's least
// similarity to vector, with the search's filters, most similar first, and
// then the key, newest first.
func (b *Builder[T]) semantic(ctx context.Context, ix *index, vector db.Vector) *model.Builder[T] {
	f, _ := ix.Embedding()

	return b.filtered(ctx, ix).WhereVectorSimilarTo(f.Column, vector, b.similarity()).OrderByDesc(ix.Key.Column).With(b.with...)
}

// hybrid returns the keys of the database engine's hybrid search, best match
// first: the first fusedHits text matches and the first fusedHits semantic
// matches, fused by their weighted reciprocal ranks, at most fusedHits. The
// row whose key the terms are, which the text search puts first, stays
// first, as a text search has it.
func (b *Builder[T]) hybrid(ctx context.Context, ix *index, vector db.Vector) ([]any, error) {
	text, err := b.keysOf(ctx, ix, b.database(ctx, ix).Limit(fusedHits))
	if err != nil {
		return nil, err
	}
	semantic, err := b.keysOf(ctx, ix, b.semantic(ctx, ix, vector).Limit(fusedHits))
	if err != nil {
		return nil, err
	}
	textWeight, semanticWeight := b.weighed()
	fused := fuse(text, semantic, textWeight, semanticWeight, keyString, compareKeys)
	if key, ok := ix.termsKey(b.terms); ok && len(text) > 0 && keyString(text[0]) == keyString(key) {
		fused = slices.Insert(slices.DeleteFunc(fused, func(k any) bool { return keyString(k) == keyString(key) }), 0, text[0])
	}

	return fused, nil
}

// keysOf returns the keys of the models that q reads, in its order.
func (b *Builder[T]) keysOf(ctx context.Context, ix *index, q *model.Builder[T]) ([]any, error) {
	keys := reflect.New(reflect.SliceOf(ix.Key.goType))
	if err := q.Select(ix.Key.Column).GetInto(ctx, keys.Interface()); err != nil {
		return nil, err
	}
	all := make([]any, keys.Elem().Len())
	for i := range all {
		all[i] = keys.Elem().Index(i).Interface()
	}

	return all, nil
}

// Scored is a document that a semantic search found: its key, as text, and
// its score, the higher the better, such as its cosine similarity to the
// terms.
type Scored struct {
	Key   string
	Score float64
}

// Ranked returns the keys of matches, the highest score first, and the
// matches that tie newest key first, as the database engine orders them.
// An engine that returns a semantic search's matches in its own order of
// ties sorts them with Ranked.
func Ranked(index *Index, matches []Scored) []string {
	sorted := slices.Clone(matches)
	newer := keyOrder(index)
	slices.SortStableFunc(sorted, func(a, b Scored) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), newer(b.Key, a.Key))
	})
	keys := make([]string, len(sorted))
	for i, m := range sorted {
		keys[i] = m.Key
	}

	return keys
}

// Page returns the hits of a search, request, that found keys, best first:
// the page of them that request's Offset and Limit ask for, which is empty
// past the last, with Total counting them all.
func Page(request Request, keys []string) Hits {
	from := min(request.Offset, len(keys))

	return Hits{Keys: slices.Clone(keys[from:min(from+request.Limit, len(keys))]), Total: len(keys), Raw: map[string]any{}}
}

// Fuse returns the hits of a hybrid search, request, of index from the keys
// of its text matches and of its semantic matches, each as text and best
// first, as [Ranked] sorts semantic matches. It fuses the first 1,000 of
// each by weighted reciprocal rank fusion: each ranking gives the key at
// rank r, counting from 1, weight / (60 + r), with request's TextWeight and
// SemanticWeight, and the keys with the highest sums come first, with ties
// newest key first. It keeps at most 1,000, and returns the [Page] of them
// that request asks for.
//
// The database engine, the searchtest fake, and the engines that can't fuse
// rankings themselves share Fuse, so a hybrid search ranks alike on each.
func Fuse(index *Index, request Request, text, semantic []string) Hits {
	fused := fuse(text, semantic, request.TextWeight, request.SemanticWeight, func(key string) string { return key }, keyOrder(index))

	return Page(request, fused)
}

// keyOrder returns the order of index's keys as text, from oldest to
// newest: integer keys by value, and other keys by their text.
func keyOrder(index *Index) func(a, b string) int {
	if index.Key.Kind != Int {
		return strings.Compare
	}

	// Integer keys have no leading zeros, so the longer one is larger...
	return func(a, b string) int { return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b)) }
}

// fuse returns the keys of the text and semantic rankings as [Fuse]
// describes, without paging them. id returns a key's identity, and compare
// orders two keys, the newer last.
func fuse[K any](text, semantic []K, textWeight, semanticWeight float64, id func(K) string, compare func(a, b K) int) []K {
	scores := map[string]float64{}
	var keys []K
	for _, r := range []struct {
		keys   []K
		weight float64
	}{{text, textWeight}, {semantic, semanticWeight}} {
		seen := map[string]bool{}
		for rank, key := range r.keys[:min(len(r.keys), fusedHits)] {
			k := id(key)
			if seen[k] {
				continue
			}
			seen[k] = true
			if _, ok := scores[k]; !ok {
				keys = append(keys, key)
			}
			scores[k] += r.weight / float64(rankConstant+rank+1)
		}
	}
	slices.SortStableFunc(keys, func(a, b K) int {
		return cmp.Or(cmp.Compare(scores[id(b)], scores[id(a)]), compare(b, a))
	})

	return keys[:min(len(keys), fusedHits)]
}

// compareKeys orders two keys of one model: integers by value, and other keys
// by their text.
func compareKeys(a, b any) int {
	switch x := value(a).(type) {
	case int64:
		if y, ok := value(b).(int64); ok {
			return cmp.Compare(x, y)
		}
	case uint64:
		if y, ok := value(b).(uint64); ok {
			return cmp.Compare(x, y)
		}
	}

	return strings.Compare(keyString(a), keyString(b))
}

// hybridPage returns the models of page among a hybrid search's matches,
// keys, and extra models after it. A page past the last match is empty.
func (b *Builder[T]) hybridPage(ctx context.Context, ix *index, keys []any, page pagination.Page, extra int) ([]T, error) {
	from := min(page.Offset(), len(keys))

	return b.load(ctx, ix, keys[from:min(from+max(page.Size, 1)+extra, len(keys))])
}

// embedRows embeds the rows that a sync read and stores each embedding in the
// row's embedding column with a query, which dispatches no model events. It
// sets the embedding in each row's document. With keep, it embeds only the
// rows whose column is NULL, and documents hold the others' stored
// embeddings.
func (s *Searcher) embedRows(ctx context.Context, ix *index, rows reflect.Value, documents []Document, keep bool) error {
	f, _ := ix.Embedding()
	var texts []string
	var embedded []int
	for i := range documents {
		stored := rows.Index(i).FieldByIndex(ix.embeddingPath).Interface().(db.Vector)
		documents[i].Values[f.Column] = value(stored)
		if keep && stored != nil {
			continue
		}
		text := ix.embeddingText(rows.Index(i), documents[i])
		if strings.TrimSpace(text) == "" {
			// There's nothing to embed, so the row has no embedding...
			if stored != nil {
				if err := ix.storeEmbedding(ctx, documents[i].Key, nil); err != nil {
					return err
				}
				documents[i].Values[f.Column] = nil
			}
			continue
		}
		texts = append(texts, text)
		embedded = append(embedded, i)
	}
	if len(texts) == 0 {
		return nil
	}

	vectors, err := s.embed(ctx, ix, texts)
	if err != nil {
		return err
	}
	for j, i := range embedded {
		if err := ix.storeEmbedding(ctx, documents[i].Key, vectors[j]); err != nil {
			return err
		}
		documents[i].Values[f.Column] = vectors[j]
	}

	return nil
}

// embeddingText returns the text to embed for the model m, whose document is
// d: what its SearchEmbeddingInput returns, or else the document's text
// fields, joined with blank lines.
func (ix *index) embeddingText(m reflect.Value, d Document) string {
	if ix.embeddingInput {
		receiver := reflect.New(ix.Model)
		receiver.Elem().Set(m)
		return receiver.MethodByName("SearchEmbeddingInput").Call(nil)[0].String()
	}
	var parts []string
	for _, f := range ix.Text() {
		if text, ok := d.Values[f.Column].(string); ok && strings.TrimSpace(text) != "" {
			parts = append(parts, text)
		}
	}

	return strings.Join(parts, "\n\n")
}

// storeEmbedding writes vector, or NULL when it's nil, to the embedding column
// of the row with key.
func (ix *index) storeEmbedding(ctx context.Context, key any, vector db.Vector) error {
	f, _ := ix.Embedding()
	_, err := db.Table(ix.table).Where(ix.Key.Column, "=", key).Update(ctx, db.Values{f.Column: vector})
	if err != nil {
		return fmt.Errorf("search: storing the embedding of `%s` %v: %w", ix.Model, key, err)
	}

	return nil
}
