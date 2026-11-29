// Package typesense provides the typesense [search.Engine], which keeps each
// searchable model's documents in a Typesense collection.
//
// SEARCH_ENGINE=typesense selects it, and it reads TYPESENSE_HOST,
// TYPESENSE_PORT, TYPESENSE_PROTOCOL, and TYPESENSE_API_KEY:
//
//	SEARCH_ENGINE=typesense
//	TYPESENSE_HOST=127.0.0.1
//	TYPESENSE_PORT=8108
//	TYPESENSE_PROTOCOL=http
//	TYPESENSE_API_KEY=xyz
//
// The engine derives each collection's schema from the model's search tags:
// each tagged field with the Typesense type of its Go type, a facet for each
// filter, and sort for each sort. The first write to a missing collection
// creates it, and search:index creates it or adds the fields a tag added.
// Typesense stores the model's key as each document's id, as text.
//
// A model's embedding field becomes a float[] field with its dimensions, and
// semantic and hybrid searches send the terms' embedding in a vector_query
// through multi-search, since an embedding overflows a query string. For a
// model without an embedding field, TYPESENSE_EMBEDDING_MODEL names a model
// that Typesense embeds the text fields and the terms with, such as the
// built-in ts/all-MiniLM-L12-v2, in a field called embedding.
//
// The engine sends its requests through package httpclient, so
// httpclienttest records them in tests.
package typesense

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/httpclient"
	"go.laravel.com/search"
)

// maxPerPage is the most hits Typesense returns for one search request.
const maxPerPage = 250

// neighbors is how many nearest neighbors a semantic or hybrid search asks
// for at least, so its number of matches counts up to that many.
const neighbors = 1000

// nativeField is the field that holds the embedding Typesense computes with
// TYPESENSE_EMBEDDING_MODEL.
const nativeField = "embedding"

// Engine is the typesense [search.Engine].
type Engine struct {
	settings config.Typesense
}

// New returns the typesense engine for settings.
func New(settings config.Typesense) *Engine {
	return &Engine{settings: settings}
}

// errNoKey is the error of a request without an API key, which Typesense
// always needs.
var errNoKey = errors.New("search: the typesense engine has no API key: set TYPESENSE_API_KEY")

// client returns a client of the Typesense API.
func (e *Engine) client() *httpclient.Client {
	base := fmt.Sprintf("%s://%s:%d", cmp.Or(e.settings.Protocol, "http"), cmp.Or(e.settings.Host, "localhost"), cmp.Or(e.settings.Port, 8108))

	return httpclient.BaseURL(base).AcceptJSON().Header("X-TYPESENSE-API-KEY", e.settings.APIKey)
}

// path returns the API path of the collection called name, followed by rest.
func path(name, rest string) string {
	return "/collections/" + url.PathEscape(name) + rest
}

// Upsert imports documents into the collection, replacing the documents
// with their ids, and creates the collection when it's missing.
func (e *Engine) Upsert(ctx context.Context, index *search.Index, documents []search.Document) error {
	if e.settings.APIKey == "" {
		return errNoKey
	}
	var body bytes.Buffer
	embedding, embeds := index.Embedding()
	for _, d := range documents {
		values := maps.Clone(d.Values)
		values["id"] = text(d.Values[index.Key.Column])
		if embeds && values[embedding.Column] == nil {
			// The field is optional, and Typesense rejects a null vector...
			delete(values, embedding.Column)
		}
		line, err := json.Marshal(values)
		if err != nil {
			return err
		}
		body.Write(line)
		body.WriteByte('\n')
	}

	route := path(index.Name, "/documents/import?action=upsert")
	send := func() (*httpclient.Response, error) {
		return e.client().Body(body.Bytes(), "text/plain").Post(ctx, route)
	}
	res, err := send()
	if err == nil && res.Status == 404 {
		if err := e.create(ctx, index); err != nil {
			return err
		}
		res, err = send()
	}
	if err := answered(res, err, "POST", route); err != nil {
		return err
	}
	for line := range bytes.Lines(res.Body) {
		var result struct {
			Success  bool   `json:"success"`
			Error    string `json:"error"`
			Document string `json:"document"`
		}
		if err := json.Unmarshal(line, &result); err != nil {
			return fmt.Errorf("search: Typesense's answer to `POST %s` isn't an import result: %w", route, err)
		}
		if !result.Success {
			return fmt.Errorf("search: Typesense couldn't import a document into collection %s: %s: %s", index.Name, result.Error, result.Document)
		}
	}

	return nil
}

// Delete removes the documents with keys from the collection.
func (e *Engine) Delete(ctx context.Context, index *search.Index, keys []any) error {
	if e.settings.APIKey == "" {
		return errNoKey
	}
	ids := make([]string, len(keys))
	for i, key := range keys {
		id, err := quote(text(key))
		if err != nil {
			return err
		}
		ids[i] = id
	}
	route := path(index.Name, "/documents?"+url.Values{"filter_by": {"id:=[" + strings.Join(ids, ", ") + "]"}}.Encode())
	res, err := e.client().Delete(ctx, route)
	if err == nil && res.Status == 404 {
		return nil
	}

	return answered(res, err, "DELETE", route)
}

// Search returns the ids of the documents that match request, best match
// first, or in request's order. Typesense returns at most 250 hits a
// request, so a search for more sends a request for each 250.
func (e *Engine) Search(ctx context.Context, index *search.Index, request search.Request) (search.Hits, error) {
	if e.settings.APIKey == "" {
		return search.Hits{}, errNoKey
	}
	params, err := parameters(index, request)
	if err != nil {
		return search.Hits{}, err
	}
	switch request.Mode {
	case search.HybridSearch:
		return e.hybrid(ctx, index, request, params)
	case search.SemanticSearch:
		return e.byMeaning(ctx, index, request, params)
	}

	hits := search.Hits{Keys: []string{}, Raw: map[string]any{}}
	for offset := request.Offset; offset < request.Offset+request.Limit; offset += maxPerPage {
		limit := min(request.Offset+request.Limit-offset, maxPerPage)
		page := maps.Clone(params)
		if offset%limit == 0 {
			page.Set("page", strconv.Itoa(offset/limit+1))
			page.Set("per_page", strconv.Itoa(limit))
		} else {
			page.Set("offset", strconv.Itoa(offset))
			page.Set("limit", strconv.Itoa(limit))
		}
		withOptions(page, request.Options)

		body, found404, err := e.searchPage(ctx, index, page, request.Mode != search.TextSearch)
		if err != nil {
			return search.Hits{}, err
		}
		if found404 {
			return hits, nil
		}
		var found struct {
			Found int `json:"found"`
			Hits  []struct {
				Document struct {
					ID string `json:"id"`
				} `json:"document"`
			} `json:"hits"`
		}
		if err := json.Unmarshal(body, &found); err != nil {
			return search.Hits{}, fmt.Errorf("search: Typesense's answer to a search of collection %s isn't a search result: %w", index.Name, err)
		}
		if offset == request.Offset {
			hits.Total = found.Found
			if err := json.Unmarshal(body, &hits.Raw); err != nil {
				return search.Hits{}, err
			}
		}
		for _, hit := range found.Hits {
			hits.Keys = append(hits.Keys, hit.Document.ID)
		}
		if len(found.Hits) < limit {
			break
		}
	}

	return hits, nil
}

// withOptions sets options in params, the application's values replacing
// Laravel's, except that the application's filter_by joins Laravel's with &&,
// so it can't widen the search. An application's query_by drops Laravel's
// query_by_weights, which weigh Laravel's fields, unless it sets them too.
func withOptions(params url.Values, options map[string]any) {
	laravel := params.Get("filter_by")
	for name, v := range options {
		params.Set(name, option(v))
	}
	if app, ok := options["filter_by"]; ok && laravel != "" {
		params.Set("filter_by", "("+laravel+") && ("+option(app)+")")
	}
	if _, ok := options["query_by"]; ok {
		if _, weighed := options["query_by_weights"]; !weighed {
			params.Del("query_by_weights")
		}
	}
}

// searchPage sends the search with params, and returns Typesense's answer,
// or reports that the collection is missing. A search with a vector query
// goes through multi-search, in a JSON body, since an embedding overflows a
// query string.
func (e *Engine) searchPage(ctx context.Context, index *search.Index, params url.Values, vector bool) ([]byte, bool, error) {
	if !vector {
		route := path(index.Name, "/documents/search")
		res, err := e.client().Query(params).Get(ctx, route)
		if err == nil && res.Status == 404 {
			return nil, true, nil
		}
		if err := answered(res, err, "GET", route); err != nil {
			return nil, false, err
		}
		return res.Body, false, nil
	}

	results, missing, err := e.multiSearch(ctx, index, params)
	if err != nil || missing {
		return nil, missing, err
	}

	return results[0], false, nil
}

// multiSearch sends searches of the collection in one multi-search, and
// returns Typesense's answer to each, or reports that the collection is
// missing.
func (e *Engine) multiSearch(ctx context.Context, index *search.Index, searches ...url.Values) ([]jsontext.Value, bool, error) {
	all := make([]any, len(searches))
	for i, params := range searches {
		one := map[string]any{"collection": index.Name}
		for name := range params {
			one[name] = params.Get(name)
		}
		all[i] = one
	}
	res, err := e.client().JSON(map[string]any{"searches": all}).Post(ctx, "/multi_search")
	if err := answered(res, err, "POST", "/multi_search"); err != nil {
		return nil, false, err
	}
	var answer struct {
		Results []jsontext.Value `json:"results"`
	}
	if err := json.Unmarshal(res.Body, &answer); err != nil || len(answer.Results) != len(searches) {
		return nil, false, fmt.Errorf("search: Typesense's answer to a multi-search of collection %s isn't %d search results: %v", index.Name, len(searches), err)
	}
	for _, result := range answer.Results {
		var failure struct {
			Code  int    `json:"code"`
			Error string `json:"error"`
		}
		if json.Unmarshal(result, &failure) == nil && failure.Error != "" {
			if failure.Code == 404 {
				return nil, true, nil
			}
			return nil, false, fmt.Errorf("search: Typesense answered a search of collection %s with HTTP %d: %s", index.Name, failure.Code, failure.Error)
		}
	}

	return answer.Results, false, nil
}

// byMeaning runs a semantic search as one multi-search of the first 1,000
// nearest documents, 250 a page, and sorts and pages them with
// search.Ranked, so matches that tie come newest key first, as on the
// database engine, instead of in Typesense's order.
func (e *Engine) byMeaning(ctx context.Context, index *search.Index, request search.Request, params url.Values) (search.Hits, error) {
	if err := e.semantic(index, request, params); err != nil {
		return search.Hits{}, err
	}
	withOptions(params, request.Options)
	results, missing, err := e.multiSearch(ctx, index, pages(params)...)
	if err != nil || missing {
		return search.Hits{Keys: []string{}, Raw: map[string]any{}}, err
	}
	var similar []search.Scored
	for _, result := range results {
		found, err := hitsOf(index, result)
		if err != nil {
			return search.Hits{}, err
		}
		for _, hit := range found {
			similar = append(similar, search.Scored{Key: hit.Document.ID, Score: 1 - hit.VectorDistance})
		}
	}
	hits := search.Page(request, search.Ranked(index, similar))

	return hits, json.Unmarshal(results[0], &hits.Raw)
}

// pages returns the searches with params of the first 1,000 matches, 250 a
// page.
func pages(params url.Values) []url.Values {
	var searches []url.Values
	for page := 1; page <= neighbors/maxPerPage; page++ {
		one := maps.Clone(params)
		one.Set("page", strconv.Itoa(page))
		one.Set("per_page", strconv.Itoa(maxPerPage))
		searches = append(searches, one)
	}

	return searches
}

// hit is a document that a Typesense search found.
type hit struct {
	Document struct {
		ID string `json:"id"`
	} `json:"document"`
	VectorDistance float64 `json:"vector_distance"`
}

// hitsOf returns the hits of a search's result.
func hitsOf(index *search.Index, result jsontext.Value) ([]hit, error) {
	var found struct {
		Hits []hit `json:"hits"`
	}
	if err := json.Unmarshal(result, &found); err != nil {
		return nil, fmt.Errorf("search: Typesense's answer to a search of collection %s isn't a search result: %w", index.Name, err)
	}

	return found.Hits, nil
}

// hybrid runs a hybrid search as one multi-search of the first 1,000 text
// matches and the first 1,000 semantic matches, 250 a page, and fuses and
// pages both rankings with search.Fuse, as the database engine does.
// Typesense's own fusion with alpha repeats matches from one page to the
// next, so Laravel fuses them instead, and a hybrid search has at most 1,000
// matches.
func (e *Engine) hybrid(ctx context.Context, index *search.Index, request search.Request, text url.Values) (search.Hits, error) {
	semanticRequest := request
	semanticRequest.Mode = search.SemanticSearch
	semantic := maps.Clone(text)
	if err := e.semantic(index, semanticRequest, semantic); err != nil {
		return search.Hits{}, err
	}
	text.Set("exclude_fields", semantic.Get("exclude_fields"))
	var searches []url.Values
	for _, params := range []url.Values{text, semantic} {
		withOptions(params, request.Options)
		searches = append(searches, pages(params)...)
	}
	results, missing, err := e.multiSearch(ctx, index, searches...)
	if err != nil || missing {
		return search.Empty(request), err
	}

	var textKeys []string
	var similar []search.Scored
	for i, result := range results {
		found, err := hitsOf(index, result)
		if err != nil {
			return search.Hits{}, err
		}
		for _, hit := range found {
			if i < len(results)/2 {
				textKeys = append(textKeys, hit.Document.ID)
			} else {
				similar = append(similar, search.Scored{Key: hit.Document.ID, Score: 1 - hit.VectorDistance})
			}
		}
	}
	hits := search.Fuse(index, request, textKeys, search.Ranked(index, similar))
	var first, firstSemantic any
	if err := errors.Join(json.Unmarshal(results[0], &first), json.Unmarshal(results[len(results)/2], &firstSemantic)); err != nil {
		return search.Hits{}, err
	}
	hits.Raw = map[string]any{"results": []any{first, firstSemantic}}

	return hits, nil
}

// semantic sets the parameters of a semantic search in params: a
// vector_query of the embedding field, with the terms' embedding when the
// application embeds, and the least similarity as a distance threshold. A
// semantic search of an application's embeddings matches every document by
// its vector, and one of Typesense's embeddings queries the embedding field
// with the terms.
func (e *Engine) semantic(index *search.Index, request search.Request, params url.Values) error {
	column, vector := nativeField, ""
	if f, ok := index.Embedding(); ok {
		column = f.Column
		components := make([]string, len(request.Vector))
		for i, c := range request.Vector {
			components[i] = strconv.FormatFloat(float64(c), 'g', -1, 32)
		}
		vector = strings.Join(components, ",")
		params.Set("q", "*")
	} else if e.settings.EmbeddingModel == "" {
		return fmt.Errorf("search: a semantic or hybrid search of collection %s needs embeddings; tag a db.Vector field of %s search:\"embedding,dimensions=N\" and set laravel.Options.SearchEmbedder, or set TYPESENSE_EMBEDDING_MODEL to a model Typesense embeds with, such as ts/all-MiniLM-L12-v2", index.Name, index.Model)
	} else {
		params.Set("query_by", nativeField)
		params.Del("query_by_weights")
		params.Set("prefix", "false")
	}

	params.Set("vector_query", fmt.Sprintf("%s:([%s], k: %d, distance_threshold: %s)", column, vector, max(request.Offset+request.Limit, neighbors), strconv.FormatFloat(1-request.MinSimilarity, 'f', -1, 64)))
	params.Set("exclude_fields", column)

	return nil
}

// parameters returns the search parameters of request, without its page:
// the terms, the fields to query with their weights, and the filters and
// orders.
func parameters(index *search.Index, request search.Request) (url.Values, error) {
	text := searched(index)
	columns, weights := make([]string, len(text)), make([]string, len(text))
	weighted := false
	for i, f := range text {
		columns[i], weights[i] = f.Column, strconv.Itoa(f.Weight)
		weighted = weighted || f.Weight != 1
	}
	// Typesense lists every document for *...
	params := url.Values{"q": {cmp.Or(request.Terms, "*")}, "query_by": {strings.Join(columns, ",")}}
	if weighted {
		params.Set("query_by_weights", strings.Join(weights, ","))
	}

	var conditions []string
	for _, f := range request.Filters {
		condition, err := filter(index, f)
		if err != nil {
			return nil, err
		}
		conditions = append(conditions, condition)
	}
	if len(conditions) > 0 {
		params.Set("filter_by", strings.Join(conditions, " && "))
	}

	var orders []string
	for _, o := range request.Orders {
		if o.Column == index.Key.Column {
			return nil, fmt.Errorf("search: Typesense keeps the key of collection %s as each document's id, which it can't sort by; sort by a field tagged `sort`, such as `created_at`", index.Name)
		}
		orders = append(orders, o.Column+":"+map[bool]string{false: "asc", true: "desc"}[o.Desc])
	}
	if len(orders) > 0 {
		params.Set("sort_by", strings.Join(orders, ","))
	}

	return params, nil
}

// searched returns the fields that a search queries, and that Typesense
// embeds, with the heaviest first.
func searched(index *search.Index) []search.Field {
	text := index.Text()
	slices.SortStableFunc(text, func(a, b search.Field) int { return b.Weight - a.Weight })

	return text
}

// filter returns the Typesense filter expression of f. A filter on the key
// compares the documents' ids.
//
// Typesense's != keeps the documents whose field is missing, as a null
// field is, so on an optional field a negation also needs the field to be
// set, as SQL's does: a number is set when it's below 0 or at least 0, and a
// bool when it's true or false. Typesense has no filter for a set string.
func filter(index *search.Index, f search.Filter) (string, error) {
	switch f := f.(type) {
	case search.All:
		return group(index, f, " && ")
	case search.Any:
		return group(index, f, " || ")
	case search.Null:
		return "", fmt.Errorf("search: Typesense can't filter `%s` of collection %s by null, because it has no filter for a missing value; filter by a field that's never null, such as a bool", f.Column, index.Name)
	}

	column, negated := "", false
	switch f := f.(type) {
	case search.Comparison:
		column, negated = f.Column, f.Op == search.NotEqual
	case search.List:
		column, negated = f.Column, f.Not
	}
	field, _ := index.Field(column)
	key := column == index.Key.Column
	literal := func(v any) (string, error) {
		if s, ok := v.(string); ok || key {
			return quote(cmp.Or(s, text(v)))
		}
		return text(v), nil
	}
	if key {
		column = "id"
	}
	set := ""
	if negated && field.Optional {
		switch field.Kind {
		case search.Int, search.Float:
			set = fmt.Sprintf("(%s:<0 || %[1]s:>=0)", column)
		case search.Bool:
			set = column + ":=[true, false]"
		default:
			return "", fmt.Errorf("search: Typesense's != keeps the documents whose `%s` in collection %s is null, and it has no filter for a set string, so it can't leave them out as SQL does; filter `%[1]s` with WhereEq or WhereIn, or make the field a string that's never nil", field.Column, index.Name)
		}
	}
	withSet := func(condition string) string {
		if set == "" {
			return condition
		}
		return "(" + condition + " && " + set + ")"
	}

	switch f := f.(type) {
	case search.List:
		list := make([]string, len(f.Values))
		for i, v := range f.Values {
			l, err := literal(v)
			if err != nil {
				return "", err
			}
			list[i] = l
		}
		if len(list) == 0 {
			// Typesense rejects a field's empty list, but not the id's...
			return withSet("id:" + map[bool]string{false: "=", true: "!="}[f.Not] + "[]"), nil
		}
		return withSet(fmt.Sprintf("%s:%s[%s]", column, map[bool]string{false: "=", true: "!="}[f.Not], strings.Join(list, ", "))), nil
	case search.Comparison:
		if f.Op != search.Equal && f.Op != search.NotEqual {
			switch {
			case key:
				return "", fmt.Errorf("search: Typesense keeps the key of collection %s as each document's id, which it compares only as text; filter the key with WhereEq, WhereNe, WhereIn, or WhereNotIn", index.Name)
			case field.Kind == search.String:
				return "", fmt.Errorf("search: Typesense compares the text of `%s` in collection %s only for equality, so it can't filter it by %s; filter it with WhereEq, WhereNe, WhereIn, or WhereNotIn", field.Column, index.Name, f.Op)
			}
		}
		l, err := literal(f.Value)
		if err != nil {
			return "", err
		}
		return withSet(column + map[search.Op]string{search.Equal: ":=", search.NotEqual: ":!=", search.Less: ":<", search.LessOrEqual: ":<=", search.Greater: ":>", search.GreaterOrEqual: ":>="}[f.Op] + l), nil
	}

	return "", fmt.Errorf("search: Typesense can't run the filter %v", f)
}

// group returns the Typesense filter expression of filters, joined by join,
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

// quote returns s as a Typesense string literal, in backticks. Typesense
// can't escape a backtick, so a string with one is an error.
func quote(s string) (string, error) {
	if strings.Contains(s, "`") {
		return "", fmt.Errorf("search: Typesense can't filter by %q, because it has no way to escape its backtick", s)
	}

	return "`" + s + "`", nil
}

// text returns v, as documents hold it, as text, such as 1042 for 1042.
func text(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}

	return fmt.Sprint(v)
}

// option returns v, an option's value, as a query parameter: a string as
// itself, a list as its elements joined with commas, and anything else as
// JSON.
func option(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case []string:
		return strings.Join(v, ",")
	}
	encoded, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}

	return string(encoded)
}

// Flush deletes the collection, which the next write creates again with the
// schema the tags derive.
func (e *Engine) Flush(ctx context.Context, index *search.Index) (bool, error) {
	return e.DeleteIndex(ctx, index.Name)
}

// SyncIndex creates the collection when it's missing. When it exists, it
// adds the fields of the schema the tags derive that the collection doesn't
// have, and replaces the fields whose type, facet, sort, or optional setting
// changed. Fields the tags don't declare stay.
func (e *Engine) SyncIndex(ctx context.Context, index *search.Index) (search.Synced, error) {
	if e.settings.APIKey == "" {
		return search.IndexUpToDate, errNoKey
	}
	route := path(index.Name, "")
	res, err := e.client().Get(ctx, route)
	if err == nil && res.Status == 404 {
		return search.IndexCreated, e.create(ctx, index)
	}
	if err := answered(res, err, "GET", route); err != nil {
		return search.IndexUpToDate, err
	}
	var existing struct {
		Fields []field `json:"fields"`
	}
	if err := json.Unmarshal(res.Body, &existing); err != nil {
		return search.IndexUpToDate, fmt.Errorf("search: Typesense's answer to `GET %s` isn't a collection: %w", route, err)
	}

	var changes []any
	var changed, retyped []string
	for _, f := range e.schema(index)["fields"].([]field) {
		at := slices.IndexFunc(existing.Fields, func(e field) bool { return e.Name == f.Name })
		switch {
		case at < 0:
			changes = append(changes, f)
		case !existing.Fields[at].same(f):
			changes = append(changes, map[string]any{"name": f.Name, "drop": true}, f)
			changed = append(changed, "`"+f.Name+"`")
			if have := existing.Fields[at].Type; have != f.Type {
				retyped = append(retyped, fmt.Sprintf("`%s` from %s to %s", f.Name, have, f.Type))
			}
		}
	}
	if len(changes) == 0 {
		return search.IndexUpToDate, nil
	}
	res, err = e.client().JSON(map[string]any{"fields": changes}).Patch(ctx, route)
	if err == nil && res.Status == 400 {
		// Name only what changed, since Typesense's answer lists every field...
		change := "the type of " + strings.Join(retyped, " and of ")
		if len(retyped) == 0 {
			change = "the settings of " + cmp.Or(strings.Join(changed, ", "), "the fields")
		}
		return search.IndexUpToDate, search.RebuildError("Typesense", index, change)
	}

	return search.IndexUpdated, answered(res, err, "PATCH", route)
}

// create creates the collection with the schema the tags derive.
func (e *Engine) create(ctx context.Context, index *search.Index) error {
	res, err := e.client().JSON(e.schema(index)).Post(ctx, "/collections")
	if err == nil && res.Status == 409 {
		return nil
	}

	return answered(res, err, "POST", "/collections")
}

// field is a field of a collection's schema.
type field struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Facet    bool   `json:"facet"`
	Sort     bool   `json:"sort"`
	Optional bool   `json:"optional"`
	// NumDim is a vector field's dimensions, which Typesense works out
	// for a field it embeds.
	NumDim int `json:"num_dim,omitzero"`
	// Embed says how Typesense embeds the field, or is nil.
	Embed *embed `json:"embed,omitzero"`
}

// embed configures a field that Typesense embeds from other fields.
type embed struct {
	From        []string `json:"from"`
	ModelConfig struct {
		ModelName string `json:"model_name"`
	} `json:"model_config"`
}

// same reports whether the existing field f is the field want. A field that
// Typesense embeds is the same when it embeds the same fields with the same
// model, whatever dimensions Typesense gave it.
func (f field) same(want field) bool {
	if f.Embed != nil || want.Embed != nil {
		return f.Embed != nil && want.Embed != nil && f.Name == want.Name && f.Type == want.Type &&
			slices.Equal(f.Embed.From, want.Embed.From) && f.Embed.ModelConfig == want.Embed.ModelConfig
	}
	f.Embed, want.Embed = nil, nil

	return f == want
}

// schema returns the schema of the collection that SyncIndex and the first
// write create: the collection's name and a field for each tagged field
// other than the key, with its Typesense type, string, int64, float, bool,
// or float[], a facet when it's tagged filter, sort when it's tagged sort,
// and optional when it's a pointer or an embedding. With
// TYPESENSE_EMBEDDING_MODEL, a model without an embedding field gets an
// embedding field that Typesense embeds from the text fields.
func (e *Engine) schema(index *search.Index) map[string]any {
	var fields []field
	for _, f := range index.Fields {
		if f.Column == index.Key.Column || f.Column == "id" {
			continue
		}
		kind := [...]string{search.String: "string", search.Int: "int64", search.Float: "float", search.Bool: "bool", search.Vector: "float[]"}[f.Kind]
		fields = append(fields, field{Name: f.Column, Type: kind, Facet: f.Filter, Sort: f.Sort, Optional: f.Optional, NumDim: f.Dimensions})
	}
	if _, ok := index.Embedding(); !ok && e.settings.EmbeddingModel != "" {
		from := &embed{}
		for _, f := range searched(index) {
			from.From = append(from.From, f.Column)
		}
		from.ModelConfig.ModelName = e.settings.EmbeddingModel
		fields = append(fields, field{Name: nativeField, Type: "float[]", Embed: from})
	}

	return map[string]any{"name": index.Name, "fields": fields}
}

// DeleteIndex deletes the collection called name.
func (e *Engine) DeleteIndex(ctx context.Context, name string) (bool, error) {
	if e.settings.APIKey == "" {
		return false, errNoKey
	}
	route := path(name, "")
	res, err := e.client().Delete(ctx, route)
	if err == nil && res.Status == 404 {
		return false, nil
	}

	return true, answered(res, err, "DELETE", route)
}

// answered returns the error of the request to route, or of Typesense's
// answer when it isn't a success.
func answered(res *httpclient.Response, err error, method, route string) error {
	if err != nil {
		return fmt.Errorf("search: couldn't reach Typesense for `%s %s`: %w", method, route, err)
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

	return fmt.Errorf("search: Typesense answered `%s %s` with HTTP %d: %s", method, route, res.Status, message)
}
