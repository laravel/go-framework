// Package turbopuffer provides the turbopuffer [search.Engine], which keeps
// each searchable model's documents in a Turbopuffer namespace.
//
// SEARCH_ENGINE=turbopuffer selects it, and it reads TURBOPUFFER_API_KEY and
// TURBOPUFFER_REGION, which defaults to gcp-us-central1:
//
//	SEARCH_ENGINE=turbopuffer
//	TURBOPUFFER_API_KEY=tpuf_...
//	TURBOPUFFER_REGION=gcp-us-central1
//
// The engine sends each namespace's schema with every write: full-text
// search for each text field, which searches rank by BM25 with the fields'
// weights. A search matches its last word as the start of a longer word, as
// a reader types, and matches the other words whole, without typos. The first write creates a missing namespace. Turbopuffer ranks a
// query by its text or by one attribute, not both, and every search has
// text, so a search with an order fails on it.
//
// A model's embedding field becomes a vector attribute with an ANN index,
// and the namespace compares vectors by cosine distance. A semantic search
// reads the attribute's first 1,000 nearest neighbors to the terms'
// embedding, keeps those at least the search's least similarity similar, and
// ranks them with search.Ranked, which puts ties newest key first. A hybrid
// search reads the first 1,000 BM25 matches in the same multi-query and
// fuses both rankings as the database engine does, with search.Fuse. Every row of a namespace with a
// vector attribute needs a vector, so a row without an embedding leaves the
// namespace. For a model without an embedding field,
// TURBOPUFFER_EMBEDDING_MODEL names a model that Turbopuffer embeds the text
// fields and the terms with, in an attribute called embedding_input.
//
// Options merge into each query, replacing Laravel's parameters of the same
// name, except filters, which join Laravel's filters with And. A text or semantic search's raw answer is one query's
// answer, and a hybrid search's is the multi-query answer, whose results hold
// the BM25 query's answer and then the nearest-neighbor query's.
//
// The engine sends its requests through package httpclient, so
// httpclienttest records them in tests.
package turbopuffer

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/httpclient"
	"go.laravel.com/search"
)

// maxWindow is the most rows a Turbopuffer query returns, so a search's
// matches past it are out of reach.
const maxWindow = 10000

// neighbors is how many matches each query of a semantic or hybrid search
// reads, and so how many matches such a search has at most.
const neighbors = 1000

// prefix is the option of a BM25 ranking or a token filter that matches its
// last word as the start of a longer word.
var prefix = map[string]any{"last_as_prefix": true}

// nativeInput is the attribute that holds the text Turbopuffer embeds with
// TURBOPUFFER_EMBEDDING_MODEL.
const nativeInput = "embedding_input"

// Engine is the turbopuffer [search.Engine].
type Engine struct {
	settings config.Turbopuffer
}

// New returns the turbopuffer engine for settings.
func New(settings config.Turbopuffer) *Engine {
	return &Engine{settings: settings}
}

// namespaces matches the names Turbopuffer allows.
var namespaces = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// send sends body with method to the route of the namespace called name,
// followed by rest, such as /query, and returns Turbopuffer's answer, or the
// error of the request or of an answer that isn't a success. A 404 answer
// isn't an error when missing is true.
func (e *Engine) send(ctx context.Context, method, name, rest string, body any, missing bool) (*httpclient.Response, error) {
	if !namespaces.MatchString(name) {
		return nil, fmt.Errorf("search: %q isn't a Turbopuffer namespace, whose name has at most 128 letters, digits, and the characters _ . -: give the model a SearchIndex method that returns one", name)
	}
	if e.settings.APIKey == "" {
		return nil, errors.New("search: the turbopuffer engine has no API key: set TURBOPUFFER_API_KEY")
	}
	route := "/v2/namespaces/" + name + rest
	if method == "GET" {
		// Turbopuffer reads a namespace's metadata on its v1 API...
		route = "/v1/namespaces/" + name + rest
	}
	c := httpclient.BaseURL("https://" + cmp.Or(e.settings.Region, "gcp-us-central1") + ".turbopuffer.com").Token(e.settings.APIKey).AcceptJSON()
	if body != nil {
		c = c.JSON(body)
	}
	var res *httpclient.Response
	var err error
	switch method {
	case "GET":
		res, err = c.Get(ctx, route)
	case "DELETE":
		res, err = c.Delete(ctx, route)
	default:
		res, err = c.Post(ctx, route)
	}
	switch {
	case err != nil:
		return nil, fmt.Errorf("search: couldn't reach Turbopuffer for `%s %s`: %w", method, route, err)
	case missing && res.Status == 404:
		return res, nil
	case res.Status == 202:
		return nil, fmt.Errorf("search: Turbopuffer answered `%s %s` with HTTP 202, because the index the query needs is still building; try again shortly", method, route)
	case !res.Successful():
		var failure struct {
			Error string `json:"error"`
		}
		message := strings.TrimSpace(res.Text())
		if json.Unmarshal(res.Body, &failure) == nil && failure.Error != "" {
			message = failure.Error
		}
		return nil, fmt.Errorf("search: Turbopuffer answered `%s %s` with HTTP %d: %s", method, route, res.Status, message)
	}

	return res, nil
}

// Upsert writes documents to the namespace, with the schema the tags
// derive. Turbopuffer creates a missing namespace.
func (e *Engine) Upsert(ctx context.Context, index *search.Index, documents []search.Document) error {
	embedding, embeds := index.Embedding()
	var rows []map[string]any
	var unembedded []any
	for _, d := range documents {
		if embeds && d.Values[embedding.Column] == nil {
			// Every row of a namespace with a vector attribute has a
			// vector, so a row without one can't stay...
			unembedded = append(unembedded, d.Values[index.Key.Column])
			continue
		}
		row := maps.Clone(d.Values)
		row["id"] = d.Values[index.Key.Column]
		if e.native(index) {
			row[nativeInput] = joined(index, d.Values)
		}
		rows = append(rows, row)
	}
	write := e.write(index)
	if len(rows) > 0 {
		write["upsert_rows"] = rows
	}
	if len(unembedded) > 0 {
		write["deletes"] = unembedded
	}
	_, err := e.send(ctx, "POST", index.Name, "", write, false)

	return err
}

// write returns the parameters of a write to the namespace: the schema the
// tags derive, and cosine distance for a namespace with vectors.
func (e *Engine) write(index *search.Index) map[string]any {
	write := map[string]any{"schema": e.schema(index)}
	if _, ok := index.Embedding(); ok || e.native(index) {
		write["distance_metric"] = "cosine_distance"
	}

	return write
}

// native reports whether Turbopuffer embeds the index's documents: when the
// model has no embedding field and TURBOPUFFER_EMBEDDING_MODEL names a
// model.
func (e *Engine) native(index *search.Index) bool {
	_, ok := index.Embedding()

	return !ok && e.settings.EmbeddingModel != ""
}

// joined returns the text fields of the document values, joined with blank
// lines, which Turbopuffer embeds.
func joined(index *search.Index, values map[string]any) string {
	var parts []string
	for _, f := range searched(index) {
		if text, ok := values[f.Column].(string); ok && strings.TrimSpace(text) != "" {
			parts = append(parts, text)
		}
	}

	return strings.Join(parts, "\n\n")
}

// Delete removes the documents with keys from the namespace.
func (e *Engine) Delete(ctx context.Context, index *search.Index, keys []any) error {
	_, err := e.send(ctx, "POST", index.Name, "", map[string]any{"deletes": keys}, true)

	return err
}

// Search returns the ids of the documents whose text fields match the terms,
// ranked by BM25 with the fields' weights. Turbopuffer has no offsets, so it
// reads the matches up to the end of the page and keeps the page. Counting
// the matches is a second query.
func (e *Engine) Search(ctx context.Context, index *search.Index, request search.Request) (search.Hits, error) {
	switch {
	case request.Terms != "" && len(request.Orders) > 0:
		return search.Hits{}, fmt.Errorf("search: Turbopuffer can't order a search of namespace %s with terms by `%s`; Turbopuffer ranks a query by its text or by one attribute, not both, so remove OrderBy, or use another engine", index.Name, request.Orders[0].Column)
	case len(request.Orders) > 1:
		return search.Hits{}, fmt.Errorf("search: Turbopuffer orders a search of namespace %s by one attribute, but the search orders by `%s` and `%s`; keep one OrderBy", index.Name, request.Orders[0].Column, request.Orders[1].Column)
	}
	filter, err := filters(index, request.Filters)
	if err != nil {
		return search.Hits{}, err
	}
	if request.Mode != search.TextSearch {
		return e.semantic(ctx, index, request, filter)
	}

	// A page past the first maxWindow matches, such as one a reader typed
	// into the URL, is empty...
	hits := search.Hits{Keys: []string{}, Raw: map[string]any{}}
	if window := min(request.Offset+request.Limit, maxWindow); request.Offset < window {
		query := map[string]any{"rank_by": orderBy(index, request.Orders), "limit": window}
		if request.Terms != "" {
			query["rank_by"] = rankBy(index, request.Terms)
		}
		if filter != nil {
			query["filters"] = filter
		}
		withOptions(query, request.Options)
		res, err := e.send(ctx, "POST", index.Name, "/query", query, true)
		if err != nil {
			return search.Hits{}, err
		}
		if res.Status == 404 {
			return hits, nil
		}
		var found struct {
			Rows []struct {
				ID jsontext.Value `json:"id"`
			} `json:"rows"`
		}
		if err := json.Unmarshal(res.Body, &found); err != nil {
			return search.Hits{}, fmt.Errorf("search: Turbopuffer's answer to a query of namespace %s isn't a query result: %w", index.Name, err)
		}
		if err := json.Unmarshal(res.Body, &hits.Raw); err != nil {
			return search.Hits{}, err
		}
		for _, row := range found.Rows[min(request.Offset, len(found.Rows)):min(window, len(found.Rows))] {
			hits.Keys = append(hits.Keys, keyText(row.ID))
		}
		hits.Total = len(found.Rows)
	}
	if !request.Count {
		return hits, nil
	}

	// The count keeps the documents a BM25 query ranks above zero: those
	// with any of the terms' tokens in a text field, or a word that starts
	// with the last...
	var tokens []any
	for _, f := range searched(index) {
		tokens = append(tokens, []any{f.Column, "ContainsAnyToken", request.Terms, prefix})
	}
	var matching any = []any{"Or", tokens}
	switch {
	case request.Terms == "":
		matching = filter
	case len(tokens) == 1:
		matching = tokens[0]
	}
	if filter != nil && request.Terms != "" {
		matching = []any{"And", []any{filter, matching}}
	}
	// ...and the application's filters, as the query does.
	if app, ok := request.Options["filters"]; ok {
		matching = []any{"And", []any{matching, app}}
	}
	count := map[string]any{"aggregate_by": map[string]any{"count": []any{"Count"}}}
	if matching != nil {
		count["filters"] = matching
	}
	res, err := e.send(ctx, "POST", index.Name, "/query", count, false)
	if err != nil {
		return search.Hits{}, err
	}
	var counted struct {
		Aggregations struct {
			Count int `json:"count"`
		} `json:"aggregations"`
	}
	if err := json.Unmarshal(res.Body, &counted); err != nil {
		return search.Hits{}, fmt.Errorf("search: Turbopuffer's answer to a count of namespace %s isn't a count: %w", index.Name, err)
	}
	hits.Total = min(counted.Aggregations.Count, maxWindow)

	return hits, nil
}

// withOptions merges options into query, the application's values replacing
// Laravel's, except that the application's filters join Laravel's with And,
// so they can't widen the search.
func withOptions(query, options map[string]any) {
	laravel, filtered := query["filters"]
	maps.Copy(query, options)
	if app, ok := options["filters"]; ok && filtered {
		query["filters"] = []any{"And", []any{laravel, app}}
	}
}

// semantic runs a semantic or hybrid search. It reads the first 1,000
// nearest neighbors, keeps those at most the least similarity away, since a
// query has no distance threshold, and sorts them with search.Ranked, since
// Turbopuffer breaks their ties oldest key first. A semantic search pages
// them, and a hybrid search reads the first 1,000 BM25 matches in the same
// multi-query and fuses and pages both rankings with search.Fuse, as the
// database engine does.
func (e *Engine) semantic(ctx context.Context, index *search.Index, request search.Request, filter any) (search.Hits, error) {
	var nearest []any
	if f, ok := index.Embedding(); ok {
		nearest = []any{f.Column, "ANN", request.Vector}
	} else if e.settings.EmbeddingModel != "" {
		nearest = []any{nativeInput, "ANN", []any{"Embed", request.Terms}}
	} else {
		return search.Hits{}, fmt.Errorf("search: a semantic or hybrid search of namespace %s needs embeddings; tag a db.Vector field of %s search:\"embedding,dimensions=N\" and set laravel.Options.SearchEmbedder, or set TURBOPUFFER_EMBEDDING_MODEL to a model Turbopuffer embeds with", index.Name, index.Model)
	}

	queries := []map[string]any{{"rank_by": nearest, "limit": neighbors}}
	if request.Mode == search.HybridSearch {
		queries = append([]map[string]any{{"rank_by": rankBy(index, request.Terms), "limit": neighbors}}, queries...)
	}
	for _, query := range queries {
		if filter != nil {
			query["filters"] = filter
		}
		withOptions(query, request.Options)
	}
	var body any = queries[0]
	if len(queries) == 2 {
		body = map[string]any{"queries": queries}
	}
	res, err := e.send(ctx, "POST", index.Name, "/query", body, true)
	if err != nil || res.Status == 404 {
		return search.Empty(request), err
	}

	type row struct {
		ID   jsontext.Value `json:"id"`
		Dist float64        `json:"$dist"`
	}
	var found struct {
		Rows    []row `json:"rows"`
		Results []struct {
			Rows []row `json:"rows"`
		} `json:"results"`
	}
	if err := json.Unmarshal(res.Body, &found); err != nil || len(queries) == 2 && len(found.Results) != 2 {
		return search.Hits{}, fmt.Errorf("search: Turbopuffer's answer to a query of namespace %s isn't a query result: %v", index.Name, err)
	}
	rows := found.Rows
	if len(queries) == 2 {
		rows = found.Results[1].Rows
	}
	var scored []search.Scored
	for _, r := range rows {
		// Cosine distance is 1 minus the similarity...
		if similarity := 1 - r.Dist; similarity >= request.MinSimilarity {
			scored = append(scored, search.Scored{Key: keyText(r.ID), Score: similarity})
		}
	}
	ranked := search.Ranked(index, scored)
	hits := search.Page(request, ranked)
	if len(queries) == 2 {
		var text []string
		for _, r := range found.Results[0].Rows {
			text = append(text, keyText(r.ID))
		}
		hits = search.Fuse(index, request, text, ranked)
	}
	if err := json.Unmarshal(res.Body, &hits.Raw); err != nil {
		return search.Hits{}, err
	}

	return hits, nil
}

// rankBy returns the BM25 ranking of the terms in the text fields, each
// weighted by its weight. Each field adds the BM25 score of the terms and a
// score of 1 when it holds a word that starts with the terms' last word, so
// a reader typing "carb" finds carbonara. Turbopuffer scores a prefix match
// 1, which would replace a whole last word's BM25 score, so the prefix is
// only the last word, ranked beside the terms.
func rankBy(index *search.Index, terms string) any {
	words := strings.Fields(terms)
	last := words[len(words)-1]
	var ranks []any
	for _, f := range searched(index) {
		rank := []any{"Sum", []any{[]any{f.Column, "BM25", terms}, []any{f.Column, "BM25", last, prefix}}}
		if f.Weight != 1 {
			rank = []any{"Product", f.Weight, rank}
		}
		ranks = append(ranks, rank)
	}
	if len(ranks) == 1 {
		return ranks[0]
	}

	return []any{"Sum", ranks}
}

// orderBy returns the ranking of a search without terms: by its one order,
// or by the key, ascending, as Scout's Turbopuffer engine lists them.
func orderBy(index *search.Index, orders []search.Order) any {
	order := search.Order{Column: index.Key.Column}
	if len(orders) > 0 {
		order = orders[0]
	}
	column := order.Column
	if column == index.Key.Column {
		column = "id"
	}

	return []any{column, direction(order.Desc)}
}

// searched returns the text fields that a search ranks by, and that
// Turbopuffer embeds.
func searched(index *search.Index) []search.Field {
	return index.Text()
}

// filters returns the Turbopuffer filter that keeps the documents passing
// every filter, or nil without any.
func filters(index *search.Index, filters []search.Filter) (any, error) {
	if len(filters) == 0 {
		return nil, nil
	}

	if len(filters) == 1 {
		return filter(index, filters[0]), nil
	}

	return filter(index, search.All(filters)), nil
}

// filter returns the Turbopuffer filter of f. A filter on the key compares
// the documents' ids. Turbopuffer's NotEq and NotIn keep the documents whose
// attribute is null, so on an optional field they also need the attribute to
// be set, as SQL's do.
func filter(index *search.Index, f search.Filter) any {
	attribute := func(column string) string {
		if column == index.Key.Column {
			return "id"
		}
		return column
	}
	set := func(column string, condition any) any {
		if field, _ := index.Field(column); field.Optional {
			return []any{"And", []any{condition, []any{column, "NotEq", nil}}}
		}
		return condition
	}
	switch f := f.(type) {
	case search.Comparison:
		condition := []any{attribute(f.Column), map[search.Op]string{search.Equal: "Eq", search.NotEqual: "NotEq", search.Less: "Lt", search.LessOrEqual: "Lte", search.Greater: "Gt", search.GreaterOrEqual: "Gte"}[f.Op], f.Value}
		if f.Op == search.NotEqual {
			return set(f.Column, condition)
		}
		return condition
	case search.List:
		if f.Not {
			return set(f.Column, []any{attribute(f.Column), "NotIn", f.Values})
		}
		return []any{attribute(f.Column), "In", f.Values}
	case search.Null:
		return []any{attribute(f.Column), map[bool]string{false: "Eq", true: "NotEq"}[f.Not], nil}
	case search.All:
		return group(index, "And", f)
	case search.Any:
		return group(index, "Or", f)
	}

	return nil
}

// group returns the Turbopuffer filter that joins filters with op, And or Or.
func group(index *search.Index, op string, filters []search.Filter) any {
	all := make([]any, len(filters))
	for i, f := range filters {
		all[i] = filter(index, f)
	}

	return []any{op, all}
}

// schema returns the namespace's schema: the type of the id and of each
// tagged field, with full-text search for each text field, which stays
// filterable when it's tagged filter, and an ANN index for an embedding.
// With TURBOPUFFER_EMBEDDING_MODEL, a model without an embedding field gets
// an attribute of its text that Turbopuffer embeds.
func (e *Engine) schema(index *search.Index) map[string]any {
	types := [...]string{search.String: "string", search.Int: "int", search.Float: "float", search.Bool: "bool"}
	id := "string"
	if index.Key.Kind == search.Int {
		id = "uint"
	}
	held := map[string]any{"id": id}
	for _, f := range index.Fields {
		if f.Column == index.Key.Column || f.Column == "id" {
			continue
		}
		if f.Kind == search.Vector {
			held[f.Column] = map[string]any{"type": fmt.Sprintf("[%d]f32", f.Dimensions), "ann": true}
			continue
		}
		if f.Match == search.NoMatch {
			held[f.Column] = types[f.Kind]
			continue
		}
		attribute := map[string]any{"type": "string", "full_text_search": true}
		if f.Filter {
			attribute["filterable"] = true
		}
		held[f.Column] = attribute
	}
	if e.native(index) {
		held[nativeInput] = map[string]any{"type": "string", "embed": e.settings.EmbeddingModel, "filterable": false}
	}

	return held
}

// keyText returns a row's id, as Turbopuffer's answer holds it, as text.
func keyText(raw jsontext.Value) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}

	return string(raw)
}

// Flush deletes the namespace, which the next write creates again.
func (e *Engine) Flush(ctx context.Context, index *search.Index) (bool, error) {
	return e.DeleteIndex(ctx, index.Name)
}

// SyncIndex creates the namespace when it's missing, and sets the schema the
// tags derive when an attribute is missing or differs in whether it's
// filterable or searched by its text. Turbopuffer can't change an
// attribute's type, so a type that changed returns an error that says to
// delete the namespace and import the rows again.
func (e *Engine) SyncIndex(ctx context.Context, index *search.Index) (search.Synced, error) {
	res, err := e.send(ctx, "GET", index.Name, "/metadata", nil, true)
	if err != nil {
		return search.IndexUpToDate, err
	}
	write := e.write(index)
	if res.Status == 404 {
		write["create_namespace"] = true
		_, err = e.send(ctx, "POST", index.Name, "", write, false)
		return search.IndexCreated, err
	}
	var metadata struct {
		Schema map[string]map[string]any `json:"schema"`
	}
	if err := json.Unmarshal(res.Body, &metadata); err != nil {
		return search.IndexUpToDate, fmt.Errorf("search: Turbopuffer's answer to the metadata of namespace %s isn't a namespace's metadata: %w", index.Name, err)
	}

	changed := false
	schema := write["schema"].(map[string]any)
	for name, have := range metadata.Schema {
		// An attribute that the tags no longer search, such as a field whose
		// text tag was removed, stops being searched...
		if _, declared := schema[name]; !declared && have["full_text_search"] != nil {
			schema[name], changed = map[string]any{"type": have["type"], "full_text_search": false}, true
		}
	}
	for name, want := range schema {
		have, ok := metadata.Schema[name]
		attribute := attributeOf(want)
		switch {
		case !ok:
			changed = true
		case have["type"] != attribute.kind:
			return search.IndexUpToDate, search.RebuildError("Turbopuffer", index, fmt.Sprintf("the type of `%s` from %v to %s", name, have["type"], attribute.kind))
		case attribute.vector, name == "id":
			// Turbopuffer's metadata gives the id only its type...
		case have["filterable"] != attribute.filterable || (have["full_text_search"] != nil) != attribute.fullText:
			changed = true
		}
	}
	if !changed {
		return search.IndexUpToDate, nil
	}
	_, err = e.send(ctx, "POST", index.Name, "", write, false)

	return search.IndexUpdated, err
}

// attribute is what SyncIndex compares of an attribute of a namespace's
// schema: its type, whether filters may compare it, and whether it's searched
// by its text. The id, a vector, and an embedded attribute compare only their
// type.
type attribute struct {
	kind                 string
	filterable, fullText bool
	vector               bool
}

// attributeOf returns the attribute that a schema's value, a type or an
// attribute's settings, declares, with Turbopuffer's defaults: an attribute
// is filterable unless it's searched by its text.
func attributeOf(schema any) attribute {
	settings, ok := schema.(map[string]any)
	if !ok {
		return attribute{kind: schema.(string), filterable: true}
	}
	a := attribute{kind: settings["type"].(string), fullText: settings["full_text_search"] != nil}
	a.filterable = !a.fullText
	if filterable, ok := settings["filterable"].(bool); ok {
		a.filterable = filterable
	}
	_, a.vector = settings["ann"]
	if _, embedded := settings["embed"]; embedded {
		a.vector = true
	}

	return a
}

// DeleteIndex deletes the namespace called name. It deletes only that
// namespace.
func (e *Engine) DeleteIndex(ctx context.Context, name string) (bool, error) {
	res, err := e.send(ctx, "DELETE", name, "", nil, true)

	return err == nil && res.Status != 404, err
}

// direction returns Turbopuffer's name of an order's direction.
func direction(desc bool) string {
	if desc {
		return "desc"
	}

	return "asc"
}
