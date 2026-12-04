package validation

import (
	"fmt"
	"reflect"
	"strings"

	"go.laravel.com/internal/dot"
)

// FieldRules describes the validation rules, display label, and type-mismatch
// message for a single field, built with [go.laravel.com/validation/rule.Field].
type FieldRules interface {
	// FieldSpec returns the field pointer, rules, optional display label, and
	// optional type-mismatch message for one field.
	FieldSpec() (ptr any, rules []Rule, label, invalid string)
}

type fieldResolver interface {
	ResolveField(resolve func(ptr any) string) Rule
}

type ruleGroup interface {
	UnwrapRules() []Rule
}

type eachRule interface {
	EachSpec() (rules []Rule, label, invalid string)
}

// For builds a [Rules] set for target, a non-nil pointer to a struct, resolving
// each [FieldRules] pointer against target's fields using their json tags (or
// Go field names when untagged):
//
//	func (f *StorePost) Rules() validation.Rules {
//		return validation.For(f,
//			rule.Field(&f.Title, rule.Required, rule.Max(255)),
//			rule.Field(&f.Body, rule.Required),
//		)
//	}
//
// For panics if target is nil or not a pointer to a struct, if any field
// pointer does not refer to an exported field of target (or reaches through a
// pointer field), or if [rule.Each] is applied to a non-collection field.
// For also panics if a referenced field's path uses a JSON name containing a
// dot or the literal name "*". Use JSON names without validation path syntax.
func For[S any](target *S, fields ...FieldRules) Rules {
	return forTarget(target, fields...)
}

func forTarget(target any, fields ...FieldRules) Rules {
	rv := reflect.ValueOf(target)
	if !rv.IsValid() || rv.Kind() != reflect.Pointer || rv.IsNil() {
		panic(fmt.Sprintf("validation: For requires a non-nil pointer to a struct, not %T", target))
	}
	elem := rv.Elem()
	if elem.Kind() != reflect.Struct {
		panic(fmt.Sprintf("validation: For requires a pointer to a struct, not %T", target))
	}

	idx := indexFields(elem)
	rs := Rules{set: true}
	for _, entry := range fields {
		if entry == nil {
			continue
		}
		ptr, list, label, invalid := entry.FieldSpec()
		info := idx.lookup(ptr)
		if label != "" {
			if rs.labels == nil {
				rs.labels = map[string]string{}
			}
			rs.labels[info.path] = label
		}
		if invalid != "" {
			if rs.invalid == nil {
				rs.invalid = map[string]string{}
			}
			rs.invalid[info.path] = invalid
		}
		addFieldRules(&rs, idx, info.path, info.typ, list)
	}

	return rs
}

func addFieldRules(rs *Rules, idx *fieldIndex, path string, fieldType reflect.Type, list []Rule) {
	for _, r := range list {
		if r == nil {
			continue
		}
		if group, ok := r.(ruleGroup); ok {
			addFieldRules(rs, idx, path, fieldType, group.UnwrapRules())
			continue
		}
		if each, ok := r.(eachRule); ok {
			elemType := elementType(idx.root, path, fieldType)
			itemPath := path + ".*"
			itemRules, label, invalid := each.EachSpec()
			if label != "" {
				if rs.labels == nil {
					rs.labels = map[string]string{}
				}
				rs.labels[itemPath] = label
			}
			if invalid != "" {
				if rs.invalid == nil {
					rs.invalid = map[string]string{}
				}
				rs.invalid[itemPath] = invalid
			}
			addFieldRules(rs, idx, itemPath, elemType, itemRules)
			continue
		}
		if resolver, ok := r.(fieldResolver); ok {
			r = resolver.ResolveField(idx.resolvePath)
		}
		if rs.fields == nil {
			rs.fields = map[string][]Rule{}
		}
		rs.fields[path] = append(rs.fields[path], r)
	}
}

func elementType(root reflect.Type, path string, t reflect.Type) reflect.Type {
	if t == nil {
		return nil
	}
	u := unwrap(t)
	switch u.Kind() {
	case reflect.Slice, reflect.Array:
		return u.Elem()
	case reflect.Map:
		if u.Key().Kind() == reflect.String {
			return u.Elem()
		}
	case reflect.Interface:
		return nil
	}

	panic(fmt.Sprintf("validation: rule.Each on %s.%s requires a slice, array, or map field, not %s", root, path, t))
}

type fieldKey struct {
	addr uintptr
	typ  reflect.Type
}

type fieldInfo struct {
	path          string
	typ           reflect.Type
	ambiguousName string
}

type pointerRange struct {
	start uintptr
	end   uintptr
	field string
	elem  reflect.Type
}

type fieldIndex struct {
	root          reflect.Type
	baseStart     uintptr
	baseEnd       uintptr
	byKey         map[fieldKey]fieldInfo
	ambiguous     map[fieldKey]bool
	pointers      []pointerRange
	scalarStructs []pointerRange
}

func indexFields(elem reflect.Value) *fieldIndex {
	t := elem.Type()
	start := elem.UnsafeAddr()
	idx := &fieldIndex{
		root:      t,
		baseStart: start,
		baseEnd:   start + t.Size(),
		byKey:     map[fieldKey]fieldInfo{},
		ambiguous: map[fieldKey]bool{},
	}
	idx.walk(elem, "", "")

	return idx
}

func (idx *fieldIndex) walk(elem reflect.Value, prefix, ambiguousParent string) {
	t := elem.Type()
	for _, f := range dot.Fields(t) {
		fv, err := elem.FieldByIndexErr(f.Index)
		if err != nil {
			continue
		}
		path := join(prefix, f.Name)
		ambiguousName := ambiguousParent
		if strings.Contains(f.Name, ".") || f.Name == "*" {
			ambiguousName = f.Name
		}
		key := fieldKey{addr: fv.UnsafeAddr(), typ: f.Type}
		if _, exists := idx.byKey[key]; exists {
			idx.ambiguous[key] = true
		} else {
			idx.byKey[key] = fieldInfo{path: path, typ: f.Type, ambiguousName: ambiguousName}
		}

		// Track non-nil pointer-to-struct fields so referencing &c.Billing.Country
		// fails with a clear message even when Billing happens to be non-nil.
		if f.Type.Kind() == reflect.Pointer && f.Type.Elem().Kind() == reflect.Struct && !fv.IsNil() {
			pe := fv.Elem()
			ps := pe.UnsafeAddr()
			idx.pointers = append(idx.pointers, pointerRange{
				start: ps,
				end:   ps + pe.Type().Size(),
				field: path,
				elem:  pe.Type(),
			})
		}

		// Recurse into inline plain value structs so value-nested cross-field
		// references like &c.Shipping.Country resolve cleanly. Skip Sometimes[T]
		// and scalar structs (such as time.Time, date.Date, numeric.Decimal, and
		// encoding.TextUnmarshaler types), which bind as scalar text rather than
		// nested JSON objects.
		if isPlainStruct(f.Type) {
			idx.walk(fv, path, ambiguousName)
		} else if f.Type.Kind() == reflect.Struct && !dot.Sometimes(f.Type) {
			fs := fv.UnsafeAddr()
			idx.scalarStructs = append(idx.scalarStructs, pointerRange{
				start: fs,
				end:   fs + f.Type.Size(),
				field: path,
				elem:  f.Type,
			})
		}
	}
}

func (idx *fieldIndex) lookup(ptr any) fieldInfo {
	if ptr == nil {
		panic(fmt.Sprintf("validation: field reference on %s cannot be nil", idx.root))
	}
	rv := reflect.ValueOf(ptr)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		panic(fmt.Sprintf("validation: field reference on %s must be a non-nil pointer to a struct field, not %T", idx.root, ptr))
	}
	addr := rv.Pointer()
	elemType := rv.Type().Elem()
	key := fieldKey{addr: addr, typ: elemType}

	if idx.ambiguous[key] {
		panic(fmt.Sprintf("validation: field pointer of type %T on %s is ambiguous (multiple zero-sized fields share the same address)", ptr, idx.root))
	}
	if info, ok := idx.byKey[key]; ok {
		if info.ambiguousName != "" {
			panic(fmt.Sprintf("validation: JSON name %q in %s.%s contains validation path syntax; use a JSON name without dots or a literal *", info.ambiguousName, idx.root, info.path))
		}
		return info
	}

	for _, pr := range idx.pointers {
		if addr >= pr.start && addr < pr.end {
			panic(fmt.Sprintf("validation: cannot reference a field through pointer field %s.%s; define rules on %s or guard with rule.When", idx.root, pr.field, pr.elem))
		}
	}
	for _, sr := range idx.scalarStructs {
		if addr >= sr.start && addr < sr.end {
			panic(fmt.Sprintf("validation: cannot reference subfield inside scalar field %s.%s (%s); validate %s.%s directly", idx.root, sr.field, sr.elem, idx.root, sr.field))
		}
	}
	if addr >= idx.baseStart && addr < idx.baseEnd {
		panic(fmt.Sprintf("validation: field pointer of type %T on %s refers to an unexported or json:\"-\" field", ptr, idx.root))
	}

	panic(fmt.Sprintf("validation: field pointer of type %T does not point to a field of %s (pass pointers to fields of the struct given to validation.For)", ptr, idx.root))
}

func (idx *fieldIndex) resolvePath(ptr any) string {
	return idx.lookup(ptr).path
}

// matchesScopedPattern reports whether concrete path segments match a rule's
// concrete base followed by its dot-separated pattern (where "*" matches any
// single segment).
func matchesScopedPattern(base []string, pattern string, segments []string) bool {
	var patSegs []string
	if pattern != "" {
		patSegs = strings.Split(pattern, ".")
	}
	if len(base)+len(patSegs) != len(segments) {
		return false
	}
	for i, b := range base {
		if b != segments[i] {
			return false
		}
	}
	for i, p := range patSegs {
		if p != "*" && p != segments[len(base)+i] {
			return false
		}
	}

	return true
}
