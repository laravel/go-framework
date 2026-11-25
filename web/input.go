package web

import (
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
	files      map[string][]*Upload
	loaded     bool
	err        error
	transforms []func(key string, value any) any
}

// ParseInput reads the request's body: JSON, a form, or a multipart form.
// The router calls it before a route's handler runs, so a body that is
// malformed or too large fails the request before your code sees it. It is
// safe to call again.
//
// On a route that a standard handler answers, the body is the handler's to
// read, so only the query string is input.
func (r *Request) ParseInput() error {
	in := &r.state.input
	if in.loaded {
		return in.err
	}
	in.loaded = true

	body, err := r.readBody()
	if err != nil {
		in.err = err
		return err
	}

	in.transform(body)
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
		for _, value := range values[key] {
			data = assign(data, segments(key), value).(map[string]any)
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

// segments splits a form field's name into its path: user[name] is user and
// name, and tags[] is tags and "".
func segments(name string) []string {
	open := strings.IndexByte(name, '[')
	if open <= 0 || !strings.HasSuffix(name, "]") {
		return []string{name}
	}

	path := []string{name[:open]}
	for part := range strings.SplitSeq(name[open+1:len(name)-1], "][") {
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
		transformMap(data, "", transform)
	}
}

func transformMap(data map[string]any, prefix string, transform func(string, any) any) {
	for key, value := range data {
		data[key] = transformValue(value, prefix+key, transform)
	}
}

func transformValue(value any, key string, transform func(string, any) any) any {
	switch value := value.(type) {
	case map[string]any:
		transformMap(value, key+".", transform)
		return value
	case []any:
		for i, item := range value {
			value[i] = transformValue(item, key+"."+strconv.Itoa(i), transform)
		}
		return value
	default:
		return transform(key, value)
	}
}

// Transform applies a function to every input value, now and when the body
// is read. The function gets a value's dot path and returns the value to
// keep. Middleware uses it to clean input without reading the body early.
func (r *Request) Transform(transform func(key string, value any) any) {
	in := &r.state.input
	in.transforms = append(in.transforms, transform)
	for _, data := range []map[string]any{in.query, in.data} {
		if data != nil {
			transformMap(data, "", transform)
		}
	}
}

// All returns the request's input: the query string merged with the body.
func (r *Request) All() map[string]any {
	return dot.Clone(r.data())
}

// Input returns the input value at key, or nil. The key is a dot path, so
// "user.name" reads a nested field and "tags.0" reads the first of a list.
//
// A value from a form or a query string is a string. A value from a JSON
// body has its JSON type: a number is a float64, except a whole number too
// large for a float64 to hold exactly, which is an int64.
func (r *Request) Input(key string) any {
	value, _ := dot.Get(r.data(), key)

	return value
}

// Query returns the query string's value at key, or "", for a value that
// must not come from the body. Like [Request.Input], it takes a dot path
// and reads the value as middleware such as TrimStrings left it.
func (r *Request) Query(key string) string {
	value, _ := dot.Get(r.queryInput(), key)
	text, _ := value.(string)

	return text
}

// String returns the input at key as a string, or "" when there is none.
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

// Int returns the input at key as an integer, or 0 when it isn't one. For a
// default, use cmp.Or(r.Int("per_page"), 15).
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

// Float returns the input at key as a float64, or 0 when it isn't a number.
// For a default, use cmp.Or(r.Float("max_price"), 100).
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

// Bool reports whether the input at key is true, 1, "1", "true", "on", or
// "yes", which covers checkboxes and JSON alike.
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

// Has reports whether the input has every one of the keys.
func (r *Request) Has(keys ...string) bool {
	data := r.data()

	return !slices.ContainsFunc(keys, func(key string) bool {
		_, ok := dot.Get(data, key)
		return !ok
	})
}

// HasAny reports whether the input has at least one of the keys.
func (r *Request) HasAny(keys ...string) bool {
	return slices.ContainsFunc(keys, func(key string) bool { return r.Has(key) })
}

// Missing reports whether the input lacks key.
func (r *Request) Missing(key string) bool {
	return !r.Has(key)
}

// Filled reports whether the input has key with a value that isn't blank:
// nil, a string of only white space, or an empty list or object.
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

// Only returns the input at the given keys, leaving out those it lacks.
func (r *Request) Only(keys ...string) map[string]any {
	data, only := r.data(), map[string]any{}
	for _, key := range keys {
		if value, ok := dot.Get(data, key); ok {
			dot.Set(only, key, value)
		}
	}

	return dot.Clone(only)
}

// Except returns the input without the given keys.
func (r *Request) Except(keys ...string) map[string]any {
	except := r.All()
	for _, key := range keys {
		dot.Forget(except, key)
	}

	return except
}

// Merge adds values to the input, replacing the keys it already has. It
// reads the body first, so the body can't undo the change.
func (r *Request) Merge(values map[string]any) {
	maps.Copy(r.data(), values)
}

// Replace swaps the whole input for values.
func (r *Request) Replace(values map[string]any) {
	r.data()
	r.state.input.data = values
}

// File returns the uploaded file at key, or nil when there is none.
func (r *Request) File(key string) *Upload {
	if files := r.Files(key); len(files) > 0 {
		return files[0]
	}

	return nil
}

// Files returns the files uploaded at key, as a field named photos[] sends.
func (r *Request) Files(key string) []*Upload {
	r.data()

	return r.state.input.files[key]
}

// HasFile reports whether a file was uploaded at key.
func (r *Request) HasFile(key string) bool {
	return r.File(key) != nil
}
