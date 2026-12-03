package web

import (
	"encoding/json/jsontext"
	"maps"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// input holds a request's parsed body and query parameters separately. The
// body is read the first time ParseInput runs; the query string is parsed on
// demand when Query runs.
type input struct {
	query      map[string]any
	data       map[string]any
	numberText map[jsontext.Pointer]string
	files      map[jsontext.Pointer][]*Upload
	loaded     bool
	err        error
	transforms []func(key string, value any) any
}

// ParseInput reads and parses the request body (JSON, URL-encoded form, or
// multipart form). The router calls ParseInput before running a route's
// handler so malformed or oversized bodies fail early. Calling ParseInput more
// than once returns the cached result.
//
// On routes handled by a standard [http.Handler], ParseInput leaves the body
// unread for the handler.
func (r *Request) ParseInput() error {
	in := &r.state.input
	if in.loaded {
		return in.err
	}
	in.loaded = true

	if err := r.checkQueryLimit(); err != nil {
		in.err = err
		return err
	}

	body, err := r.readBody()
	if err != nil {
		in.err = err
		return err
	}

	for _, transform := range in.transforms {
		transformMap(body, "", "", in.trackNumberChanges(transform))
	}
	// A request without a body has no data. Leaving it nil keeps a bodyless
	// GET, health check, or static request from allocating an empty map.
	in.data = body

	return nil
}

func (r *Request) checkQueryLimit() error {
	if r.URL.RawQuery != "" {
		if limit := r.state.limits.Fields; limit >= 0 && strings.Count(r.URL.RawQuery, "&") >= limit {
			return tooManyFields(limit)
		}
	}

	return nil
}

// queryData returns the parsed query string input without reading the body.
func (r *Request) queryData() (map[string]any, error) {
	if err := r.checkQueryLimit(); err != nil {
		return nil, err
	}

	in := &r.state.input
	if in.query == nil {
		in.query = nest(r.URL.Query())
		in.transform(in.query)
	}

	return in.query, nil
}

// data returns the parsed body input, or nil when the body is empty or could
// not be read. Reading a nil map is safe.
func (r *Request) data() map[string]any {
	if err := r.ParseInput(); err != nil {
		return nil
	}

	return r.state.input.data
}

// nest turns form values into nested input: user[name] becomes the name key
// of the user map, tags[] appends to the tags list, and items[0] and
// items[1] become a list too.
func nest(values url.Values) map[string]any {
	data := map[string]any{}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		path := segments(key)
		if len(path) == 0 {
			continue
		}
		for _, value := range values[key] {
			data = assign(data, path, value).(map[string]any)
		}
	}
	for key, value := range data {
		data[key] = indexed(value)
	}

	return data
}

// indexed turns each map under value whose keys are exactly 0 to n-1 into a
// list in index order. A map with any other keys, such as rows 0 and 2 of a
// form, stays a map, so an error on items.2 still names the field it sent.
func indexed(value any) any {
	switch value := value.(type) {
	case []any:
		for i, item := range value {
			value[i] = indexed(item)
		}
		return value
	case map[string]any:
		for key, item := range value {
			value[key] = indexed(item)
		}
		list := make([]any, len(value))
		for i := range list {
			item, ok := value[strconv.Itoa(i)]
			if !ok {
				return value
			}
			list[i] = item
		}
		return list
	}

	return value
}

// maxInputNesting is the deepest bracket nesting a form or query key may have,
// matching PHP's max_input_nesting_level. Without a cap, a single 2 MiB body
// nests over a million levels deep, growing goroutine stacks by hundreds of
// megabytes and triggering quadratic allocation in input transforms.
const maxInputNesting = 64

// segments splits a form field's name into its path: user[name] is user and
// name, and tags[] is tags and "". A field without a name, and keys nested
// deeper than maxInputNesting, return nil so callers drop them.
func segments(name string) []string {
	if name == "" {
		return nil
	}
	open := strings.IndexByte(name, '[')
	if open <= 0 || !strings.HasSuffix(name, "]") {
		return []string{name}
	}

	path := []string{name[:open]}
	for part := range strings.SplitSeq(name[open+1:len(name)-1], "][") {
		if len(path) > maxInputNesting {
			return nil
		}
		path = append(path, part)
	}

	return path
}

func assign(current any, path []string, value any) any {
	if len(path) == 0 {
		return value
	}

	if path[0] == "" {
		list, _ := current.([]any)
		return append(list, assign(nil, path[1:], value))
	}

	node, ok := current.(map[string]any)
	if !ok {
		node = map[string]any{}
	}
	node[path[0]] = assign(node[path[0]], path[1:], value)

	return node
}

func (in *input) transform(data map[string]any) {
	for _, transform := range in.transforms {
		transformMap(data, "", "", func(key string, _ jsontext.Pointer, value any) any {
			return transform(key, value)
		})
	}
}

func transformMap(data map[string]any, prefix string, ptr jsontext.Pointer, transform func(string, jsontext.Pointer, any) any) {
	for key, value := range data {
		data[key] = transformValue(value, prefix+key, ptr.AppendToken(key), transform)
	}
}

func transformValue(value any, key string, ptr jsontext.Pointer, transform func(string, jsontext.Pointer, any) any) any {
	switch value := value.(type) {
	case map[string]any:
		transformMap(value, key+".", ptr, transform)
		return value
	case []any:
		for i, item := range value {
			index := strconv.Itoa(i)
			value[i] = transformValue(item, key+"."+index, ptr.AppendToken(index), transform)
		}
		return value
	default:
		return transform(key, ptr, value)
	}
}

func (in *input) trackNumberChanges(transform func(string, any) any) func(string, jsontext.Pointer, any) any {
	return func(key string, ptr jsontext.Pointer, value any) any {
		changed := transform(key, value)
		if _, tracked := in.numberText[ptr]; tracked {
			before, wasNumber := value.(float64)
			after, isNumber := changed.(float64)
			if wasNumber && (!isNumber || math.Float64bits(before) != math.Float64bits(after)) {
				delete(in.numberText, ptr)
			}
		}
		return changed
	}
}

// Transform registers a function that runs on every input value (both query
// parameters and body fields), for already-parsed input and when the body or
// query is later parsed. The callback receives each value's dot path and
// returns the replacement value. Input middleware such as TrimStrings uses
// Transform without reading the body early.
func (r *Request) Transform(transform func(key string, value any) any) {
	in := &r.state.input
	in.transforms = append(in.transforms, transform)
	transformMap(in.query, "", "", func(key string, _ jsontext.Pointer, value any) any {
		return transform(key, value)
	})
	transformMap(in.data, "", "", in.trackNumberChanges(transform))
}
