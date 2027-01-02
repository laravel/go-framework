package api

import (
	"encoding/json/v2"
	"fmt"
	"math"
	"net/netip"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
	"uuid"

	"go.laravel.com/date"
	"go.laravel.com/internal/apispec"
	"go.laravel.com/internal/dot"
	"go.laravel.com/numeric"
	"go.laravel.com/validation"
)

type schemaRegistry struct {
	schemas map[string]map[string]any
	names   map[reflect.Type]string
	used    map[string]reflect.Type
	active  map[reflect.Type]bool
}

func newSchemaRegistry() *schemaRegistry {
	return &schemaRegistry{
		schemas: map[string]map[string]any{},
		names:   map[reflect.Type]string{},
		used:    map[string]reflect.Type{},
		active:  map[reflect.Type]bool{},
	}
}

var (
	timeType           = reflect.TypeFor[time.Time]()
	dateType           = reflect.TypeFor[date.Date]()
	uuidType           = reflect.TypeFor[uuid.UUID]()
	decimalType        = reflect.TypeFor[numeric.Decimal]()
	schemaProviderType = reflect.TypeFor[SchemaProvider]()
	staticRulesType    = reflect.TypeFor[interface{ Rules() validation.Rules }]()
)

func (r *schemaRegistry) refFor(t reflect.Type) (map[string]any, error) {
	if t == nil {
		return map[string]any{}, nil
	}
	if t.Kind() == reflect.Pointer {
		inner, err := r.refFor(t.Elem())
		if err != nil {
			return nil, err
		}
		return makeNullableSchema(inner), nil
	}
	if dot.Sometimes(t) {
		return r.refFor(t.Field(0).Type)
	}
	if t.Implements(includedMarkerType) {
		elem := reflect.New(t).Elem().Interface().(includedTyper).apiIncludedElemType()
		return r.refFor(elem)
	}
	if custom, ok := customOpenAPISchema(t); ok {
		return custom, nil
	}

	if pagKind, itemType, ok := paginatorInfo(t); ok {
		return r.paginatorSchema(t, pagKind, itemType)
	}

	switch t {
	case timeType:
		return map[string]any{"type": "string", "format": "date-time"}, nil
	case dateType:
		return map[string]any{"type": "string", "format": "date"}, nil
	case uuidType:
		return map[string]any{"type": "string", "format": "uuid"}, nil
	case decimalType:
		return map[string]any{"type": "string", "pattern": `^-?[0-9]+(?:\.[0-9]+)?$`}, nil
	}

	switch t.Kind() {
	case reflect.String:
		return map[string]any{"type": "string"}, nil
	case reflect.Bool:
		return map[string]any{"type": "boolean"}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		s := map[string]any{"type": "integer"}
		if t.Kind() == reflect.Int64 {
			s["format"] = "int64"
		} else if t.Kind() == reflect.Int32 {
			s["format"] = "int32"
		}
		return s, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer", "minimum": 0}, nil
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}, nil
	case reflect.Slice, reflect.Array:
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			return map[string]any{"type": "string", "format": "byte"}, nil
		}
		item, err := r.refFor(t.Elem())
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
			return nil, fmt.Errorf("api: schema map key must be string, got %s", t.Key())
		}
		val, err := r.refFor(t.Elem())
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
		if t.Name() == "" {
			return r.structSchema(t)
		}
		name := r.componentName(t)
		if _, exists := r.schemas[name]; !exists && !r.active[t] {
			r.active[t] = true
			schema, err := r.structSchema(t)
			delete(r.active, t)
			if err != nil {
				return nil, err
			}
			r.schemas[name] = schema
		}
		return map[string]any{"$ref": "#/components/schemas/" + name}, nil
	default:
		return nil, fmt.Errorf("api: unsupported OpenAPI schema type %s", t)
	}
}

func (r *schemaRegistry) componentName(t reflect.Type) string {
	if name, ok := r.names[t]; ok {
		return name
	}
	base := sanitizeComponentName(t.Name())
	if base == "" {
		base = "Object"
	}
	name := base
	if existing, taken := r.used[name]; taken && existing != t {
		pkg := t.PkgPath()
		if i := strings.LastIndex(pkg, "/"); i >= 0 {
			pkg = pkg[i+1:]
		}
		if pkg != "" {
			name = sanitizeComponentName(pkg + "_" + base)
		}
		for n := 2; ; n++ {
			if prev, clash := r.used[name]; !clash || prev == t {
				break
			}
			name = fmt.Sprintf("%s_%d", base, n)
		}
	}
	r.names[t] = name
	r.used[name] = t
	return name
}

func sanitizeComponentName(name string) string {
	var b strings.Builder
	for _, ch := range name {
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-' {
			b.WriteRune(ch)
		} else if ch == '[' || ch == '.' || ch == '/' {
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_")
}

func customOpenAPISchema(t reflect.Type) (map[string]any, bool) {
	if t.Implements(schemaProviderType) {
		return cloneDeepMap(reflect.New(t).Elem().Interface().(SchemaProvider).OpenAPISchema()), true
	}
	if reflect.PointerTo(t).Implements(schemaProviderType) {
		return cloneDeepMap(reflect.New(t).Interface().(SchemaProvider).OpenAPISchema()), true
	}
	return nil, false
}

func (r *schemaRegistry) structSchema(t reflect.Type) (map[string]any, error) {
	if _, isRes := modelTypeOfResource(t); isRes {
		if _, err := resourceMetaFor(t); err != nil {
			return nil, err
		}
	}

	props := map[string]any{}
	required := []string{}
	fieldTypes := map[string]reflect.Type{}
	sometimesFlags := map[string]bool{}

	if err := r.collectStructFields(t, props, &required, fieldTypes, sometimesFlags); err != nil {
		return nil, err
	}

	// Overlay static validation.Rules() constraints if the struct defines Rules().
	applyValidationRulesToObject(t, props, &required, fieldTypes, sometimesFlags)

	node := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		node["required"] = required
	}
	return node, nil
}

func (r *schemaRegistry) collectStructFields(
	t reflect.Type,
	props map[string]any,
	required *[]string,
	fieldTypes map[string]reflect.Type,
	sometimesFlags map[string]bool,
) error {
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		if f.Anonymous && f.Type.Implements(resourceMarkerType) {
			continue
		}
		if f.Anonymous {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct && f.Tag.Get("json") == "" && !dot.Sometimes(ft) && !ft.Implements(includedMarkerType) {
				if err := r.collectStructFields(ft, props, required, fieldTypes, sometimesFlags); err != nil {
					return err
				}
				continue
			}
		}

		name, omitempty, skip := parseJSONTag(f)
		if skip {
			continue
		}

		ft := f.Type
		isSometimes := dot.Sometimes(ft)
		isIncluded := ft.Implements(includedMarkerType)
		optional := omitempty || isSometimes || isIncluded

		schema, err := r.refFor(ft)
		if err != nil {
			return fmt.Errorf("api: field %s.%s: %w", t.Name(), f.Name, err)
		}

		if desc := f.Tag.Get("description"); desc != "" {
			schema = withSchemaAnnotation(schema, "description", desc)
		}
		if ex := f.Tag.Get("example"); ex != "" {
			schema = withSchemaAnnotation(schema, "example", parseExampleTag(ft, ex))
		}
		if f.Tag.Get("deprecated") == "true" {
			schema = withSchemaAnnotation(schema, "deprecated", true)
		}

		props[name] = schema
		fieldTypes[name] = unwrapFieldType(ft)
		sometimesFlags[name] = isSometimes
		if !optional && !slices.Contains(*required, name) {
			*required = append(*required, name)
		}
	}
	return nil
}

func unwrapFieldType(t reflect.Type) reflect.Type {
	for {
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
			continue
		}
		if dot.Sometimes(t) {
			t = t.Field(0).Type
			continue
		}
		if t.Implements(includedMarkerType) {
			t = reflect.New(t).Elem().Interface().(includedTyper).apiIncludedElemType()
			continue
		}
		return t
	}
}

func withSchemaAnnotation(schema map[string]any, key string, val any) map[string]any {
	out := cloneDeepMap(schema)
	out[key] = val
	return out
}

func parseExampleTag(ft reflect.Type, raw string) any {
	u := unwrapFieldType(ft)
	switch u.Kind() {
	case reflect.Bool:
		if b, err := strconv.ParseBool(raw); err == nil {
			return b
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return n
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if n, err := strconv.ParseUint(raw, 10, 64); err == nil {
			return n
		}
	case reflect.Float32, reflect.Float64:
		if f, err := strconv.ParseFloat(raw, 64); err == nil {
			return f
		}
	}
	return raw
}

func applyValidationRulesToObject(
	t reflect.Type,
	props map[string]any,
	required *[]string,
	fieldTypes map[string]reflect.Type,
	sometimesFlags map[string]bool,
) {
	if apispec.InspectRules == nil || apispec.InspectRule == nil {
		return
	}
	ptrType := reflect.PointerTo(t)
	if !ptrType.Implements(staticRulesType) {
		return
	}
	rs := reflect.New(t).Interface().(interface{ Rules() validation.Rules }).Rules()
	specs := apispec.InspectRules(rs)

	// When a struct defines static Rules(), Rules() is authoritative for which
	// fields are required (excluding Sometimes fields, which skip rules when
	// omitted). Response structs without Rules() keep all non-optional fields
	// required because Go always serializes them.
	*required = nil
	if len(specs) == 0 {
		return
	}

	for _, spec := range specs {
		fieldName, isItem := strings.CutSuffix(spec.Pattern, ".*")
		if strings.Contains(fieldName, ".") {
			continue
		}
		propRaw, exists := props[fieldName]
		if !exists {
			continue
		}
		prop, ok := propRaw.(map[string]any)
		if !ok {
			continue
		}
		ft := fieldTypes[fieldName]

		target := prop
		targetType := ft
		if isItem {
			items, ok := prop["items"].(map[string]any)
			if !ok {
				continue
			}
			target = items
			if ft != nil && (ft.Kind() == reflect.Slice || ft.Kind() == reflect.Array) {
				targetType = unwrapFieldType(ft.Elem())
			}
		}

		for _, ruleVal := range spec.Rules {
			c, ok := apispec.InspectRule(ruleVal)
			if !ok {
				continue
			}
			if c.Kind == "required" || c.Kind == "accepted" || c.Kind == "declined" {
				target = stripNullableSchema(target)
				if isItem {
					prop["items"] = target
				} else {
					props[fieldName] = target
					if !sometimesFlags[fieldName] && !slices.Contains(*required, fieldName) {
						*required = append(*required, fieldName)
					}
				}
				continue
			}
			applyRuleConstraint(target, targetType, c)
		}
	}
}

func applyRuleConstraint(node map[string]any, ft reflect.Type, c apispec.RuleConstraint) {
	if _, isRef := node["$ref"]; isRef {
		return
	}

	kind := reflect.Invalid
	if ft != nil {
		kind = ft.Kind()
	}

	if c.HasMin {
		switch kind {
		case reflect.String:
			if c.HasMinInt && c.MinInt >= 0 {
				node["minLength"] = c.MinInt
			}
		case reflect.Slice, reflect.Array:
			if c.HasMinInt && c.MinInt >= 0 {
				node["minItems"] = c.MinInt
			}
		case reflect.Map:
			if c.HasMinInt && c.MinInt >= 0 {
				node["minProperties"] = c.MinInt
			}
		default:
			if c.HasMinInt {
				node["minimum"] = c.MinInt
			} else {
				node["minimum"] = c.Min
			}
		}
	}
	if c.HasMax {
		switch kind {
		case reflect.String:
			if c.HasMaxInt && c.MaxInt >= 0 {
				node["maxLength"] = c.MaxInt
			}
		case reflect.Slice, reflect.Array:
			if c.HasMaxInt && c.MaxInt >= 0 {
				node["maxItems"] = c.MaxInt
			}
		case reflect.Map:
			if c.HasMaxInt && c.MaxInt >= 0 {
				node["maxProperties"] = c.MaxInt
			}
		default:
			if c.HasMaxInt {
				node["maximum"] = c.MaxInt
			} else {
				node["maximum"] = c.Max
			}
		}
	}

	switch c.Kind {
	case "email":
		node["format"] = "email"
	case "url":
		node["format"] = "uri"
	case "uuid":
		node["format"] = "uuid"
	case "ulid":
		if c.Pattern != "" {
			node["pattern"] = c.Pattern
		}
	case "ipv4":
		node["format"] = "ipv4"
	case "ipv6":
		node["format"] = "ipv6"
	case "date":
		node["format"] = "date"
	case "date_time":
		node["format"] = "date-time"
	case "regex", "hex_color":
		if c.Pattern != "" {
			node["pattern"] = c.Pattern
		}
	case "distinct":
		node["uniqueItems"] = true
	case "multiple_of":
		if c.HasStep {
			node["multipleOf"] = c.Step
		}
	case "in":
		if len(c.Enum) > 0 {
			node["enum"] = slices.Clone(c.Enum)
		}
	}
}

func stripNullableSchema(node map[string]any) map[string]any {
	out := cloneDeepMap(node)
	if branches, ok := out["anyOf"].([]any); ok {
		var kept []any
		for _, branch := range branches {
			if m, isMap := branch.(map[string]any); isMap && len(m) == 1 && m["type"] == "null" {
				continue
			}
			kept = append(kept, branch)
		}
		if len(kept) == 1 {
			if single, isMap := kept[0].(map[string]any); isMap {
				merged := cloneDeepMap(single)
				for k, v := range out {
					if k != "anyOf" {
						merged[k] = v
					}
				}
				out = merged
			}
		} else if len(kept) > 1 {
			out["anyOf"] = kept
		}
	}
	if typ, ok := out["type"].([]any); ok {
		var kept []any
		for _, t := range typ {
			if t != "null" {
				kept = append(kept, t)
			}
		}
		switch len(kept) {
		case 1:
			out["type"] = kept[0]
		default:
			if len(kept) > 1 {
				out["type"] = kept
			}
		}
	}
	if vals, ok := out["enum"].([]any); ok {
		var kept []any
		for _, v := range vals {
			if v != nil {
				kept = append(kept, v)
			}
		}
		out["enum"] = kept
	}
	return out
}

func makeNullableSchema(node map[string]any) map[string]any {
	out := cloneDeepMap(node)
	if _, hasRef := out["$ref"]; hasRef {
		return map[string]any{
			"anyOf": []any{
				out,
				map[string]any{"type": "null"},
			},
		}
	}
	switch typ := out["type"].(type) {
	case string:
		out["type"] = []any{typ, "null"}
	case []any:
		if !slices.Contains(typ, any("null")) {
			out["type"] = append(slices.Clone(typ), "null")
		}
	}
	if vals, ok := out["enum"].([]any); ok && !slices.Contains(vals, nil) {
		out["enum"] = append(slices.Clone(vals), nil)
	}
	return out
}

type paginatorKind uint8

const (
	paginatorNone paginatorKind = iota
	paginatorFull
	paginatorSimple
	paginatorCursor
)

func paginatorInfo(t reflect.Type) (paginatorKind, reflect.Type, bool) {
	if t.Kind() != reflect.Struct || t.PkgPath() != "go.laravel.com/pagination" {
		return paginatorNone, nil, false
	}
	var kind paginatorKind
	switch {
	case strings.HasPrefix(t.Name(), "Paginator["):
		kind = paginatorFull
	case strings.HasPrefix(t.Name(), "SimplePaginator["):
		kind = paginatorSimple
	case strings.HasPrefix(t.Name(), "CursorPaginator["):
		kind = paginatorCursor
	default:
		return paginatorNone, nil, false
	}

	m, ok := reflect.PointerTo(t).MethodByName("Items")
	if !ok || m.Type.NumOut() != 1 || m.Type.Out(0).Kind() != reflect.Slice {
		return paginatorNone, nil, false
	}
	return kind, m.Type.Out(0).Elem(), true
}

func (r *schemaRegistry) paginatorSchema(t reflect.Type, kind paginatorKind, itemType reflect.Type) (map[string]any, error) {
	if name, ok := r.names[t]; ok {
		return map[string]any{"$ref": "#/components/schemas/" + name}, nil
	}

	itemSchema, err := r.refFor(itemType)
	if err != nil {
		return nil, err
	}

	elem := itemType
	for elem.Kind() == reflect.Pointer {
		elem = elem.Elem()
	}
	var itemName string
	if elem.Kind() == reflect.Struct && elem.Name() != "" {
		itemName = r.componentName(elem)
	} else {
		itemName = sanitizeComponentName(elem.Name())
	}
	if itemName == "" {
		itemName = "Item"
	}

	var prefix string
	switch kind {
	case paginatorFull:
		prefix = "Paginator"
	case paginatorSimple:
		prefix = "SimplePaginator"
	case paginatorCursor:
		prefix = "CursorPaginator"
	}
	base := prefix + "_" + itemName
	name := base
	for n := 2; ; n++ {
		if prev, taken := r.used[name]; !taken || prev == t {
			break
		}
		name = fmt.Sprintf("%s_%d", base, n)
	}
	r.names[t] = name
	r.used[name] = t

	if _, exists := r.schemas[name]; !exists {
		nullableInt := map[string]any{"type": []any{"integer", "null"}}
		nullableStr := map[string]any{"type": []any{"string", "null"}}
		dataArr := map[string]any{"type": "array", "items": itemSchema}

		switch kind {
		case paginatorFull:
			r.ensurePaginationLinkSchema()
			r.schemas[name] = map[string]any{
				"type": "object",
				"properties": map[string]any{
					"current_page":   map[string]any{"type": "integer"},
					"data":           dataArr,
					"first_page_url": map[string]any{"type": "string"},
					"from":           nullableInt,
					"last_page":      map[string]any{"type": "integer"},
					"last_page_url":  map[string]any{"type": "string"},
					"links":          map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/PaginationLink"}},
					"next_page_url":  nullableStr,
					"path":           map[string]any{"type": "string"},
					"per_page":       map[string]any{"type": "integer"},
					"prev_page_url":  nullableStr,
					"to":             nullableInt,
					"total":          map[string]any{"type": "integer"},
				},
				"required": []string{
					"current_page", "data", "first_page_url", "from", "last_page",
					"last_page_url", "links", "next_page_url", "path", "per_page",
					"prev_page_url", "to", "total",
				},
			}
		case paginatorSimple:
			r.schemas[name] = map[string]any{
				"type": "object",
				"properties": map[string]any{
					"current_page":     map[string]any{"type": "integer"},
					"current_page_url": map[string]any{"type": "string"},
					"data":             dataArr,
					"first_page_url":   map[string]any{"type": "string"},
					"from":             nullableInt,
					"next_page_url":    nullableStr,
					"path":             map[string]any{"type": "string"},
					"per_page":         map[string]any{"type": "integer"},
					"prev_page_url":    nullableStr,
					"to":               nullableInt,
				},
				"required": []string{
					"current_page", "current_page_url", "data", "first_page_url",
					"from", "next_page_url", "path", "per_page", "prev_page_url", "to",
				},
			}
		case paginatorCursor:
			r.schemas[name] = map[string]any{
				"type": "object",
				"properties": map[string]any{
					"data":          dataArr,
					"path":          map[string]any{"type": "string"},
					"per_page":      map[string]any{"type": "integer"},
					"next_cursor":   nullableStr,
					"next_page_url": nullableStr,
					"prev_cursor":   nullableStr,
					"prev_page_url": nullableStr,
				},
				"required": []string{
					"data", "path", "per_page", "next_cursor", "next_page_url", "prev_cursor", "prev_page_url",
				},
			}
		}
	}

	return map[string]any{"$ref": "#/components/schemas/" + name}, nil
}

func (r *schemaRegistry) ensurePaginationLinkSchema() {
	if _, exists := r.schemas["PaginationLink"]; exists {
		return
	}
	r.schemas["PaginationLink"] = map[string]any{
		"type": "object",
		"properties": map[string]any{
			"url":    map[string]any{"type": []any{"string", "null"}},
			"label":  map[string]any{"type": "string"},
			"page":   map[string]any{"type": []any{"integer", "null"}},
			"active": map[string]any{"type": "boolean"},
		},
		"required": []string{"url", "label", "active"},
	}
}

func (r *schemaRegistry) ensureErrorSchema() map[string]any {
	if _, exists := r.schemas["ErrorResponse"]; !exists {
		r.schemas["ErrorResponse"] = map[string]any{
			"type": "object",
			"properties": map[string]any{
				"message": map[string]any{"type": "string"},
			},
			"required": []string{"message"},
		}
	}
	return map[string]any{"$ref": "#/components/schemas/ErrorResponse"}
}

func (r *schemaRegistry) ensureValidationErrorSchema() map[string]any {
	if _, exists := r.schemas["ValidationErrorResponse"]; !exists {
		r.schemas["ValidationErrorResponse"] = map[string]any{
			"type": "object",
			"properties": map[string]any{
				"message": map[string]any{"type": "string"},
				"errors": map[string]any{
					"type": "object",
					"additionalProperties": map[string]any{
						"type":  "array",
						"items": map[string]any{"type": "string"},
					},
				},
			},
			"required": []string{"message", "errors"},
		}
	}
	return map[string]any{"$ref": "#/components/schemas/ValidationErrorResponse"}
}

// validateExample verifies that example matches the endpoint's input type and
// satisfies the generated JSON Schema (which includes static validation.Rules).
func (r *schemaRegistry) validateExample(opID, exampleName string, value any, inputType reflect.Type, schema map[string]any) (any, error) {
	if value == nil {
		return nil, fmt.Errorf("api: endpoint %q example %q is nil", opID, exampleName)
	}
	if inputType != nil {
		vt := reflect.TypeOf(value)
		target := inputType
		for vt.Kind() == reflect.Pointer {
			vt = vt.Elem()
		}
		for target.Kind() == reflect.Pointer {
			target = target.Elem()
		}
		if vt != target && !vt.AssignableTo(target) {
			return nil, fmt.Errorf("api: endpoint %q example %q has type %s, expected %s", opID, exampleName, reflect.TypeOf(value), inputType)
		}
	}

	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("api: endpoint %q example %q cannot be marshaled to JSON: %w", opID, exampleName, err)
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, fmt.Errorf("api: endpoint %q example %q produced invalid JSON: %w", opID, exampleName, err)
	}
	pruneAbsentSometimes(reflect.ValueOf(value), decoded)
	if err := r.validateValueAgainstSchema(decoded, schema, "$"); err != nil {
		return nil, fmt.Errorf("api: endpoint %q example %q failed schema validation: %w", opID, exampleName, err)
	}
	return decoded, nil
}

// pruneAbsentSometimes removes JSON object keys whose corresponding
// validation.Sometimes[T] field has Present == false, so partial-update
// examples do not need omitzero tags on every input field.
func pruneAbsentSometimes(rv reflect.Value, decoded any) {
	if !rv.IsValid() || decoded == nil {
		return
	}
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return
		}
		rv = rv.Elem()
	}

	switch rv.Kind() {
	case reflect.Struct:
		m, ok := decoded.(map[string]any)
		if !ok {
			return
		}
		t := rv.Type()
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			if f.Anonymous {
				ft := f.Type
				for ft.Kind() == reflect.Pointer {
					ft = ft.Elem()
				}
				if ft.Kind() == reflect.Struct && f.Tag.Get("json") == "" && !dot.Sometimes(ft) && !ft.Implements(includedMarkerType) {
					pruneAbsentSometimes(rv.Field(i), m)
					continue
				}
			}
			name, _, skip := parseJSONTag(f)
			if skip {
				continue
			}
			fv := rv.Field(i)
			if dot.Sometimes(f.Type) {
				if !fv.Field(1).Bool() {
					delete(m, name)
					continue
				}
				pruneAbsentSometimes(fv.Field(0), m[name])
				continue
			}
			pruneAbsentSometimes(fv, m[name])
		}
	case reflect.Slice, reflect.Array:
		arr, ok := decoded.([]any)
		if !ok {
			return
		}
		for i := range min(rv.Len(), len(arr)) {
			pruneAbsentSometimes(rv.Index(i), arr[i])
		}
	case reflect.Map:
		m, ok := decoded.(map[string]any)
		if !ok || rv.Type().Key().Kind() != reflect.String {
			return
		}
		iter := rv.MapRange()
		for iter.Next() {
			pruneAbsentSometimes(iter.Value(), m[iter.Key().String()])
		}
	}
}

func (r *schemaRegistry) resolveSchema(node map[string]any) map[string]any {
	if ref, ok := node["$ref"].(string); ok {
		if name, found := strings.CutPrefix(ref, "#/components/schemas/"); found {
			if target, exists := r.schemas[name]; exists {
				return target
			}
		}
	}
	return node
}

func (r *schemaRegistry) validateValueAgainstSchema(val any, node map[string]any, path string) error {
	node = r.resolveSchema(node)
	if branches, ok := node["anyOf"].([]any); ok && len(branches) > 0 {
		for _, branch := range branches {
			if sub, ok := branch.(map[string]any); ok {
				if r.validateValueAgainstSchema(val, sub, path) == nil {
					return nil
				}
			}
		}
		return fmt.Errorf("%s: value does not match any allowed schema branch", path)
	}

	if val == nil {
		if schemaAllowsType(node, "null") {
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
			if jsonEqual(val, allowed) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("%s: value %v is not one of the allowed values %v", path, val, enums)
		}
	}

	switch v := val.(type) {
	case string:
		if !schemaAllowsType(node, "string") {
			return fmt.Errorf("%s: unexpected string", path)
		}
		runes := utf8.RuneCountInString(v)
		if minLen, ok := schemaAsInt(node["minLength"]); ok && runes < minLen {
			return fmt.Errorf("%s: length %d is below minimum %d", path, runes, minLen)
		}
		if maxLen, ok := schemaAsInt(node["maxLength"]); ok && runes > maxLen {
			return fmt.Errorf("%s: length %d exceeds maximum %d", path, runes, maxLen)
		}
		if pat, ok := node["pattern"].(string); ok && pat != "" {
			re, err := regexp.Compile(pat)
			if err == nil && !re.MatchString(v) {
				return fmt.Errorf("%s: %q does not match pattern %q", path, v, pat)
			}
		}
		if format, ok := node["format"].(string); ok {
			if err := validateStringFormat(v, format, path); err != nil {
				return err
			}
		}
	case float64:
		if schemaAllowsType(node, "integer") && !schemaAllowsType(node, "number") && math.Trunc(v) != v {
			return fmt.Errorf("%s: expected integer, got %v", path, v)
		}
		if !schemaAllowsType(node, "number") && !schemaAllowsType(node, "integer") {
			return fmt.Errorf("%s: unexpected number", path)
		}
		if minVal, ok := schemaAsFloat(node["minimum"]); ok && v < minVal {
			return fmt.Errorf("%s: value %v is below minimum %v", path, v, minVal)
		}
		if maxVal, ok := schemaAsFloat(node["maximum"]); ok && v > maxVal {
			return fmt.Errorf("%s: value %v exceeds maximum %v", path, v, maxVal)
		}
	case bool:
		if !schemaAllowsType(node, "boolean") {
			return fmt.Errorf("%s: unexpected boolean", path)
		}
	case []any:
		if !schemaAllowsType(node, "array") {
			return fmt.Errorf("%s: unexpected array", path)
		}
		if minItems, ok := schemaAsInt(node["minItems"]); ok && len(v) < minItems {
			return fmt.Errorf("%s: array length %d is below minimum %d", path, len(v), minItems)
		}
		if maxItems, ok := schemaAsInt(node["maxItems"]); ok && len(v) > maxItems {
			return fmt.Errorf("%s: array length %d exceeds maximum %d", path, len(v), maxItems)
		}
		if itemNode, ok := node["items"].(map[string]any); ok {
			for i, elem := range v {
				if err := r.validateValueAgainstSchema(elem, itemNode, fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
		}
	case map[string]any:
		if !schemaAllowsType(node, "object") {
			return fmt.Errorf("%s: unexpected object", path)
		}
		if reqs, ok := node["required"].([]string); ok {
			for _, req := range reqs {
				fieldVal, present := v[req]
				if !present {
					return fmt.Errorf("%s.%s: missing required field", path, req)
				}
				if s, isStr := fieldVal.(string); isStr && strings.TrimSpace(s) == "" {
					return fmt.Errorf("%s.%s: required string field is empty", path, req)
				}
			}
		}
		props, _ := node["properties"].(map[string]any)
		for k, fv := range v {
			if propNode, ok := props[k].(map[string]any); ok {
				if err := r.validateValueAgainstSchema(fv, propNode, path+"."+k); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func validateStringFormat(v, format, path string) error {
	if v == "" {
		return nil
	}
	switch format {
	case "email":
		at := strings.IndexByte(v, '@')
		if at <= 0 || at == len(v)-1 || !strings.Contains(v[at+1:], ".") {
			return fmt.Errorf("%s: %q is not a valid email address", path, v)
		}
	case "uri":
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("%s: %q is not a valid URL", path, v)
		}
	case "uuid":
		if _, err := uuid.Parse(v); err != nil {
			return fmt.Errorf("%s: %q is not a valid UUID", path, v)
		}
	case "ipv4":
		addr, err := netip.ParseAddr(v)
		if err != nil || !addr.Is4() {
			return fmt.Errorf("%s: %q is not a valid IPv4 address", path, v)
		}
	case "ipv6":
		addr, err := netip.ParseAddr(v)
		if err != nil || !addr.Is6() {
			return fmt.Errorf("%s: %q is not a valid IPv6 address", path, v)
		}
	case "date":
		if _, err := date.Parse(v); err != nil {
			return fmt.Errorf("%s: %q is not a valid YYYY-MM-DD date", path, v)
		}
	case "date-time":
		if _, err := time.Parse(time.RFC3339, v); err != nil {
			return fmt.Errorf("%s: %q is not a valid RFC 3339 timestamp", path, v)
		}
	}
	return nil
}

func jsonEqual(a, b any) bool {
	if fa, ok := schemaAsFloat(a); ok {
		if fb, ok := schemaAsFloat(b); ok {
			return fa == fb
		}
	}
	ra, rb := reflect.ValueOf(a), reflect.ValueOf(b)
	if ra.IsValid() && rb.IsValid() && ra.Kind() == reflect.String && rb.Kind() == reflect.String {
		return ra.String() == rb.String()
	}
	return reflect.DeepEqual(a, b)
}

func schemaAllowsType(node map[string]any, want string) bool {
	typ, ok := node["type"]
	if !ok {
		return true
	}
	switch t := typ.(type) {
	case string:
		return t == want
	case []any:
		return slices.Contains(t, any(want))
	case []string:
		return slices.Contains(t, want)
	}
	return true
}

func schemaAsInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	}
	return 0, false
}

func schemaAsFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func cloneDeepMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		switch nested := v.(type) {
		case map[string]any:
			out[k] = cloneDeepMap(nested)
		case []any:
			cp := make([]any, len(nested))
			for i, item := range nested {
				if m, ok := item.(map[string]any); ok {
					cp[i] = cloneDeepMap(m)
				} else {
					cp[i] = item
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
