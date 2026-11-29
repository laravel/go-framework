// Package meilisearch provides the meilisearch [search.Engine], which keeps
// each searchable model's documents in a Meilisearch index.
//
// SEARCH_ENGINE=meilisearch selects it, and it reads MEILISEARCH_HOST and
// MEILISEARCH_KEY:
//
//	SEARCH_ENGINE=meilisearch
//	MEILISEARCH_HOST=http://127.0.0.1:7700
//	MEILISEARCH_KEY=masterKey
//
// Run search:index after deploying, which creates each index and sets its
// searchable, filterable, and sortable attributes from the model's search
// tags. Meilisearch rejects a filter or a sort on an attribute it wasn't told
// about. The engine sends its requests through package httpclient, so
// httpclienttest records them in tests.
//
// A model's embedding field becomes a userProvided embedder named after the
// field's column, which search:index adds to the index, and documents hold
// the field's vector under _vectors. A semantic search sends the terms'
// embedding with a semanticRatio of 1 and a ranking score threshold for its
// least similarity, in a multi-search for the first 1,000 matches, and ranks
// them by their ranking scores with search.Ranked, which puts ties newest key
// first. A hybrid search sends a text query and that semantic query in one
// multi-search, and fuses their rankings as the database engine does, with
// search.Fuse.
//
// The search:index command reads each index's settings and sends only the
// settings that differ, so running it again queues no task. Options merge
// into each search, replacing Laravel's parameters of the same name, except
// filter, which joins Laravel's filter with AND. A semantic search's raw answer is one search answer, as a
// text search's is, and a hybrid search's is the multi-search answer, whose
// results hold the text search's answer and then the semantic search's.
// Meilisearch adds documents to an index in the background, so a search may
// not find a write for a moment.
//
// For a model without an embedding field, Meilisearch embeds the documents
// and the terms itself. With MEILISEARCH_EMBEDDING_SOURCE set to huggingFace
// or openAi, search:index sets up an embedder named laravel, whose
// documentTemplate joins the model's text fields with blank lines. It
// compares every setting but the API key, which Meilisearch masks, and
// sends the embedder only when one differs. MEILISEARCH_EMBEDDER instead
// names an embedder that the application set up in the index's settings.
package meilisearch

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/httpclient"
	"go.laravel.com/search"
)

// fused is how many text matches and semantic matches a hybrid search
// fuses.
const fused = 1000

// Engine is the meilisearch [search.Engine].
type Engine struct {
	settings config.Meilisearch
}

// New returns the meilisearch engine for settings.
func New(settings config.Meilisearch) *Engine {
	return &Engine{settings: settings}
}

// client returns a client of the Meilisearch API.
func (e *Engine) client() *httpclient.Client {
	c := httpclient.BaseURL(strings.TrimRight(cmp.Or(e.settings.Host, "http://localhost:7700"), "/")).AcceptJSON()
	if e.settings.Key != "" {
		c = c.Token(e.settings.Key)
	}

	return c
}

// path returns the API path of the index called name, followed by rest.
func path(name, rest string) string {
	return "/indexes/" + url.PathEscape(name) + rest
}

// Upsert adds documents to the index, replacing the documents with their
// keys. Meilisearch creates a missing index.
func (e *Engine) Upsert(ctx context.Context, index *search.Index, documents []search.Document) error {
	embedding, embeds := index.Embedding()
	body := make([]map[string]any, len(documents))
	for i, d := range documents {
		body[i] = d.Values
		if embeds {
			body[i] = maps.Clone(d.Values)
			delete(body[i], embedding.Column)
			body[i]["_vectors"] = map[string]any{embedding.Column: d.Values[embedding.Column]}
		}
	}
	route := path(index.Name, "/documents?primaryKey="+url.QueryEscape(index.Key.Column))
	res, err := e.client().JSON(body).Post(ctx, route)

	return answered(res, err, "POST", route)
}

// Delete removes the documents with keys from the index.
func (e *Engine) Delete(ctx context.Context, index *search.Index, keys []any) error {
	route := path(index.Name, "/documents/delete-batch")
	res, err := e.client().JSON(keys).Post(ctx, route)

	return answered(res, err, "POST", route)
}

// Search returns the keys of the documents that match request, best match
// first, or in request's order.
func (e *Engine) Search(ctx context.Context, index *search.Index, request search.Request) (search.Hits, error) {
	body := map[string]any{"q": request.Terms}
	if filter, err := filters(index, request.Filters); err != nil {
		return search.Hits{}, err
	} else if filter != "" {
		body["filter"] = filter
	}
	if len(request.Orders) > 0 {
		sort := make([]string, len(request.Orders))
		for i, o := range request.Orders {
			sort[i] = o.Column + ":" + direction(o.Desc)
		}
		// Meilisearch breaks ties oldest key first, and Laravel newest...
		if !slices.ContainsFunc(request.Orders, func(o search.Order) bool { return o.Column == index.Key.Column }) {
			sort = append(sort, index.Key.Column+":desc")
		}
		body["sort"] = sort
	}
	if request.Mode != search.TextSearch {
		return e.byMeaning(ctx, index, request, body)
	}
	// Pages count every match, which offset and limit only estimate...
	if request.Offset%request.Limit == 0 {
		body["page"], body["hitsPerPage"] = request.Offset/request.Limit+1, request.Limit
	} else {
		body["offset"], body["limit"] = request.Offset, request.Limit
	}
	if err := withOptions(body, request.Options); err != nil {
		return search.Hits{}, err
	}

	route := path(index.Name, "/search")
	res, err := e.client().JSON(body).Post(ctx, route)
	if err == nil && res.Status == 404 && code(res) == "index_not_found" {
		return search.Hits{Keys: []string{}, Raw: map[string]any{}}, nil
	}
	if err := answered(res, err, "POST", route); err != nil {
		return search.Hits{}, err
	}

	var found struct {
		Hits               []map[string]jsontext.Value `json:"hits"`
		TotalHits          *int                        `json:"totalHits"`
		EstimatedTotalHits int                         `json:"estimatedTotalHits"`
	}
	raw := map[string]any{}
	if err := json.Unmarshal(res.Body, &found); err != nil {
		return search.Hits{}, fmt.Errorf("search: Meilisearch's answer to `POST %s` isn't a search result: %w", route, err)
	}
	if err := json.Unmarshal(res.Body, &raw); err != nil {
		return search.Hits{}, err
	}
	// Meilisearch counts every match, but pages through at most
	// maxTotalHits, so the last page has hits...
	hits := search.Hits{Keys: make([]string, 0, len(found.Hits)), Total: min(found.EstimatedTotalHits, maxTotalHits), Raw: raw}
	if found.TotalHits != nil {
		hits.Total = min(*found.TotalHits, maxTotalHits)
	}
	for _, hit := range found.Hits {
		hits.Keys = append(hits.Keys, keyText(hit[index.Key.Column]))
	}

	return hits, nil
}

// withOptions merges options into body, the application's values replacing
// Laravel's, except that the application's filter, a string or an array of
// conditions, joins Laravel's with AND, so it can't widen the search.
func withOptions(body, options map[string]any) error {
	laravel, filtered := body["filter"].(string)
	maps.Copy(body, options)
	app, ok := options["filter"]
	if !ok || !filtered {
		return nil
	}
	switch app := app.(type) {
	case string:
		body["filter"] = "(" + laravel + ") AND (" + app + ")"
	case []string:
		body["filter"] = append([]any{laravel}, anys(app)...)
	case []any:
		body["filter"] = append([]any{laravel}, app...)
	default:
		return fmt.Errorf("search: Options sets `filter` to %T, but Meilisearch's filter is a string or an array of conditions, such as \"team_id = 1\"", app)
	}

	return nil
}

func anys[T any](list []T) []any {
	all := make([]any, len(list))
	for i, v := range list {
		all[i] = v
	}

	return all
}

// byMeaning runs a semantic or hybrid search as one multi-search: a query
// of the first 1,000 semantic matches at least the least similarity
// similar, with their ranking scores, and for a hybrid search a query of the
// first 1,000 text matches before it. It sorts the semantic matches with
// search.Ranked, since Meilisearch breaks their ties oldest key first, and
// pages them, or fuses and pages both rankings with search.Fuse. The text
// query is a plain search of the terms, which ranks as one with a
// semanticRatio of 0 does, without embedding them.
func (e *Engine) byMeaning(ctx context.Context, index *search.Index, request search.Request, body map[string]any) (search.Hits, error) {
	body["indexUid"], body["limit"] = index.Name, fused
	semantic := maps.Clone(body)
	if err := e.semantic(index, request, semantic); err != nil {
		return search.Hits{}, err
	}
	queries := []any{semantic}
	if request.Mode == search.HybridSearch {
		queries = []any{body, semantic}
	}
	for _, query := range queries {
		if err := withOptions(query.(map[string]any), request.Options); err != nil {
			return search.Hits{}, err
		}
	}

	res, err := e.client().JSON(map[string]any{"queries": queries}).Post(ctx, "/multi-search")
	if err == nil && res.Status == 404 && code(res) == "index_not_found" {
		return search.Hits{Keys: []string{}, Raw: map[string]any{}}, nil
	}
	if err := answered(res, err, "POST", "/multi-search"); err != nil {
		return search.Hits{}, err
	}
	var found struct {
		Results []struct {
			Hits []map[string]jsontext.Value `json:"hits"`
		} `json:"results"`
	}
	var raw struct {
		Results []map[string]any `json:"results"`
	}
	if err := cmp.Or(json.Unmarshal(res.Body, &found), json.Unmarshal(res.Body, &raw)); err != nil || len(found.Results) != len(queries) {
		return search.Hits{}, fmt.Errorf("search: Meilisearch's answer to a multi-search of index %s isn't %d search results: %v", index.Name, len(queries), err)
	}
	var scored []search.Scored
	for _, hit := range found.Results[len(queries)-1].Hits {
		var score float64
		if err := json.Unmarshal(hit["_rankingScore"], &score); err != nil {
			return search.Hits{}, fmt.Errorf("search: Meilisearch's semantic match in index %s has no ranking score: %w", index.Name, err)
		}
		scored = append(scored, search.Scored{Key: keyText(hit[index.Key.Column]), Score: score})
	}
	ranked := search.Ranked(index, scored)
	hits := search.Page(request, ranked)
	if request.Mode == search.HybridSearch {
		var text []string
		for _, hit := range found.Results[0].Hits {
			text = append(text, keyText(hit[index.Key.Column]))
		}
		hits = search.Fuse(index, request, text, ranked)
	}
	// A semantic search's raw answer is its one search's answer, as a text
	// search's is, and a hybrid search's holds the text and the semantic
	// search's answers, whose facets count different matches...
	hits.Raw = raw.Results[0]
	if request.Mode == search.HybridSearch {
		hits.Raw = map[string]any{"results": []any{raw.Results[0], raw.Results[1]}}
	}

	return hits, nil
}

// semantic adds the parameters of a semantic search to body: the embedder,
// the terms' embedding when the application embeds, the least similarity,
// and the matches' ranking scores.
func (e *Engine) semantic(index *search.Index, request search.Request, body map[string]any) error {
	var embedder string
	switch configured := e.settings.Embedder.(type) {
	case config.HuggingFaceEmbedder, config.OpenAIEmbedder:
		embedder = laravelEmbedder
	case config.NamedEmbedder:
		embedder = configured.Name
	}
	if f, ok := index.Embedding(); ok {
		embedder = f.Column
		body["vector"] = request.Vector
	} else if embedder == "" {
		return fmt.Errorf("search: a semantic or hybrid search of index %s needs embeddings; tag a db.Vector field of %s search:\"embedding,dimensions=N\" and set laravel.Options.SearchEmbedder, or set MEILISEARCH_EMBEDDING_SOURCE to huggingFace or openAi so search:index sets up an embedder, or MEILISEARCH_EMBEDDER to an embedder in the index's settings", index.Name, index.Model)
	}
	// A semantic search's ranking score is (1 + cosine similarity) / 2...
	body["rankingScoreThreshold"] = (1 + request.MinSimilarity) / 2
	body["hybrid"] = map[string]any{"embedder": embedder, "semanticRatio": 1}
	body["showRankingScore"] = true

	return nil
}

// Flush removes every document from the index, and reports whether the
// index existed.
func (e *Engine) Flush(ctx context.Context, index *search.Index) (bool, error) {
	// Meilisearch deletes documents in a task, which a missing index fails
	// later, so the index's existence comes first...
	route := path(index.Name, "")
	res, err := e.client().Get(ctx, route)
	if err == nil && res.Status == 404 {
		return false, nil
	}
	if err := answered(res, err, "GET", route); err != nil {
		return false, err
	}
	route = path(index.Name, "/documents")
	res, err = e.client().Delete(ctx, route)

	return true, answered(res, err, "DELETE", route)
}

// SyncIndex creates the index when it's missing, with the model's key as
// its primary key, and sets its searchable attributes, heaviest first, and
// its filterable and sortable attributes, each with the key. It moves sort
// to the front of the index's ranking rules, so an order replaces relevance
// rather than breaking its ties. It reads the index's settings first, and
// sends only those that differ, so a second run queues no task. It waits for
// the tasks it queues to finish, so a search after it uses the new settings.
func (e *Engine) SyncIndex(ctx context.Context, index *search.Index) (search.Synced, error) {
	method, route := "GET", path(index.Name, "")
	res, err := e.client().Get(ctx, route)
	if err == nil && res.Status == 404 {
		method, route = "POST", "/indexes"
		res, err = e.client().JSON(map[string]any{"uid": index.Name, "primaryKey": index.Key.Column}).Post(ctx, route)
	}
	if err := answered(res, err, method, route); err != nil {
		return search.IndexUpToDate, err
	}
	synced := search.IndexUpToDate
	if method == "POST" {
		synced = search.IndexCreated
		// The index exists once Meilisearch runs the task that creates it,
		// and its settings come from it...
		if err := e.await(ctx, index, res.Body, "create"); err != nil {
			return synced, err
		}
	} else {
		var existing struct {
			PrimaryKey *string `json:"primaryKey"`
		}
		if err := json.Unmarshal(res.Body, &existing); err != nil {
			return synced, fmt.Errorf("search: Meilisearch's answer to `GET %s` isn't an index: %w", route, err)
		}
		if existing.PrimaryKey != nil && *existing.PrimaryKey != index.Key.Column {
			return synced, search.RebuildError("Meilisearch", index, fmt.Sprintf("the primary key from `%s` to `%s`", *existing.PrimaryKey, index.Key.Column))
		}
	}

	route = path(index.Name, "/settings")
	res, err = e.client().Get(ctx, route)
	if err := answered(res, err, "GET", route); err != nil {
		return synced, err
	}
	var current struct {
		SearchableAttributes []string                  `json:"searchableAttributes"`
		FilterableAttributes []string                  `json:"filterableAttributes"`
		SortableAttributes   []string                  `json:"sortableAttributes"`
		RankingRules         []string                  `json:"rankingRules"`
		Embedders            map[string]map[string]any `json:"embedders"`
		Pagination           struct {
			MaxTotalHits int `json:"maxTotalHits"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal(res.Body, &current); err != nil {
		return synced, fmt.Errorf("search: Meilisearch's answer to `GET %s` isn't an index's settings: %w", route, err)
	}

	want := settings(index, e.settings.Embedder)
	changes := map[string]any{}
	if !slices.Equal(current.SearchableAttributes, want["searchableAttributes"].([]string)) {
		changes["searchableAttributes"] = want["searchableAttributes"]
	}
	for _, name := range []string{"filterableAttributes", "sortableAttributes"} {
		have := map[string][]string{"filterableAttributes": current.FilterableAttributes, "sortableAttributes": current.SortableAttributes}[name]
		if !sameSet(have, want[name].([]string)) {
			changes[name] = want[name]
		}
	}
	// Meilisearch ranks by relevance before it sorts, and an order replaces
	// relevance, so sort goes first among the index's ranking rules...
	if rules := append([]string{"sort"}, slices.DeleteFunc(slices.Clone(current.RankingRules), func(rule string) bool { return rule == "sort" })...); !slices.Equal(rules, current.RankingRules) {
		changes["rankingRules"] = rules
	}
	if current.Pagination.MaxTotalHits != maxTotalHits {
		changes["pagination"] = want["pagination"]
	}
	embedders, _ := want["embedders"].(map[string]any)
	changed := map[string]any{}
	if _, ok := current.Embedders[laravelEmbedder]; ok && embedders[laravelEmbedder] == nil {
		// MEILISEARCH_EMBEDDING_SOURCE is no longer set, so the embedder
		// search:index set up goes...
		changed[laravelEmbedder] = nil
	}
	for name, embedder := range embedders {
		for field, value := range embedder.(map[string]any) {
			// Meilisearch masks the API key it answers with...
			if field == "apiKey" {
				continue
			}
			if have, ok := current.Embedders[name][field]; !ok || fmt.Sprint(have) != fmt.Sprint(value) {
				changed[name] = embedder
			}
		}
	}
	if len(changed) > 0 {
		changes["embedders"] = changed
	}
	if len(changes) == 0 {
		return synced, nil
	}
	res, err = e.client().JSON(changes).Patch(ctx, route)
	if err := answered(res, err, "PATCH", route); err != nil {
		return synced, err
	}
	if synced == search.IndexUpToDate {
		synced = search.IndexUpdated
	}

	return synced, e.await(ctx, index, res.Body, "update the settings of")
}

// sameSet reports whether a and b hold the same names, in any order.
func sameSet(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// await waits for the task whose taskUid answer holds, which does what to
// the index, such as "create", to finish. Another process creating the
// index first counts as created.
func (e *Engine) await(ctx context.Context, index *search.Index, answer []byte, what string) error {
	var enqueued struct {
		TaskUID int `json:"taskUid"`
	}
	if err := json.Unmarshal(answer, &enqueued); err != nil {
		return fmt.Errorf("search: Meilisearch's answer to the request to %s index %s isn't a task: %w", what, index.Name, err)
	}
	route := "/tasks/" + strconv.Itoa(enqueued.TaskUID)
	for {
		res, err := e.client().Get(ctx, route)
		if err := answered(res, err, "GET", route); err != nil {
			return err
		}
		var task struct {
			Status string `json:"status"`
			Error  *struct {
				Message string `json:"message"`
				Code    string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(res.Body, &task); err != nil {
			return fmt.Errorf("search: Meilisearch's answer to `GET %s` isn't a task: %w", route, err)
		}
		switch task.Status {
		case "succeeded":
			return nil
		case "failed", "canceled":
			if task.Error != nil && task.Error.Code == "index_already_exists" {
				return nil
			}
			message := task.Status
			if task.Error != nil {
				message = task.Error.Message
			}
			return fmt.Errorf("search: Meilisearch didn't %s index %s: %s", what, index.Name, message)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// settings returns the attributes that SyncIndex sets: the
// searchableAttributes, the text fields with the heaviest first; the
// filterableAttributes, the key and the fields tagged filter; the
// sortableAttributes, the key and the fields tagged sort; and for an index
// with an embedding field, a userProvided embedder named after its column,
// or else the embedder that search:index sets up from embedder.
func settings(index *search.Index, embedder config.MeilisearchEmbedder) map[string]any {
	text := slices.Clone(index.Text())
	slices.SortStableFunc(text, func(a, b search.Field) int { return b.Weight - a.Weight })
	searchable := make([]string, len(text))
	for i, f := range text {
		searchable[i] = f.Column
	}
	filterable, sortable := []string{index.Key.Column}, []string{index.Key.Column}
	for _, f := range index.Fields {
		if f.Filter && f.Column != index.Key.Column {
			filterable = append(filterable, f.Column)
		}
		if f.Sort && f.Column != index.Key.Column {
			sortable = append(sortable, f.Column)
		}
	}

	all := map[string]any{"searchableAttributes": searchable, "filterableAttributes": filterable, "sortableAttributes": sortable, "pagination": map[string]any{"maxTotalHits": maxTotalHits}}
	if f, ok := index.Embedding(); ok {
		all["embedders"] = map[string]any{f.Column: map[string]any{"source": "userProvided", "dimensions": f.Dimensions}}
	} else if native := nativeEmbedder(index, embedder); native != nil {
		all["embedders"] = map[string]any{laravelEmbedder: native}
	}

	return all
}

// maxTotalHits is how many matches a search of an index may page through,
// which search:index sets, as Turbopuffer allows, in place of Meilisearch's
// 1,000.
const maxTotalHits = 10000

// laravelEmbedder names the embedder that search:index sets up from a
// [config.HuggingFaceEmbedder] or a [config.OpenAIEmbedder].
const laravelEmbedder = "laravel"

// nativeEmbedder returns the settings of the embedder that search:index sets
// up for index from embedder, or nil when the application sets up its own,
// or has none. Its documentTemplate holds the index's text fields, in
// order, joined with blank lines.
func nativeEmbedder(index *search.Index, embedder config.MeilisearchEmbedder) map[string]any {
	var settings map[string]any
	switch embedder := embedder.(type) {
	case config.HuggingFaceEmbedder:
		settings = map[string]any{"source": "huggingFace", "model": embedder.Model}
	case config.OpenAIEmbedder:
		settings = map[string]any{"source": "openAi", "model": embedder.Model, "apiKey": embedder.APIKey}
	default:
		return nil
	}
	var fields []string
	for _, f := range index.Text() {
		fields = append(fields, "{{doc."+f.Column+"}}")
	}
	settings["documentTemplate"] = strings.Join(fields, "\n\n")

	return settings
}

// DeleteIndex deletes the index called name.
func (e *Engine) DeleteIndex(ctx context.Context, name string) (bool, error) {
	route := path(name, "")
	// Meilisearch deletes an index in a task, which a missing index fails
	// later, so the index's existence comes first...
	res, err := e.client().Get(ctx, route)
	if err == nil && res.Status == 404 {
		return false, nil
	}
	if err := answered(res, err, "GET", route); err != nil {
		return false, err
	}
	res, err = e.client().Delete(ctx, route)
	if err == nil && res.Status == 404 {
		return false, nil
	}

	return true, answered(res, err, "DELETE", route)
}

// filters returns the Meilisearch filter expression that keeps the
// documents passing every filter, or "" without any.
func filters(index *search.Index, filters []search.Filter) (string, error) {
	if len(filters) == 0 {
		return "", nil
	}
	if len(filters) == 1 {
		return filter(index, filters[0])
	}
	expression, err := group(index, filters, " AND ")

	// The group's parentheses aren't needed at the top...
	return strings.TrimSuffix(strings.TrimPrefix(expression, "("), ")"), err
}

// filter returns the Meilisearch filter expression of f. Meilisearch's !=
// and NOT IN keep the documents whose field is null, so on an optional field
// they also need the field to be set, as SQL's do.
func filter(index *search.Index, f search.Filter) (string, error) {
	notNull := func(column, condition string) string {
		if field, _ := index.Field(column); field.Optional {
			return "(" + condition + " AND " + column + " IS NOT NULL)"
		}
		return condition
	}
	switch f := f.(type) {
	case search.Comparison:
		condition := f.Column + f.Op.String() + literal(f.Value)
		if f.Op == search.NotEqual {
			condition = notNull(f.Column, condition)
		}
		return condition, nil
	case search.List:
		list := make([]string, len(f.Values))
		for i, v := range f.Values {
			list[i] = literal(v)
		}
		if !f.Not {
			return fmt.Sprintf("%s IN [%s]", f.Column, strings.Join(list, ", ")), nil
		}
		return notNull(f.Column, fmt.Sprintf("%s NOT IN [%s]", f.Column, strings.Join(list, ", "))), nil
	case search.Null:
		return f.Column + map[bool]string{false: " IS NULL", true: " IS NOT NULL"}[f.Not], nil
	case search.All:
		return group(index, f, " AND ")
	case search.Any:
		return group(index, f, " OR ")
	}

	return "", fmt.Errorf("search: Meilisearch can't run the filter %v", f)
}

// group returns the Meilisearch filter expression of filters, joined by join,
// in parentheses.
func group(index *search.Index, filters []search.Filter, join string) (string, error) {
	conditions := make([]string, len(filters))
	for i, f := range filters {
		condition, err := filter(index, f)
		if err != nil {
			return "", err
		}
		conditions[i] = condition
	}

	return "(" + strings.Join(conditions, join) + ")", nil
}

// literal returns v, as documents hold it, as a Meilisearch filter value:
// a quoted string with its quotes and backslashes escaped, or a number or a
// boolean as itself.
func literal(v any) string {
	switch v := v.(type) {
	case string:
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`
	case bool:
		return strconv.FormatBool(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}

	return fmt.Sprint(v)
}

func direction(desc bool) string {
	if desc {
		return "desc"
	}

	return "asc"
}

// keyText returns a document's key, as Meilisearch's answer holds it, as
// text: a string without its quotes, or a number as written.
func keyText(raw jsontext.Value) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}

	return string(raw)
}

// code returns the code of a Meilisearch error, such as index_not_found.
func code(res *httpclient.Response) string {
	var failure struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(res.Body, &failure)

	return failure.Code
}

// answered returns the error of the request to route, or of Meilisearch's
// answer when it isn't a success.
func answered(res *httpclient.Response, err error, method, route string) error {
	if err != nil {
		return fmt.Errorf("search: couldn't reach Meilisearch for `%s %s`: %w", method, route, err)
	}
	if res.Successful() {
		return nil
	}
	var failure struct {
		Message string `json:"message"`
	}
	message := strings.TrimSpace(res.Text())
	if json.Unmarshal(res.Body, &failure) == nil && failure.Message != "" {
		message = failure.Message
	}

	return fmt.Errorf("search: Meilisearch answered `%s %s` with HTTP %d: %s", method, route, res.Status, message)
}
