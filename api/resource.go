package api

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"go.laravel.com/internal/apispec"
	"go.laravel.com/str"
)

// From projects model m into resource type R, copying matching model columns,
// projecting any loaded included relationships, and calling Compute(m) if *R
// defines it.
func From[R ResourceOf[M], M any](m M) R {
	meta := mustResourceMeta(reflect.TypeFor[R]())
	return projectAs[R](meta, reflect.ValueOf(m), nil, false)
}

// FromSlice projects every model in models into resource type R.
func FromSlice[R ResourceOf[M], M any](models []M) []R {
	meta := mustResourceMeta(reflect.TypeFor[R]())
	out := make([]R, len(models))
	for i := range models {
		out[i] = projectAs[R](meta, reflect.ValueOf(models[i]), nil, false)
	}

	return out
}

type resourceMeta struct {
	resType   reflect.Type
	modelType reflect.Type
	modelInfo apispec.ModelInfo
	fields    []mappedField
	includes  []includeField
	filters   map[string]filterField
	sorts     map[string]sortField
	filterOrd []string
	sortOrd   []string
	hasComp   bool
}

type mappedField struct {
	resIndex  []int
	resType   reflect.Type
	modelIdx  []int
	modelType reflect.Type
}

type includeField struct {
	name       string // JSON/query include name, e.g. "deployments"
	relation   string // model relation name, e.g. "deployments"
	resIndex   []int
	resType    reflect.Type
	relInfo    apispec.RelationInfo
	limit      int // 0 means unbounded
	isIncluded bool
	elemRes    *resourceMeta // non-nil when projecting related model -> nested api.Resource
	elemType   reflect.Type  // target struct type (UserResource or models.User)
}

type filterField struct {
	name   string
	column apispec.ColumnInfo
}

type sortField struct {
	name   string
	column apispec.ColumnInfo
}

const defaultIncludeLimit = 100

var (
	resourceCache      sync.Map // reflect.Type -> *resourceCacheEntry
	resourceMarkerType = reflect.TypeFor[resourceModelTyper]()
	includedMarkerType = reflect.TypeFor[includedTyper]()
)

type resourceCacheEntry struct {
	meta *resourceMeta
	err  error
}

func modelTypeOfResource(t reflect.Type) (reflect.Type, bool) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil, false
	}
	if !t.Implements(resourceMarkerType) {
		return nil, false
	}
	mt := reflect.New(t).Elem().Interface().(resourceModelTyper).apiResourceModelType()
	return mt, mt != nil
}

func mustResourceMeta(t reflect.Type) *resourceMeta {
	meta, err := resourceMetaFor(t)
	if err != nil {
		panic(err.Error())
	}
	return meta
}

func resourceMetaFor(t reflect.Type) (*resourceMeta, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if cached, ok := resourceCache.Load(t); ok {
		entry := cached.(*resourceCacheEntry)
		return entry.meta, entry.err
	}

	meta, err := buildResourceMeta(t, map[reflect.Type]bool{})
	entry := &resourceCacheEntry{meta: meta, err: err}
	actual, _ := resourceCache.LoadOrStore(t, entry)
	entry = actual.(*resourceCacheEntry)
	return entry.meta, entry.err
}

func buildResourceMeta(t reflect.Type, building map[reflect.Type]bool) (*resourceMeta, error) {
	mt, ok := modelTypeOfResource(t)
	if !ok {
		return nil, fmt.Errorf("api: %s does not embed api.Resource[Model]", t)
	}
	if apispec.ModelInfoOf == nil {
		return nil, fmt.Errorf("api: model package metadata hook is not initialized")
	}
	info, ok := apispec.ModelInfoOf(mt)
	if !ok {
		return nil, fmt.Errorf("api: %s embeds api.Resource[%s], but %s is not a model struct with an ID field", t, mt, mt)
	}

	meta := &resourceMeta{
		resType:   t,
		modelType: mt,
		modelInfo: info,
		filters:   map[string]filterField{},
		sorts:     map[string]sortField{},
	}

	// Check optional Compute(M) method on *R. A value receiver on R copies the
	// struct and discards mutations, so reject it explicitly.
	if _, hasVal := t.MethodByName("Compute"); hasVal {
		return nil, fmt.Errorf("api: %s.Compute must use a pointer receiver: func (*%s) Compute(%s)", t.Name(), t.Name(), mt)
	}
	ptrType := reflect.PointerTo(t)
	if m, has := ptrType.MethodByName("Compute"); has {
		if m.Type.NumIn() != 2 || m.Type.NumOut() != 0 || m.Type.In(1) != mt {
			return nil, fmt.Errorf("api: %s.Compute must have signature func (*%s) Compute(%s)", t.Name(), t.Name(), mt)
		}
		meta.hasComp = true
	}

	if building[t] {
		return meta, nil
	}
	building[t] = true
	defer delete(building, t)

	var computedFields []string

	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		if f.Anonymous && f.Type.Implements(resourceMarkerType) {
			continue
		}

		jsonName, _, skip := parseJSONTag(f)
		if skip {
			continue
		}

		opts, err := parseAPITag(t, f)
		if err != nil {
			return nil, err
		}

		if opts.includable {
			if opts.filterable || opts.sortable || opts.computed || opts.manual {
				return nil, fmt.Errorf("api: %s.%s cannot combine includable with filterable, sortable, computed, or manual", t.Name(), f.Name)
			}
			inc, err := buildIncludeField(t, f, jsonName, opts, info, building)
			if err != nil {
				return nil, err
			}
			meta.includes = append(meta.includes, inc)
			continue
		}

		if opts.limit > 0 {
			return nil, fmt.Errorf("api: %s.%s sets limit=%d without includable", t.Name(), f.Name, opts.limit)
		}
		if opts.relation != "" {
			return nil, fmt.Errorf("api: %s.%s sets relation=%q without includable", t.Name(), f.Name, opts.relation)
		}

		if opts.manual {
			if opts.filterable || opts.sortable || opts.computed || opts.column != "" {
				return nil, fmt.Errorf("api: %s.%s is manual, so it cannot combine with filterable, sortable, computed, or column", t.Name(), f.Name)
			}
			continue
		}

		if opts.computed {
			if opts.filterable || opts.sortable {
				return nil, fmt.Errorf("api: %s.%s is computed, so it cannot be tagged filterable or sortable; use ResourceQuery.Filter for custom filters", t.Name(), f.Name)
			}
			computedFields = append(computedFields, f.Name)
			continue
		}

		col, found := matchColumn(info, f, jsonName, opts.column)
		if !found {
			return nil, fmt.Errorf("api: %s.%s does not match any column on %s (tag it api:\"computed\", api:\"manual\", or api:\"column=...\")", t.Name(), f.Name, mt.Name())
		}
		if !compatibleFieldType(col.Type, f.Type) {
			return nil, fmt.Errorf("api: %s.%s has type %s, which cannot project from %s.%s (%s)", t.Name(), f.Name, f.Type, mt.Name(), col.FieldName, col.Type)
		}
		meta.fields = append(meta.fields, mappedField{
			resIndex:  f.Index,
			resType:   f.Type,
			modelIdx:  col.Index,
			modelType: col.Type,
		})

		if opts.filterable {
			meta.filters[jsonName] = filterField{name: jsonName, column: col}
			meta.filterOrd = append(meta.filterOrd, jsonName)
		}
		if opts.sortable {
			meta.sorts[jsonName] = sortField{name: jsonName, column: col}
			meta.sortOrd = append(meta.sortOrd, jsonName)
		}
	}

	if len(computedFields) > 0 && !meta.hasComp {
		return nil, fmt.Errorf("api: %s has computed field(s) %s, so it must define func (*%s) Compute(%s)", t.Name(), strings.Join(computedFields, ", "), t.Name(), mt)
	}

	return meta, nil
}

type apiTagOpts struct {
	filterable bool
	sortable   bool
	includable bool
	computed   bool
	manual     bool
	limit      int
	column     string
	relation   string
}

func parseAPITag(t reflect.Type, f reflect.StructField) (apiTagOpts, error) {
	raw := strings.TrimSpace(f.Tag.Get("api"))
	if raw == "" {
		return apiTagOpts{}, nil
	}

	var opts apiTagOpts
	for part := range strings.SplitSeq(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, val, hasVal := strings.Cut(part, "=")
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)

		switch key {
		case "filterable":
			if hasVal {
				return apiTagOpts{}, fmt.Errorf("api: %s.%s: filterable takes no value", t.Name(), f.Name)
			}
			opts.filterable = true
		case "sortable":
			if hasVal {
				return apiTagOpts{}, fmt.Errorf("api: %s.%s: sortable takes no value", t.Name(), f.Name)
			}
			opts.sortable = true
		case "includable":
			if hasVal {
				return apiTagOpts{}, fmt.Errorf("api: %s.%s: includable takes no value (use relation=... to rename)", t.Name(), f.Name)
			}
			opts.includable = true
		case "computed":
			if hasVal {
				return apiTagOpts{}, fmt.Errorf("api: %s.%s: computed takes no value", t.Name(), f.Name)
			}
			opts.computed = true
		case "manual":
			if hasVal {
				return apiTagOpts{}, fmt.Errorf("api: %s.%s: manual takes no value", t.Name(), f.Name)
			}
			opts.manual = true
		case "limit":
			n, err := strconv.Atoi(val)
			if !hasVal || err != nil || n <= 0 {
				return apiTagOpts{}, fmt.Errorf("api: %s.%s: limit must be a positive integer, got %q", t.Name(), f.Name, val)
			}
			opts.limit = n
		case "column":
			if !hasVal || val == "" {
				return apiTagOpts{}, fmt.Errorf("api: %s.%s: column requires a column name", t.Name(), f.Name)
			}
			opts.column = val
		case "relation":
			if !hasVal || val == "" {
				return apiTagOpts{}, fmt.Errorf("api: %s.%s: relation requires a relationship name", t.Name(), f.Name)
			}
			opts.relation = val
		default:
			return apiTagOpts{}, fmt.Errorf("api: %s.%s has unknown api tag option %q", t.Name(), f.Name, key)
		}
	}

	return opts, nil
}

func buildIncludeField(t reflect.Type, f reflect.StructField, jsonName string, opts apiTagOpts, info apispec.ModelInfo, building map[reflect.Type]bool) (includeField, error) {
	relName := opts.relation
	if relName == "" {
		if _, ok := info.Relation(jsonName); ok {
			relName = jsonName
		} else {
			relName = str.Snake(f.Name)
		}
	}

	rel, ok := info.Relation(relName)
	if !ok {
		names := make([]string, len(info.Relations))
		for i, r := range info.Relations {
			names[i] = r.Name
		}
		if len(names) == 0 {
			return includeField{}, fmt.Errorf("api: %s.%s includes %q, but %s defines no relationships", t.Name(), f.Name, relName, info.Name)
		}
		return includeField{}, fmt.Errorf("api: %s.%s includes %q, but %s's relationships are %s", t.Name(), f.Name, relName, info.Name, strings.Join(names, ", "))
	}
	if rel.MorphTo {
		return includeField{}, fmt.Errorf("api: %s.%s includes polymorphic morph_to relationship %q, which is not supported by api:\"includable\"", t.Name(), f.Name, relName)
	}
	if opts.limit > 0 && !rel.Many {
		return includeField{}, fmt.Errorf("api: %s.%s sets limit=%d on single relationship %q; limit only applies to collection relationships", t.Name(), f.Name, opts.limit, relName)
	}

	limit := opts.limit
	if rel.Many && limit == 0 {
		limit = defaultIncludeLimit
	}

	ft := f.Type
	isIncluded := false
	if ft.Implements(includedMarkerType) {
		isIncluded = true
		ft = reflect.New(ft).Elem().Interface().(includedTyper).apiIncludedElemType()
	}

	var elemType reflect.Type
	if rel.Many {
		if ft.Kind() != reflect.Slice {
			return includeField{}, fmt.Errorf("api: %s.%s includes collection relationship %q, so its field must be a slice, not %s", t.Name(), f.Name, relName, f.Type)
		}
		elemType = ft.Elem()
		if elemType.Kind() == reflect.Pointer {
			elemType = elemType.Elem()
		}
	} else {
		if ft.Kind() != reflect.Pointer || ft.Elem().Kind() != reflect.Struct {
			return includeField{}, fmt.Errorf("api: %s.%s includes single relationship %q, so its field must be a pointer to a struct (or api.Included[*T]), not %s", t.Name(), f.Name, relName, f.Type)
		}
		elemType = ft.Elem()
	}

	inc := includeField{
		name:       jsonName,
		relation:   rel.Name,
		resIndex:   f.Index,
		resType:    f.Type,
		relInfo:    rel,
		limit:      limit,
		isIncluded: isIncluded,
		elemType:   elemType,
	}

	if subModel, isRes := modelTypeOfResource(elemType); isRes {
		if subModel != rel.RelatedType {
			return includeField{}, fmt.Errorf("api: %s.%s uses resource %s (for %s), but relationship %q holds %s", t.Name(), f.Name, elemType.Name(), subModel.Name(), relName, rel.RelatedType.Name())
		}
		subMeta, err := buildResourceMeta(elemType, building)
		if err != nil {
			return includeField{}, err
		}
		inc.elemRes = subMeta
	} else if elemType != rel.RelatedType {
		return includeField{}, fmt.Errorf("api: %s.%s has element type %s, which neither equals %s nor embeds api.Resource[%s]", t.Name(), f.Name, elemType, rel.RelatedType.Name(), rel.RelatedType.Name())
	}

	return inc, nil
}

func matchColumn(info apispec.ModelInfo, f reflect.StructField, jsonName, explicit string) (apispec.ColumnInfo, bool) {
	if explicit != "" {
		return info.Column(explicit)
	}
	if c, ok := info.Column(jsonName); ok {
		return c, true
	}
	if c, ok := info.Column(str.Snake(f.Name)); ok {
		return c, true
	}
	for _, c := range info.Columns {
		if c.FieldName == f.Name {
			return c, true
		}
	}
	return apispec.ColumnInfo{}, false
}

func compatibleFieldType(src, dst reflect.Type) bool {
	if src == dst || src.AssignableTo(dst) {
		return true
	}
	if dst.Kind() == reflect.Pointer && (src == dst.Elem() || src.AssignableTo(dst.Elem())) {
		return true
	}
	if src.Kind() == reflect.Pointer && src.Elem() == dst {
		return true
	}
	return false
}

func (m *resourceMeta) includeByName(name string) (includeField, bool) {
	for _, inc := range m.includes {
		if inc.name == name {
			return inc, true
		}
	}
	return includeField{}, false
}

func (m *resourceMeta) includeNames() []string {
	out := make([]string, len(m.includes))
	for i, inc := range m.includes {
		out[i] = inc.name
	}
	return out
}

type relationTracker interface {
	RelationLoaded(name string) bool
}

func projectAs[R any](meta *resourceMeta, modelVal reflect.Value, allowedIncludes []string, filterIncludes bool) R {
	outPtr := projectModel(meta, modelVal, allowedIncludes, filterIncludes)
	target := reflect.TypeFor[R]()
	if target.Kind() == reflect.Pointer {
		return outPtr.Interface().(R)
	}
	return outPtr.Elem().Interface().(R)
}

func projectModel(meta *resourceMeta, modelVal reflect.Value, allowedIncludes []string, filterIncludes bool) reflect.Value {
	for modelVal.Kind() == reflect.Pointer {
		if modelVal.IsNil() {
			return reflect.New(meta.resType)
		}
		modelVal = modelVal.Elem()
	}

	outPtr := reflect.New(meta.resType)
	out := outPtr.Elem()

	for _, f := range meta.fields {
		src := modelVal.FieldByIndex(f.modelIdx)
		dst := out.FieldByIndex(f.resIndex)
		assignProjectedValue(src, dst)
	}

	var tracker relationTracker
	if modelVal.CanAddr() {
		tracker, _ = modelVal.Addr().Interface().(relationTracker)
	} else {
		cp := reflect.New(modelVal.Type())
		cp.Elem().Set(modelVal)
		tracker, _ = cp.Interface().(relationTracker)
	}

	for _, inc := range meta.includes {
		if filterIncludes && !slices.Contains(allowedIncludes, inc.name) {
			continue
		}
		src := modelVal.FieldByIndex(inc.relInfo.Index)
		loaded := !src.IsNil() || (tracker != nil && tracker.RelationLoaded(inc.relation))
		if !loaded {
			continue
		}

		dst := out.FieldByIndex(inc.resIndex)
		if inc.isIncluded {
			dst.Field(1).SetBool(true) // Loaded = true
			dst = dst.Field(0)         // Value
		}

		if inc.relInfo.Many {
			n := src.Len()
			sliceType := dst.Type()
			resSlice := reflect.MakeSlice(sliceType, n, n)
			elemIsPtr := sliceType.Elem().Kind() == reflect.Pointer
			for i := range n {
				item := projectRelatedItem(inc, src.Index(i), filterIncludes)
				if elemIsPtr {
					ptr := reflect.New(item.Type())
					ptr.Elem().Set(item)
					resSlice.Index(i).Set(ptr)
				} else {
					resSlice.Index(i).Set(item)
				}
			}
			dst.Set(resSlice)
		} else if !src.IsNil() {
			item := projectRelatedItem(inc, src.Elem(), filterIncludes)
			ptr := reflect.New(item.Type())
			ptr.Elem().Set(item)
			dst.Set(ptr)
		}
	}

	if meta.hasComp {
		outPtr.MethodByName("Compute").Call([]reflect.Value{modelVal})
	}

	return outPtr
}

func projectRelatedItem(inc includeField, val reflect.Value, filterIncludes bool) reflect.Value {
	if inc.elemRes != nil {
		return projectModel(inc.elemRes, val, nil, filterIncludes).Elem()
	}
	return val
}

func assignProjectedValue(src, dst reflect.Value) {
	st, dt := src.Type(), dst.Type()
	switch {
	case st == dt || st.AssignableTo(dt):
		dst.Set(src)
	case dt.Kind() == reflect.Pointer && (st == dt.Elem() || st.AssignableTo(dt.Elem())):
		ptr := reflect.New(dt.Elem())
		ptr.Elem().Set(src)
		dst.Set(ptr)
	case st.Kind() == reflect.Pointer && st.Elem() == dt:
		if !src.IsNil() {
			dst.Set(src.Elem())
		}
	}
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
	omitempty = slices.ContainsFunc(parts[1:], func(opt string) bool {
		return opt == "omitempty" || opt == "omitzero"
	})

	return name, omitempty, false
}
