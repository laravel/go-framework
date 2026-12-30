package ai

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Schema describes a JSON Schema document used for structured output and tool
// input definitions.
type Schema struct {
	Name        string
	Description string
	Raw         map[string]any
	order       schemaOrder
}

// Keep declaration order separate so applications can still inspect and edit Raw as plain maps.
type schemaOrder struct {
	names    []string
	children map[string]*schemaOrder
}

func (o *schemaOrder) child(key string) *schemaOrder {
	if o.children == nil {
		o.children = make(map[string]*schemaOrder)
	}
	child := new(schemaOrder)
	o.children[key] = child
	return child
}

// SchemaProvider may be implemented by a custom Go type to supply its own JSON
// Schema instead of using struct-tag reflection.
type SchemaProvider interface {
	Schema() Schema
}

// SchemaOf builds a JSON [Schema] for T from struct tags (`json`,
// `description`, and `ai`) or by calling [SchemaProvider.Schema].
//
// Supported `ai` tag constraints:
//   - `min=N`, `max=N` (numeric minimum/maximum, or string/slice min/max length)
//   - `min_len=N`, `max_len=N` (string rune count or slice length)
//   - `pattern=REGEX` (Go regular expression matched against strings)
//   - `enum=a|b|c` (allowed string values)
//   - `required` / `optional`
func SchemaOf[T any]() (Schema, error) {
	return schemaForType(reflect.TypeFor[T]())
}

// MustSchemaOf is like [SchemaOf] and panics on invalid struct tags or regexes.
func MustSchemaOf[T any]() Schema {
	s, err := SchemaOf[T]()
	if err != nil {
		panic(err)
	}

	return s
}

func schemaForType(t reflect.Type) (Schema, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if s, ok := customSchema(t); ok {
		return s, nil
	}

	var order schemaOrder
	raw, err := buildSchemaNode(t, map[reflect.Type]bool{}, &order)
	if err != nil {
		return Schema{}, err
	}
	name := sanitizeSchemaName(t.Name())
	if name == "" {
		name = "output"
	}

	return Schema{Name: name, Raw: raw, order: order}, nil
}

func sanitizeSchemaName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}

	return b.String()
}

func customSchema(t reflect.Type) (Schema, bool) {
	if t.Implements(reflect.TypeFor[SchemaProvider]()) {
		return reflect.New(t).Elem().Interface().(SchemaProvider).Schema(), true
	}
	if reflect.PointerTo(t).Implements(reflect.TypeFor[SchemaProvider]()) {
		return reflect.New(t).Interface().(SchemaProvider).Schema(), true
	}
	return Schema{}, false
}

func buildSchemaNode(t reflect.Type, seen map[reflect.Type]bool, order *schemaOrder) (map[string]any, error) {
	if s, ok := customSchema(t); ok {
		*order = s.order
		return cloneMap(s.Raw), nil
	}

	switch t.Kind() {
	case reflect.Pointer:
		inner, err := buildSchemaNode(t.Elem(), seen, order)
		if err != nil {
			return nil, err
		}
		return makeNullable(inner), nil
	case reflect.String:
		return map[string]any{"type": "string"}, nil
	case reflect.Bool:
		return map[string]any{"type": "boolean"}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}, nil
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}, nil
	case reflect.Slice, reflect.Array:
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			return map[string]any{"type": "string"}, nil
		}
		item, err := buildSchemaNode(t.Elem(), seen, order.child("items"))
		if err != nil {
			return nil, err
		}
		node := map[string]any{
			"type":  "array",
			"items": item,
		}
		if t.Kind() == reflect.Array {
			node["minItems"] = t.Len()
			node["maxItems"] = t.Len()
		}
		return node, nil
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return nil, fmt.Errorf("ai: schema map key must be string, got %s", t.Key())
		}
		val, err := buildSchemaNode(t.Elem(), seen, order.child("additionalProperties"))
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"type":                 "object",
			"additionalProperties": val,
		}, nil
	case reflect.Interface:
		return map[string]any{}, nil
	case reflect.Struct:
		if t.PkgPath() == "time" && t.Name() == "Time" {
			return map[string]any{"type": "string", "format": "date-time"}, nil
		}
		if seen[t] {
			return map[string]any{"type": "object"}, nil
		}
		seen[t] = true
		defer delete(seen, t)

		props := map[string]any{}
		required := []string{}
		if err := collectStructFields(t, props, &required, seen, order.child("properties")); err != nil {
			return nil, err
		}
		node := map[string]any{
			"type":                 "object",
			"properties":           props,
			"additionalProperties": false,
		}
		if len(required) > 0 {
			node["required"] = required
		}
		return node, nil
	default:
		return nil, fmt.Errorf("ai: unsupported schema type %s", t)
	}
}

func collectStructFields(t reflect.Type, props map[string]any, required *[]string, seen map[reflect.Type]bool, order *schemaOrder) error {
	for field := range t.Fields() {
		if !field.IsExported() {
			continue
		}
		if field.Anonymous {
			ft := field.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct && field.Tag.Get("json") == "" {
				if err := collectStructFields(ft, props, required, seen, order); err != nil {
					return err
				}
				continue
			}
		}

		name, omitempty, skip := parseJSONTag(field)
		if skip {
			continue
		}

		ft := field.Type
		optional := ft.Kind() == reflect.Pointer || omitempty
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}

		node, err := buildSchemaNode(ft, seen, order.child(name))
		if err != nil {
			return fmt.Errorf("ai: field %s.%s: %w", t.Name(), field.Name, err)
		}
		if desc := field.Tag.Get("description"); desc != "" {
			node["description"] = desc
		}

		reqOverride, err := applyAITag(node, ft, field.Tag.Get("ai"))
		if err != nil {
			return fmt.Errorf("ai: field %s.%s: %w", t.Name(), field.Name, err)
		}
		if reqOverride != nil {
			optional = !*reqOverride
		}

		if _, exists := props[name]; !exists {
			order.names = append(order.names, name)
		}
		props[name] = node
		if !optional {
			*required = append(*required, name)
		}
	}

	return nil
}

func parseJSONTag(field reflect.StructField) (name string, omitempty, skip bool) {
	tag := field.Tag.Get("json")
	if tag == "-" {
		return "", false, true
	}
	parts := strings.Split(tag, ",")
	name = parts[0]
	if name == "" {
		name = field.Name
	}
	for _, opt := range parts[1:] {
		if opt == "omitempty" || opt == "omitzero" {
			omitempty = true
		}
	}

	return name, omitempty, false
}

func applyAITag(node map[string]any, ft reflect.Type, tag string) (*bool, error) {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return nil, nil
	}
	var reqOverride *bool
	for part := range strings.SplitSeq(tag, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, val, hasVal := strings.Cut(part, "=")
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)

		switch key {
		case "required":
			v := true
			reqOverride = &v
		case "optional":
			v := false
			reqOverride = &v
		case "enum":
			if !hasVal || val == "" {
				return nil, fmt.Errorf("invalid ai tag %q: enum needs values separated by |", part)
			}
			opts := strings.Split(val, "|")
			enums := make([]any, len(opts))
			for i, opt := range opts {
				enums[i] = opt
			}
			node["enum"] = enums
		case "pattern":
			if !hasVal || val == "" {
				return nil, fmt.Errorf("invalid ai tag %q: pattern requires a regex", part)
			}
			if _, err := regexp.Compile(val); err != nil {
				return nil, fmt.Errorf("invalid ai pattern %q: %w", val, err)
			}
			node["pattern"] = val
		case "min":
			if !hasVal {
				return nil, fmt.Errorf("invalid ai tag %q: min requires a number", part)
			}
			n, err := strconv.ParseFloat(val, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid ai min %q: %w", val, err)
			}
			switch ft.Kind() {
			case reflect.String:
				node["minLength"] = int(n)
			case reflect.Slice, reflect.Array:
				node["minItems"] = int(n)
			default:
				node["minimum"] = n
			}
		case "max":
			if !hasVal {
				return nil, fmt.Errorf("invalid ai tag %q: max requires a number", part)
			}
			n, err := strconv.ParseFloat(val, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid ai max %q: %w", val, err)
			}
			switch ft.Kind() {
			case reflect.String:
				node["maxLength"] = int(n)
			case reflect.Slice, reflect.Array:
				node["maxItems"] = int(n)
			default:
				node["maximum"] = n
			}
		case "min_len":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("invalid ai min_len %q", val)
			}
			if ft.Kind() == reflect.Slice || ft.Kind() == reflect.Array {
				node["minItems"] = n
			} else {
				node["minLength"] = n
			}
		case "max_len":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("invalid ai max_len %q", val)
			}
			if ft.Kind() == reflect.Slice || ft.Kind() == reflect.Array {
				node["maxItems"] = n
			} else {
				node["maxLength"] = n
			}
		default:
			return nil, fmt.Errorf("unknown ai tag option %q", key)
		}
	}

	return reqOverride, nil
}

func makeNullable(node map[string]any) map[string]any {
	out := cloneMap(node)
	switch typ := out["type"].(type) {
	case string:
		out["type"] = []any{typ, "null"}
	case []any:
		if !slices.Contains(typ, any("null")) {
			out["type"] = append(slices.Clone(typ), "null")
		}
	}
	if values, ok := out["enum"].([]any); ok && !slices.Contains(values, nil) {
		out["enum"] = append(values, nil)
	}

	return out
}

type schemaProperties struct {
	names  []string
	values map[string]any
}

func (p schemaProperties) MarshalJSONTo(enc *jsontext.Encoder) error {
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return err
	}
	for _, name := range p.names {
		if err := enc.WriteToken(jsontext.String(name)); err != nil {
			return err
		}
		if err := json.MarshalEncode(enc, p.values[name]); err != nil {
			return err
		}
	}

	return enc.WriteToken(jsontext.EndObject)
}

func propertiesOf(node map[string]any) schemaProperties {
	if props, ok := node["properties"].(schemaProperties); ok {
		return props
	}
	props, _ := node["properties"].(map[string]any)
	return schemaProperties{slices.Sorted(maps.Keys(props)), props}
}

func (s Schema) providerSchema() map[string]any {
	node := cloneMap(s.Raw)
	s.order.apply(node)
	return node
}

func (o schemaOrder) apply(node map[string]any) {
	for key, child := range o.children {
		values, ok := node[key].(map[string]any)
		if !ok {
			continue
		}
		child.apply(values)
		if len(child.names) > 0 {
			node[key] = schemaProperties{child.propertyNames(values), values}
		}
	}
}

// Raw may omit declared fields or include new ones without a declaration order.
func (o schemaOrder) propertyNames(props map[string]any) []string {
	names := make([]string, 0, len(props))
	for _, name := range o.names {
		if _, ok := props[name]; ok {
			names = append(names, name)
		}
	}
	if len(names) < len(props) {
		start := len(names)
		for name := range props {
			if _, known := o.children[name]; !known {
				names = append(names, name)
			}
		}
		slices.Sort(names[start:])
	}

	return names
}

func stripSchemaKeywords(node map[string]any, keywords ...string) {
	for _, key := range keywords {
		delete(node, key)
	}
	for _, v := range propertiesOf(node).values {
		if sub, ok := v.(map[string]any); ok {
			stripSchemaKeywords(sub, keywords...)
		}
	}
	if items, ok := node["items"].(map[string]any); ok {
		stripSchemaKeywords(items, keywords...)
	}
}

// strictSchema keeps the original schema if strict mode would lose information.
func (s Schema) strictSchema() (map[string]any, bool) {
	out := s.providerSchema()
	if !normalizeStrictNode(out) {
		return s.providerSchema(), false
	}

	return out, true
}

func normalizeStrictNode(node map[string]any) bool {
	branches, _ := node["anyOf"].([]any)
	strict := node["type"] != nil || node["$ref"] != nil || len(branches) > 0
	if additional, ok := node["additionalProperties"]; ok && additional != false {
		strict = false
	}

	if props := propertiesOf(node); props.values != nil {
		reqSet := map[string]bool{}
		for _, k := range requiredKeys(node) {
			reqSet[k] = true
		}
		for k, value := range props.values {
			prop, ok := value.(map[string]any)
			if !ok {
				strict = false
				continue
			}
			if !normalizeStrictNode(prop) {
				strict = false
			}
			if !reqSet[k] {
				props.values[k] = makeNullable(prop)
			}
		}
		node["required"] = props.names
		node["additionalProperties"] = false
	} else if node["type"] != nil && allowsType(node, "object") && node["additionalProperties"] != false {
		strict = false
	}
	if items, ok := node["items"].(map[string]any); ok && !normalizeStrictNode(items) {
		strict = false
	}
	for _, branch := range branches {
		if sub, ok := branch.(map[string]any); !ok || !normalizeStrictNode(sub) {
			strict = false
		}
	}
	defs, _ := node["$defs"].(map[string]any)
	for _, def := range defs {
		if sub, ok := def.(map[string]any); !ok || !normalizeStrictNode(sub) {
			strict = false
		}
	}

	return strict
}

// validateJSONAgainstSchema validates a raw JSON payload against schema
// constraints before decoding into a Go struct.
func validateJSONAgainstSchema(raw jsontext.Value, schema Schema) error {
	if len(schema.Raw) == 0 {
		return nil
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}

	return validateNode(value, schema.Raw, "$")
}

func validateNode(val any, node map[string]any, path string) error {
	if val == nil {
		if allowsNull(node) {
			return nil
		}
		if _, hasType := node["type"]; hasType {
			return fmt.Errorf("%s: expected non-null value", path)
		}
		return nil
	}

	if enums, ok := node["enum"].([]any); ok && len(enums) > 0 {
		matched := false
		for _, allowed := range enums {
			if reflect.DeepEqual(val, allowed) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("%s: value %v is not one of the allowed enum values", path, val)
		}
	}

	switch v := val.(type) {
	case string:
		if !allowsType(node, "string") {
			return fmt.Errorf("%s: unexpected string", path)
		}
		runes := utf8.RuneCountInString(v)
		if minLen, ok := asInt(node["minLength"]); ok && runes < minLen {
			return fmt.Errorf("%s: string length %d is below minimum %d", path, runes, minLen)
		}
		if maxLen, ok := asInt(node["maxLength"]); ok && runes > maxLen {
			return fmt.Errorf("%s: string length %d exceeds maximum %d", path, runes, maxLen)
		}
		if pat, ok := node["pattern"].(string); ok && pat != "" {
			re, err := regexp.Compile(pat)
			if err != nil {
				return fmt.Errorf("%s: invalid pattern %q: %w", path, pat, err)
			}
			if !re.MatchString(v) {
				return fmt.Errorf("%s: string %q does not match pattern %q", path, v, pat)
			}
		}
	case float64:
		if allowsType(node, "integer") && !allowsType(node, "number") && math.Trunc(v) != v {
			return fmt.Errorf("%s: expected integer, got %v", path, v)
		}
		if !allowsType(node, "number") && !allowsType(node, "integer") {
			return fmt.Errorf("%s: unexpected number", path)
		}
		if minVal, ok := asFloat(node["minimum"]); ok && v < minVal {
			return fmt.Errorf("%s: value %v is below minimum %v", path, v, minVal)
		}
		if maxVal, ok := asFloat(node["maximum"]); ok && v > maxVal {
			return fmt.Errorf("%s: value %v exceeds maximum %v", path, v, maxVal)
		}
	case bool:
		if !allowsType(node, "boolean") {
			return fmt.Errorf("%s: unexpected boolean", path)
		}
	case []any:
		if !allowsType(node, "array") {
			return fmt.Errorf("%s: unexpected array", path)
		}
		if minItems, ok := asInt(node["minItems"]); ok && len(v) < minItems {
			return fmt.Errorf("%s: array length %d is below minimum %d", path, len(v), minItems)
		}
		if maxItems, ok := asInt(node["maxItems"]); ok && len(v) > maxItems {
			return fmt.Errorf("%s: array length %d exceeds maximum %d", path, len(v), maxItems)
		}
		if itemNode, ok := node["items"].(map[string]any); ok {
			for i, elem := range v {
				if err := validateNode(elem, itemNode, fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
		}
	case map[string]any:
		if !allowsType(node, "object") {
			return fmt.Errorf("%s: unexpected object", path)
		}
		required := requiredKeys(node)
		for _, reqKey := range required {
			if _, present := v[reqKey]; !present {
				return fmt.Errorf("%s.%s: missing required field", path, reqKey)
			}
		}
		props, _ := node["properties"].(map[string]any)
		for k, fieldVal := range v {
			if propNode, ok := props[k].(map[string]any); ok {
				if fieldVal == nil && !slices.Contains(required, k) {
					continue
				}
				if err := validateNode(fieldVal, propNode, path+"."+k); err != nil {
					return err
				}
			} else if ap, hasAP := node["additionalProperties"].(bool); hasAP && !ap && len(props) > 0 {
				return fmt.Errorf("%s.%s: unknown field", path, k)
			}
		}
	}

	return nil
}

func allowsType(node map[string]any, want string) bool {
	typ, ok := node["type"]
	if !ok {
		return true
	}
	switch t := typ.(type) {
	case string:
		return t == want
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok && s == want {
				return true
			}
		}
		return false
	case []string:
		return slices.Contains(t, want)
	default:
		return true
	}
}

func allowsNull(node map[string]any) bool {
	return allowsType(node, "null")
}

func requiredKeys(node map[string]any) []string {
	switch req := node["required"].(type) {
	case []string:
		return req
	case []any:
		out := make([]string, 0, len(req))
		for _, item := range req {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}

func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

func cloneMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		switch nested := v.(type) {
		case map[string]any:
			out[k] = cloneMap(nested)
		case []any:
			cp := make([]any, len(nested))
			for i, elem := range nested {
				if m, ok := elem.(map[string]any); ok {
					cp[i] = cloneMap(m)
				} else {
					cp[i] = elem
				}
			}
			out[k] = cp
		case []string:
			out[k] = slices.Clone(nested)
		default:
			out[k] = v
		}
	}

	return out
}
