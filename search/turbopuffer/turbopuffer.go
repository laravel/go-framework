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
// weights. The first write creates a missing namespace. Turbopuffer ranks a
// query by its text or by one attribute, not both, and every search has
// text, so a search with an order fails on it.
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

// maxWindow is the most rows a Turbopuffer query returns, so a search can't
// reach past it.
const maxWindow = 10000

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
	c := httpclient.BaseURL("https://" + cmp.Or(e.settings.Region, "gcp-us-central1") + ".turbopuffer.com").Token(e.settings.APIKey).AcceptJSON()
	if body != nil {
		c = c.JSON(body)
	}
	var res *httpclient.Response
	var err error
	switch method {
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
	rows := make([]map[string]any, len(documents))
	for i, d := range documents {
		rows[i] = maps.Clone(d.Values)
		rows[i]["id"] = d.Values[index.Key.Column]
	}
	_, err := e.send(ctx, "POST", index.Name, "", map[string]any{"upsert_rows": rows, "schema": schema(index)}, false)

	return err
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
	if request.Mode != search.TextSearch {
		return search.Hits{}, fmt.Errorf("search: the Turbopuffer engine doesn't run semantic or hybrid searches yet; search %s with text, or set SEARCH_ENGINE=database", index.Name)
	}
	if len(request.Orders) > 0 {
		return search.Hits{}, fmt.Errorf("search: Turbopuffer can't order a search of namespace %s by `%s`; every search has terms, and Turbopuffer ranks a query by its text or by one attribute, not both, so remove OrderBy, or use another engine", index.Name, request.Orders[0].Column)
	}
	window := request.Offset + request.Limit
	if window > maxWindow {
		return search.Hits{}, fmt.Errorf("search: Turbopuffer returns the first %d matches of a search, and this search of namespace %s asks for matches up to %d; ask for an earlier page", maxWindow, index.Name, window)
	}
	filter, err := filters(index, request.Filters)
	if err != nil {
		return search.Hits{}, err
	}

	query := map[string]any{"rank_by": rankBy(index, request.Terms), "limit": window}
	if filter != nil {
		query["filters"] = filter
	}
	maps.Copy(query, request.Options)
	res, err := e.send(ctx, "POST", index.Name, "/query", query, true)
	if err != nil {
		return search.Hits{}, err
	}
	if res.Status == 404 {
		return search.Hits{Keys: []string{}, Raw: map[string]any{}}, nil
	}
	var found struct {
		Rows []struct {
			ID jsontext.Value `json:"id"`
		} `json:"rows"`
	}
	hits := search.Hits{Keys: []string{}, Raw: map[string]any{}}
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
	if !request.Count {
		return hits, nil
	}

	// The count keeps the documents a BM25 query ranks above zero: those
	// with any of the terms' tokens in a text field...
	var tokens []any
	for _, f := range queried(index) {
		tokens = append(tokens, []any{f.Column, "ContainsAnyToken", request.Terms})
	}
	matching := []any{"Or", tokens}
	if len(tokens) == 1 {
		matching = tokens[0].([]any)
	}
	if filter != nil {
		matching = []any{"And", []any{filter, matching}}
	}
	res, err = e.send(ctx, "POST", index.Name, "/query", map[string]any{"aggregate_by": map[string]any{"count": []any{"Count"}}, "filters": matching}, false)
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

// rankBy returns the BM25 ranking of the terms in the text fields, each
// weighted by its weight.
func rankBy(index *search.Index, terms string) any {
	var ranks []any
	for _, f := range queried(index) {
		rank := []any{f.Column, "BM25", terms}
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

// queried returns the text fields that a search ranks by. Turbopuffer can't
// search the id with BM25, so they don't include a key tagged text.
func queried(index *search.Index) []search.Field {
	var text []search.Field
	for _, f := range index.Text() {
		if f.Column != index.Key.Column && f.Column != "id" {
			text = append(text, f)
		}
	}

	return text
}

// filters returns the Turbopuffer filter that keeps the documents passing
// every filter, or nil without any. A filter on the key compares the
// documents' ids.
func filters(index *search.Index, filters []search.Filter) (any, error) {
	var all []any
	for _, f := range filters {
		column := f.Column
		if column == index.Key.Column {
			column = "id"
		}
		all = append(all, []any{column, [...]string{"Eq", "NotEq", "Lt", "Lte", "Gt", "Gte", "In", "NotIn"}[f.Op], f.Value})
	}
	switch len(all) {
	case 0:
		return nil, nil
	case 1:
		return all[0], nil
	}

	return []any{"And", all}, nil
}

// schema returns the namespace's schema: the type of the id and of each
// tagged field, with full-text search for each text field, which stays
// filterable when it's tagged filter.
func schema(index *search.Index) map[string]any {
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
func (e *Engine) Flush(ctx context.Context, index *search.Index) error {
	return e.DeleteIndex(ctx, index.Name)
}

// SyncIndex creates the namespace when it's missing and sets its schema.
func (e *Engine) SyncIndex(ctx context.Context, index *search.Index) error {
	_, err := e.send(ctx, "POST", index.Name, "", map[string]any{"create_namespace": true, "schema": schema(index)}, false)

	return err
}

// DeleteIndex deletes the namespace called name. It deletes only that
// namespace.
func (e *Engine) DeleteIndex(ctx context.Context, name string) error {
	_, err := e.send(ctx, "DELETE", name, "", nil, true)

	return err
}
