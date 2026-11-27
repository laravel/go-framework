package web

import (
	"encoding/json/jsontext"
	"maps"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/internal/dot"
)

// input is a request's query and body, merged. The body is read the first
// time something asks for input.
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
// multipart form) and merges it over query parameters. The router calls
// ParseInput before running a route's handler so malformed or oversized bodies
// fail early. Calling ParseInput more than once returns the cached result.
//
// On routes handled by a standard [http.Handler], ParseInput leaves the body
// unread for the handler and parses only the query string.
func (r *Request) ParseInput() error {
	in := &r.state.input
	if in.loaded {
		return in.err
	}
	in.loaded = true

	if r.URL.RawQuery != "" {
		if limit := r.state.limits.Fields; limit >= 0 && strings.Count(r.URL.RawQuery, "&") >= limit {
			in.err = tooManyFields(limit)
			return in.err
		}
	}

	body, err := r.readBody()
	if err != nil {
		in.err = err
		return err
	}

	for _, transform := range in.transforms {
		transformMap(body, "", "", in.trackNumberChanges(transform))
	}
	in.data = dot.Clone(r.queryInput())
	maps.Copy(in.data, body)

	return nil
}

// queryInput returns the query string's input, which is all the input known
// before the body is read.
func (r *Request) queryInput() map[string]any {
	in := &r.state.input
	if in.query == nil {
		in.query = nest(r.URL.Query())
		in.transform(in.query)
	}

	return in.query
}

// data returns the merged input. A body that can't be read leaves only the
// query, and the router fails the request with the body's error.
func (r *Request) data() map[string]any {
	if err := r.ParseInput(); err != nil {
		return r.queryInput()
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
// name, and tags[] is tags and "". Keys nested deeper than maxInputNesting
// return nil so callers drop them.
func segments(name string) []string {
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

// Transform registers a function that runs on every input value, both for
// already-parsed input and when the body is later parsed. The callback
// receives each value's dot path and returns the replacement value. Input
// middleware such as TrimStrings uses Transform without reading the body
// early.
func (r *Request) Transform(transform func(key string, value any) any) {
	in := &r.state.input
	in.transforms = append(in.transforms, transform)
	transformMap(in.query, "", "", func(key string, _ jsontext.Pointer, value any) any {
		return transform(key, value)
	})
	transformMap(in.data, "", "", in.trackNumberChanges(transform))
}

// All returns a deep copy of the merged query string and body input.
func (r *Request) All() map[string]any {
	return dot.Clone(r.data())
}

// Input returns the value at the dot-separated path key from the merged query
// and body input, or nil if absent. For example, "user.name" reads a nested
// field and "tags.0" reads the first item of a list.
//
// Values from forms and query strings are strings. Values from JSON bodies
// keep their JSON types, except whole numbers outside float64's exact integer
// range (beyond ±2^53), which decode as int64.
func (r *Request) Input(key string) any {
	value, _ := dot.Get(r.data(), key)

	return value
}

// Query returns the string value at the dot-separated path key from the query
// string only, or "" if absent. Input transforms such as TrimStrings apply to
// query values as well.
func (r *Request) Query(key string) string {
	value, _ := dot.Get(r.queryInput(), key)
	text, _ := value.(string)

	return text
}

// String returns the input at key formatted as a string, or "" if absent or
// not a scalar value.
func (r *Request) String(key string) string {
	switch value := r.Input(key).(type) {
	case string:
		return value
	case float64:
		return strconv.FormatFloat(value, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(value, 10)
	case bool:
		return strconv.FormatBool(value)
	}

	return ""
}

// Int returns the input at key as an int, or 0 if absent or not a whole
// number. Use cmp.Or(r.Int("per_page"), 15) to apply a default.
func (r *Request) Int(key string) int {
	switch value := r.Input(key).(type) {
	case string:
		number, _ := strconv.Atoi(strings.TrimSpace(value))
		return number
	case float64:
		if value == float64(int(value)) {
			return int(value)
		}
	case int64:
		return int(value)
	}

	return 0
}

// Float returns the input at key as a finite float64, or 0 if absent or not a
// number. Use cmp.Or(r.Float("max_price"), 100) to apply a default.
func (r *Request) Float(key string) float64 {
	switch value := r.Input(key).(type) {
	case string:
		number, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err == nil && !math.IsInf(number, 0) && !math.IsNaN(number) {
			return number
		}
	case float64:
		return value
	case int64:
		return float64(value)
	}

	return 0
}

// Bool reports whether the input at key is truthy: true, 1, "1", "true", "on",
// or "yes" (case-insensitive), covering HTML checkboxes and JSON booleans.
func (r *Request) Bool(key string) bool {
	switch value := r.Input(key).(type) {
	case bool:
		return value
	case float64:
		return value == 1
	case string:
		return slices.Contains([]string{"1", "true", "on", "yes"}, strings.ToLower(value))
	}

	return false
}

// Has reports whether every key in keys is present in the request input.
func (r *Request) Has(keys ...string) bool {
	data := r.data()

	return !slices.ContainsFunc(keys, func(key string) bool {
		_, ok := dot.Get(data, key)
		return !ok
	})
}

// HasAny reports whether at least one key in keys is present in the request
// input.
func (r *Request) HasAny(keys ...string) bool {
	return slices.ContainsFunc(keys, func(key string) bool { return r.Has(key) })
}

// Missing reports whether key is absent from the request input.
func (r *Request) Missing(key string) bool {
	return !r.Has(key)
}

// Filled reports whether key is present and holds a non-blank value (not nil,
// not a whitespace-only string, and not an empty slice or map).
func (r *Request) Filled(key string) bool {
	switch value := r.Input(key).(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(value) != ""
	case []any:
		return len(value) > 0
	case map[string]any:
		return len(value) > 0
	}

	return true
}

// Only returns a copy of the request input containing only the present keys
// from keys.
func (r *Request) Only(keys ...string) map[string]any {
	data, only := r.data(), map[string]any{}
	for _, key := range keys {
		if value, ok := dot.Get(data, key); ok {
			dot.Set(only, key, value)
		}
	}

	return dot.Clone(only)
}

// Except returns a copy of the request input with each key in keys removed.
func (r *Request) Except(keys ...string) map[string]any {
	except := r.All()
	for _, key := range keys {
		dot.Forget(except, key)
	}

	return except
}

// Merge copies values into the request input, overwriting existing keys. It
// parses the body first so later reads do not overwrite the merged values.
func (r *Request) Merge(values map[string]any) {
	maps.Copy(r.data(), values)
	for path := range r.state.input.numberText {
		for key := range path.Tokens() {
			if _, replaced := values[key]; replaced {
				delete(r.state.input.numberText, path)
			}
			break
		}
	}
}

// Replace overwrites the entire parsed request input map with values.
func (r *Request) Replace(values map[string]any) {
	r.data()
	r.state.input.data = values
	r.state.input.numberText = nil
}

// File returns the first [*Upload] submitted under key, or nil if no file was
// uploaded for that key.
func (r *Request) File(key string) *Upload {
	if files := r.Files(key); len(files) > 0 {
		return files[0]
	}

	return nil
}

// Files returns all [*Upload] files submitted under key, such as from a
// multi-file input named "photos[]".
func (r *Request) Files(key string) []*Upload {
	r.data()
	if files := r.state.input.files[jsontext.Pointer("").AppendToken(key)]; len(files) > 0 {
		return files
	}
	var ptr jsontext.Pointer
	for segment := range strings.SplitSeq(key, ".") {
		ptr = ptr.AppendToken(segment)
	}

	return r.state.input.files[ptr]
}

// HasFile reports whether at least one file was uploaded under key.
func (r *Request) HasFile(key string) bool {
	return r.File(key) != nil
}
