package web

import (
	"encoding/json/jsontext"
	"fmt"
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
	query            map[string]any
	data             map[string]any
	numberText       map[jsontext.Pointer]string
	files            map[jsontext.Pointer][]*Upload
	loaded           bool
	inlineCount      uint8
	err              error
	inlineTransforms [2]func(key string, value any) any
	// transforms holds all transforms once more than len(inlineTransforms)
	// are registered. It is never self-referential and always replaced with
	// a fresh slice on append so copying state by value is safe.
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

	if len(body) > 0 {
		in.applyTransforms(body, len(in.numberText) > 0)
	}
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
		nested, err := nest(r.URL.Query(), *r.state.limits)
		if err != nil {
			return nil, err
		}
		in.query = nested
		in.applyTransforms(in.query, false)
	}

	return in.query, nil
}

// data returns the parsed body input, or an empty map when the body could not
// be read.
func (r *Request) data() map[string]any {
	if err := r.ParseInput(); err != nil {
		return map[string]any{}
	}

	return r.state.input.data
}

// nest turns form values into nested input: user[name] becomes the name key
// of the user map, tags[] appends to the tags list, and items[0] and
// items[1] become a list too. It bounds nested container creation so bracket
// keys cannot multiply a small body into tens of thousands of maps.
func nest(values url.Values, limits Limits) (map[string]any, error) {
	data := make(map[string]any, len(values))
	var segBuf [8]string
	hasNested := false
	maxContainers := maxFormContainers(limits.Fields)
	maxKeyBytes := maxJSONKeyBytes(limits.Body)
	containers := 0
	var keyBytes int64

	for _, key := range slices.Sorted(maps.Keys(values)) {
		if key == "" {
			continue
		}
		vals := values[key]
		if len(vals) == 0 {
			continue
		}
		open := strings.IndexByte(key, '[')
		if open <= 0 || !strings.HasSuffix(key, "]") {
			data[key] = vals[len(vals)-1]
			continue
		}
		hasNested = true
		path := segmentsInto(segBuf[:0], key, open)
		if len(path) == 0 {
			continue
		}
		for _, value := range vals {
			var err error
			var next any
			next, err = assign(data, path, value, &containers, maxContainers, &keyBytes, maxKeyBytes)
			if err != nil {
				return nil, err
			}
			data = next.(map[string]any)
		}
	}
	if hasNested {
		for key, value := range data {
			data[key] = indexed(value)
		}
	}

	return data, nil
}

const minFormContainers = 256

func maxFormContainers(maxFields int) int {
	if maxFields < 0 {
		return -1
	}
	if maxFields > math.MaxInt/4 {
		return math.MaxInt
	}

	return max(maxFields*4, minFormContainers)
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
		if len(value) == 0 {
			return value
		}
		if _, ok := value["0"]; !ok {
			return value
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

// maxInputNesting caps the bracket nesting depth of a form or query key.
// Without a cap, a single 2 MiB body nests over a million levels deep,
// growing goroutine stacks by hundreds of megabytes and triggering quadratic
// allocation in input transforms.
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

	return segmentsInto(nil, name, open)
}

func segmentsInto(dst []string, name string, open int) []string {
	path := append(dst, name[:open])
	rest := name[open+1 : len(name)-1]
	for {
		idx := strings.Index(rest, "][")
		if len(path) > maxInputNesting {
			return nil
		}
		if idx < 0 {
			return append(path, rest)
		}
		path = append(path, rest[:idx])
		rest = rest[idx+2:]
	}
}

func assign(current any, path []string, value any, containers *int, maxContainers int, keyBytes *int64, maxKeyBytes int64) (any, error) {
	if len(path) == 0 {
		return value, nil
	}

	if path[0] == "" {
		list, existed := current.([]any)
		if !existed {
			if err := chargeFormContainer(containers, maxContainers, keyBytes, maxKeyBytes, jsonArrayOverhead); err != nil {
				return nil, err
			}
		}
		child, err := assign(nil, path[1:], value, containers, maxContainers, keyBytes, maxKeyBytes)
		if err != nil {
			return nil, err
		}

		return append(list, child), nil
	}

	node, ok := current.(map[string]any)
	if !ok {
		if err := chargeFormContainer(containers, maxContainers, keyBytes, maxKeyBytes, jsonObjectOverhead); err != nil {
			return nil, err
		}
		node = map[string]any{}
	}
	child, err := assign(node[path[0]], path[1:], value, containers, maxContainers, keyBytes, maxKeyBytes)
	if err != nil {
		return nil, err
	}
	node[path[0]] = child

	return node, nil
}

func chargeFormContainer(containers *int, maxContainers int, keyBytes *int64, maxKeyBytes, overhead int64) error {
	*containers++
	if maxContainers >= 0 && *containers > maxContainers {
		return postTooLarge("the form's nested keys create too many containers (Limits.Fields)")
	}
	if maxKeyBytes >= 0 {
		*keyBytes += overhead
		if *keyBytes > maxKeyBytes {
			return postTooLarge(fmt.Sprintf("the form's nested keys exceed their %s limit (Limits.Body)", size(maxKeyBytes)))
		}
	}

	return nil
}

func (in *input) transformList() []func(key string, value any) any {
	if len(in.transforms) > 0 {
		return in.transforms
	}

	return in.inlineTransforms[:in.inlineCount]
}

func (in *input) applyTransforms(data map[string]any, trackNumbers bool) {
	transforms := in.transformList()
	if len(data) == 0 || len(transforms) == 0 {
		return
	}
	var pathBuf [64]byte
	transformMap(data, pathBuf[:0], "", transforms, trackNumbers, in.numberText)
}

func transformMap(data map[string]any, path []byte, ptr jsontext.Pointer, transforms []func(string, any) any, trackNumbers bool, numberText map[jsontext.Pointer]string) {
	baseLen := len(path)
	for key, value := range data {
		var childPtr jsontext.Pointer
		if trackNumbers {
			childPtr = appendPointerToken(ptr, key)
		}
		childPath := path[:baseLen]
		if baseLen > 0 {
			childPath = append(childPath, '.')
		}
		childPath = append(childPath, key...)
		data[key] = transformValue(value, childPath, childPtr, transforms, trackNumbers, numberText)
	}
}

func transformValue(value any, path []byte, ptr jsontext.Pointer, transforms []func(string, any) any, trackNumbers bool, numberText map[jsontext.Pointer]string) any {
	switch value := value.(type) {
	case map[string]any:
		transformMap(value, path, ptr, transforms, trackNumbers, numberText)
		return value
	case []any:
		baseLen := len(path)
		for i, item := range value {
			var childPtr jsontext.Pointer
			if trackNumbers {
				childPtr = ptr + "/" + jsontext.Pointer(strconv.Itoa(i))
			}
			childPath := path[:baseLen]
			if baseLen > 0 {
				childPath = append(childPath, '.')
			}
			childPath = strconv.AppendInt(childPath, int64(i), 10)
			value[i] = transformValue(item, childPath, childPtr, transforms, trackNumbers, numberText)
		}
		return value
	default:
		key := string(path)
		current := value
		for i, transform := range transforms {
			changed := transform(key, current)
			if trackNumbers {
				if _, tracked := numberText[ptr]; tracked {
					before, wasNumber := current.(float64)
					after, isNumber := changed.(float64)
					if wasNumber && (!isNumber || math.Float64bits(before) != math.Float64bits(after)) {
						delete(numberText, ptr)
					}
				}
			}
			current = changed
			if i+1 < len(transforms) {
				switch current.(type) {
				case map[string]any, []any:
					return transformValue(current, path, ptr, transforms[i+1:], trackNumbers, numberText)
				}
			}
		}

		return current
	}
}

func appendPointerToken(ptr jsontext.Pointer, token string) jsontext.Pointer {
	if !strings.ContainsAny(token, "~/") {
		return ptr + "/" + jsontext.Pointer(token)
	}

	return ptr.AppendToken(token)
}

// Transform registers a function that runs on every input value (both query
// parameters and body fields), for already-parsed input and when the body or
// query is later parsed. The callback receives each value's dot path and
// returns the replacement value. Input middleware such as TrimStrings uses
// Transform without reading the body early.
func (r *Request) Transform(transform func(key string, value any) any) {
	in := &r.state.input
	if len(in.transforms) == 0 && int(in.inlineCount) < len(in.inlineTransforms) {
		in.inlineTransforms[in.inlineCount] = transform
		in.inlineCount++
	} else {
		cur := in.transformList()
		next := make([]func(key string, value any) any, len(cur)+1)
		copy(next, cur)
		next[len(cur)] = transform
		in.transforms = next
	}
	if len(in.query) > 0 || len(in.data) > 0 {
		one := [1]func(string, any) any{transform}
		var pathBuf [64]byte
		if len(in.query) > 0 {
			transformMap(in.query, pathBuf[:0], "", one[:], false, nil)
		}
		if len(in.data) > 0 {
			transformMap(in.data, pathBuf[:0], "", one[:], len(in.numberText) > 0, in.numberText)
		}
	}
}
