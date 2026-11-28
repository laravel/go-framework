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
// least similarity. A hybrid search sends a text query and that semantic
// query in one multi-search, and fuses their rankings as the database engine
// does, with search.Fuse. For a model without an
// embedding field, MEILISEARCH_EMBEDDER names an embedder that you set up in
// the index's settings, such as a Hugging Face or OpenAI embedder, which
// Meilisearch embeds the documents and the terms with.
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
		body["sort"] = sort
	}
	switch request.Mode {
	case search.HybridSearch:
		return e.hybrid(ctx, index, request, body)
	case search.SemanticSearch:
		if err := e.semantic(index, request, body); err != nil {
			return search.Hits{}, err
		}
	}
	// Pages count every match, which offset and limit only estimate...
	if request.Offset%request.Limit == 0 {
		body["page"], body["hitsPerPage"] = request.Offset/request.Limit+1, request.Limit
	} else {
		body["offset"], body["limit"] = request.Offset, request.Limit
	}
	maps.Copy(body, request.Options)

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
	hits := search.Hits{Keys: make([]string, 0, len(found.Hits)), Total: found.EstimatedTotalHits, Raw: raw}
	if found.TotalHits != nil {
		hits.Total = *found.TotalHits
	}
	for _, hit := range found.Hits {
		hits.Keys = append(hits.Keys, keyText(hit[index.Key.Column]))
	}

	return hits, nil
}

// hybrid runs a hybrid search as one multi-search of two queries, of the
// first 1,000 text matches and of the first 1,000 semantic matches at least
// the least similarity similar, and fuses and pages them with search.Fuse.
// The text query is a plain search of the terms, which ranks as one with a
// semanticRatio of 0 does, without embedding them.
func (e *Engine) hybrid(ctx context.Context, index *search.Index, request search.Request, body map[string]any) (search.Hits, error) {
	body["indexUid"], body["limit"] = index.Name, fused
	maps.Copy(body, request.Options)
	semantic := maps.Clone(body)
	if err := e.semantic(index, request, semantic); err != nil {
		return search.Hits{}, err
	}

	res, err := e.client().JSON(map[string]any{"queries": []any{body, semantic}}).Post(ctx, "/multi-search")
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
	if err := json.Unmarshal(res.Body, &found); err != nil || len(found.Results) != 2 {
		return search.Hits{}, fmt.Errorf("search: Meilisearch's answer to a multi-search of index %s isn't two search results: %v", index.Name, err)
	}
	var rankings [2][]string
	for i, result := range found.Results {
		for _, hit := range result.Hits {
			rankings[i] = append(rankings[i], keyText(hit[index.Key.Column]))
		}
	}
	hits := search.Fuse(index, request, rankings[0], rankings[1])
	if err := json.Unmarshal(res.Body, &hits.Raw); err != nil {
		return search.Hits{}, err
	}

	return hits, nil
}

// semantic adds the parameters of a semantic search to body: the embedder,
// the terms' embedding when the application embeds, and the least
// similarity.
func (e *Engine) semantic(index *search.Index, request search.Request, body map[string]any) error {
	embedder := e.settings.Embedder
	if f, ok := index.Embedding(); ok {
		embedder = f.Column
		body["vector"] = request.Vector
	} else if embedder == "" {
		return fmt.Errorf("search: a semantic or hybrid search of index %s needs embeddings; tag a db.Vector field of %s search:\"embedding,dimensions=N\" and set laravel.Options.SearchEmbedder, or set MEILISEARCH_EMBEDDER to an embedder in the index's settings", index.Name, index.Model)
	}
	// A semantic search's ranking score is (1 + cosine similarity) / 2...
	body["rankingScoreThreshold"] = (1 + request.MinSimilarity) / 2
	body["hybrid"] = map[string]any{"embedder": embedder, "semanticRatio": 1}

	return nil
}

// Flush removes every document from the index.
func (e *Engine) Flush(ctx context.Context, index *search.Index) error {
	route := path(index.Name, "/documents")
	res, err := e.client().Delete(ctx, route)

	return answered(res, err, "DELETE", route)
}

// SyncIndex creates the index when it's missing, with the model's key as
// its primary key, and sets its searchable attributes, heaviest first, and
// its filterable and sortable attributes, each with the key. It moves sort
// to the front of the index's ranking rules, so an order replaces relevance
// rather than breaking its ties.
func (e *Engine) SyncIndex(ctx context.Context, index *search.Index) error {
	method, route := "GET", path(index.Name, "")
	res, err := e.client().Get(ctx, route)
	if err == nil && res.Status == 404 {
		method, route = "POST", "/indexes"
		res, err = e.client().JSON(map[string]any{"uid": index.Name, "primaryKey": index.Key.Column}).Post(ctx, route)
	}
	if err := answered(res, err, method, route); err != nil {
		return err
	}
	if method == "POST" {
		// The index exists once Meilisearch runs the task that creates it,
		// and its ranking rules come from it...
		if err := e.await(ctx, index, res.Body); err != nil {
			return err
		}
	}

	// Meilisearch ranks by relevance before it sorts, and an order replaces
	// relevance, so sort goes first among the index's ranking rules...
	route = path(index.Name, "/settings/ranking-rules")
	res, err = e.client().Get(ctx, route)
	if err := answered(res, err, "GET", route); err != nil {
		return err
	}
	var rules []string
	if err := json.Unmarshal(res.Body, &rules); err != nil {
		return fmt.Errorf("search: Meilisearch's answer to `GET %s` isn't a list of ranking rules: %w", route, err)
	}
	settings := settings(index)
	settings["rankingRules"] = append([]string{"sort"}, slices.DeleteFunc(rules, func(rule string) bool { return rule == "sort" })...)

	route = path(index.Name, "/settings")
	res, err = e.client().JSON(settings).Patch(ctx, route)

	return answered(res, err, "PATCH", route)
}

// await waits for the task that created the index, whose taskUid answer
// holds, to finish. Another process creating the index first counts as
// created.
func (e *Engine) await(ctx context.Context, index *search.Index, answer []byte) error {
	var enqueued struct {
		TaskUID int `json:"taskUid"`
	}
	if err := json.Unmarshal(answer, &enqueued); err != nil {
		return fmt.Errorf("search: Meilisearch's answer to the creation of index %s isn't a task: %w", index.Name, err)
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
			return fmt.Errorf("search: Meilisearch didn't create index %s: %s", index.Name, message)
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
// with an embedding field, a userProvided embedder named after its column.
func settings(index *search.Index) map[string]any {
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

	all := map[string]any{"searchableAttributes": searchable, "filterableAttributes": filterable, "sortableAttributes": sortable}
	if f, ok := index.Embedding(); ok {
		all["embedders"] = map[string]any{f.Column: map[string]any{"source": "userProvided", "dimensions": f.Dimensions}}
	}

	return all
}

// DeleteIndex deletes the index called name.
func (e *Engine) DeleteIndex(ctx context.Context, name string) error {
	route := path(name, "")
	res, err := e.client().Delete(ctx, route)
	if err == nil && res.Status == 404 {
		return nil
	}

	return answered(res, err, "DELETE", route)
}

// filters returns the Meilisearch filter expression that keeps the
// documents passing every filter, or "" without any.
func filters(index *search.Index, filters []search.Filter) (string, error) {
	var conditions []string
	for _, f := range filters {
		switch f.Op {
		case search.In, search.NotIn:
			list := make([]string, len(f.Value.([]any)))
			for i, v := range f.Value.([]any) {
				if v == nil {
					return "", fmt.Errorf("search: Meilisearch can't compare `%s` of index %s with nil in a list: use WhereEq(%[1]q, nil)", f.Column, index.Name)
				}
				list[i] = literal(v)
			}
			conditions = append(conditions, fmt.Sprintf("%s %s [%s]", f.Column, map[search.Op]string{search.In: "IN", search.NotIn: "NOT IN"}[f.Op], strings.Join(list, ", ")))
		default:
			if f.Value == nil {
				switch f.Op {
				case search.Eq:
					conditions = append(conditions, f.Column+" IS NULL")
				case search.Ne:
					conditions = append(conditions, f.Column+" IS NOT NULL")
				default:
					return "", fmt.Errorf("search: Meilisearch can't compare `%s` of index %s with nil", f.Column, index.Name)
				}
				continue
			}
			conditions = append(conditions, f.Column+[...]string{"=", "!=", "<", "<=", ">", ">="}[f.Op]+literal(f.Value))
		}
	}

	return strings.Join(conditions, " AND "), nil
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
