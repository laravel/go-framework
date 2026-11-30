package validation

import (
	"fmt"
	"maps"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/internal/dot"
)

// A ruleGroupEntry holds the rules that one struct instance's Rules method
// gives a relative pattern, such as "street" or "artists.*".
type ruleGroupEntry struct {
	// base holds the path segments to the struct instance whose Rules method
	// produced these rules (for example, ["items", "2"] or ["tracks", "a.b"]).
	// When bound is false (type-only validation without a Target), slice and
	// map segments in base are "*".
	base []string
	// bound reports whether base holds exact concrete segments from a bound
	// struct instance rather than wildcard type segments.
	bound bool
	// optional holds the depths of pointer-to-struct segments on the way to
	// base when bound is false, so rules don't run when the input leaves one
	// out or sends null.
	optional []int
	// pattern is the dot-separated rule key relative to base, such as "street"
	// or "tags.*".
	pattern string
	rules   []Rule
}

type scopedText struct {
	base    []string
	bound   bool
	pattern string
	text    string
}

var rulesType = reflect.TypeFor[interface{ Rules() Rules }]()

// gatherValue walks a bound struct value and gathers Rules from every embedded
// and nested struct instance (including non-nil pointers, present Sometimes
// values, slice/array elements, and map values) so Rules methods can inspect
// bound values with rule.When.
func (r *run) gatherValue(v reflect.Value, base []string, seen map[uintptr]bool) error {
	for {
		if !v.IsValid() {
			return nil
		}
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return nil
			}
			ptr := v.Pointer()
			if seen[ptr] {
				return nil
			}
			seen[ptr] = true
			defer delete(seen, ptr)
			v = v.Elem()
			continue
		}
		if dot.Sometimes(v.Type()) {
			if !v.Field(1).Bool() {
				return nil
			}
			v = v.Field(0)
			continue
		}
		break
	}

	if len(base) > 0 {
		if _, invalid := r.invalidInputs[pointerOf(base)]; invalid {
			return nil
		}
	}

	switch v.Kind() {
	case reflect.Slice:
		node, _ := lookupSegments(r.data, base)
		keys := keysOf(node)
		for i := range v.Len() {
			key := strconv.Itoa(i)
			if len(keys) == v.Len() {
				key = keys[i]
			}
			if err := r.gatherValue(v.Index(i), append(slices.Clip(base), key), seen); err != nil {
				return err
			}
		}
	case reflect.Array:
		node, _ := lookupSegments(r.data, base)
		keys := keysOf(node)
		used := make(map[string]bool, len(keys))
		for _, k := range keys {
			used[k] = true
		}
		nextUnused := 0
		for i := range v.Len() {
			var key string
			if i < len(keys) {
				key = keys[i]
			} else {
				key = strconv.Itoa(i)
				if used[key] {
					for used[strconv.Itoa(nextUnused)] {
						nextUnused++
					}
					key = strconv.Itoa(nextUnused)
					nextUnused++
				}
				used[key] = true
			}
			if err := r.gatherValue(v.Index(i), append(slices.Clip(base), key), seen); err != nil {
				return err
			}
		}
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String || v.IsNil() {
			return nil
		}
		keys := make([]string, 0, v.Len())
		for _, k := range v.MapKeys() {
			keys = append(keys, k.String())
		}
		slices.Sort(keys)
		for _, key := range keys {
			mv := v.MapIndex(reflect.ValueOf(key).Convert(v.Type().Key()))
			if err := r.gatherValue(mv, append(slices.Clip(base), key), seen); err != nil {
				return err
			}
		}
	case reflect.Struct:
		t := v.Type()
		if len(base) > 0 && definesOwnMethod(t, "Rules") {
			rs, ok, err := r.rulesOf(structPointer(v), t)
			if err != nil {
				return err
			}
			if ok {
				r.addRules(base, true, nil, rs, nil)
			}
		}
		if err := r.gatherEmbeddedValue(v, base, nil, seen); err != nil {
			return err
		}
		for _, field := range dot.Fields(t) {
			fv, err := v.FieldByIndexErr(field.Index)
			if err != nil {
				continue
			}
			if err := r.gatherValue(fv, append(slices.Clip(base), field.Name), seen); err != nil {
				return err
			}
		}
	}

	return nil
}

// gatherEmbeddedValue walks anonymous embedded structs of v at base, running
// each embedded struct's own Rules method on its non-shadowed fields.
func (r *run) gatherEmbeddedValue(v reflect.Value, base []string, allowed map[string]bool, seen map[uintptr]bool) error {
	t := v.Type()
	embeds := directEmbeds(t)
	if len(embeds) == 0 {
		return nil
	}

	named := dot.Fields(t)
	for _, ef := range embeds {
		ev := v.Field(ef.Index[0])
		embedType := ef.Type
		var trackedPtr uintptr
		if ev.Kind() == reflect.Pointer {
			if ev.IsNil() {
				continue
			}
			ptr := ev.Pointer()
			if seen[ptr] {
				continue
			}
			seen[ptr] = true
			trackedPtr = ptr
			embedType = embedType.Elem()
			ev = ev.Elem()
		}

		embedAllowed := ownedFieldNames(named, ef.Index[0], allowed)
		var err error
		if definesOwnMethod(embedType, "Rules") {
			var rs Rules
			var ok bool
			rs, ok, err = r.rulesOf(structPointer(ev), embedType)
			if err == nil && ok {
				r.addRules(base, true, nil, rs, embedAllowed)
			}
		}
		if err == nil {
			err = r.gatherEmbeddedValue(ev, base, embedAllowed, seen)
		}
		if trackedPtr != 0 {
			delete(seen, trackedPtr)
		}
		if err != nil {
			return err
		}
	}

	return nil
}

// gatherType walks a reflect.Type when Validate runs without a bound Target.
func (r *run) gatherType(t reflect.Type, base []string, optional []int, seen map[reflect.Type]int) error {
	depth := len(base)
	for {
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
			if depth > 0 && t.Kind() == reflect.Struct {
				optional = append(slices.Clip(optional), depth)
			}
			continue
		}
		if dot.Sometimes(t) {
			t = t.Field(0).Type
			continue
		}
		break
	}

	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		return r.gatherType(t.Elem(), append(slices.Clip(base), "*"), optional, seen)
	case reflect.Map:
		if t.Key().Kind() == reflect.String {
			return r.gatherType(t.Elem(), append(slices.Clip(base), "*"), optional, seen)
		}
	case reflect.Struct:
		if seen[t] > 0 && !r.sendsSegments(base) {
			return nil
		}
		seen[t]++
		defer func() { seen[t]-- }()

		if len(base) > 0 && definesOwnMethod(t, "Rules") {
			rs, ok, err := r.rulesOf(reflect.New(t).Interface(), t)
			if err != nil {
				return err
			}
			if ok {
				r.addRules(base, false, optional, rs, nil)
			}
		}
		if err := r.gatherEmbeddedType(t, base, optional, nil, map[reflect.Type]bool{t: true}); err != nil {
			return err
		}
		for _, field := range dot.Fields(t) {
			fieldOpt := optional
			if len(base) > 0 && crossesPointer(t, field.Index) {
				fieldOpt = append(slices.Clip(fieldOpt), len(base))
			}
			if err := r.gatherType(field.Type, append(slices.Clip(base), field.Name), fieldOpt, seen); err != nil {
				return err
			}
		}
	}

	return nil
}

// gatherEmbeddedType walks anonymous embedded structs of t at base during
// type-only validation, tracking optional depth for pointer embeds.
func (r *run) gatherEmbeddedType(t reflect.Type, base []string, optional []int, allowed map[string]bool, embedSeen map[reflect.Type]bool) error {
	embeds := directEmbeds(t)
	if len(embeds) == 0 {
		return nil
	}

	named := dot.Fields(t)
	for _, ef := range embeds {
		embedType := ef.Type
		embedOpt := optional
		if embedType.Kind() == reflect.Pointer {
			embedType = embedType.Elem()
			if len(base) > 0 {
				embedOpt = append(slices.Clip(embedOpt), len(base))
			}
		}
		if embedSeen[embedType] {
			continue
		}
		embedSeen[embedType] = true

		embedAllowed := ownedFieldNames(named, ef.Index[0], allowed)
		var err error
		if definesOwnMethod(embedType, "Rules") {
			var rs Rules
			var ok bool
			rs, ok, err = r.rulesOf(reflect.New(embedType).Interface(), embedType)
			if err == nil && ok {
				r.addRules(base, len(base) == 0, embedOpt, rs, embedAllowed)
			}
		}
		if err == nil {
			err = r.gatherEmbeddedType(embedType, base, embedOpt, embedAllowed, embedSeen)
		}
		delete(embedSeen, embedType)
		if err != nil {
			return err
		}
	}

	return nil
}

// checkSchema validates every struct reachable from t: rejecting non-direct
// validation.Sometimes fields, JSON field names that contain validation path
// syntax ("." or literal "*"), and any Rules method that Validate cannot invoke.
func (r *run) checkSchema(t reflect.Type, skipOwnRules bool, allowSometimes bool, seen map[reflect.Type]bool) {
	if t == nil {
		return
	}
	if dot.Sometimes(t) {
		if !allowSometimes {
			panic(fmt.Sprintf("validation: %s can only be used as a direct struct field", t))
		}
		r.checkSchema(t.Field(0).Type, false, false, seen)
		return
	}
	if t.Kind() == reflect.Pointer {
		r.checkSchema(t.Elem(), false, false, seen)
		return
	}

	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		r.checkSchema(t.Elem(), false, false, seen)
	case reflect.Map:
		if t.Key().Kind() == reflect.String {
			r.checkSchema(t.Elem(), false, false, seen)
		}
	case reflect.Struct:
		if !skipOwnRules {
			r.checkMethods(t)
		}
		if seen[t] {
			return
		}
		seen[t] = true

		for _, ef := range directEmbeds(t) {
			r.checkSchema(ef.Type, false, false, seen)
		}
		for _, field := range dot.Fields(t) {
			if strings.Contains(field.Name, ".") || field.Name == "*" {
				panic(fmt.Sprintf("validation: JSON name %q in %s.%s contains validation path syntax; use a JSON name without dots or a literal *", field.Name, t, field.Name))
			}
			r.checkSchema(field.Type, false, true, seen)
		}
	}
}

// checkMethods panics when the struct t defines a Rules method that Validate
// cannot call, so a mistyped or request-only Rules signature is never silently
// skipped.
func (r *run) checkMethods(t reflect.Type) {
	ptrType := reflect.PointerTo(t)
	method, ok := ptrType.MethodByName("Rules")
	if !ok {
		return
	}
	if !definesOwnMethod(t, "Rules") {
		// Promoted methods from exported embedded structs are checked on the
		// embedded struct itself.
		if embeddedHasMethod(t, "Rules", map[reflect.Type]bool{}) {
			return
		}
	}
	if ptrType.Implements(rulesType) {
		return
	}
	if r.resolver != nil && r.resolver.SupportsRules(ptrType) {
		return
	}
	if method.Type.NumIn() == 1 && method.Type.NumOut() == 1 {
		out := method.Type.Out(0)
		panic(fmt.Sprintf("validation: the Rules method of %s returns %s, so Laravel would ignore it: declare it as func (*%s) Rules() validation.Rules", t, out, t))
	}

	panic(fmt.Sprintf("validation: the Rules method of %s has signature %s, which cannot be called here: declare it as func (*%s) Rules() validation.Rules or validate through web.Request when using Rules(*web.Request) (validation.Rules, error)", t, method.Type, t))
}

func (r *run) rulesOf(form any, t reflect.Type) (Rules, bool, error) {
	ptrType := reflect.PointerTo(t)
	if ptrType.Implements(rulesType) {
		return form.(interface{ Rules() Rules }).Rules(), true, nil
	}
	if r.resolver != nil && r.resolver.SupportsRules(ptrType) {
		rs, err := r.resolver.ResolveRules(form)
		if err != nil {
			return Rules{}, false, err
		}
		return rs, true, nil
	}

	return Rules{}, false, nil
}

// structPointer returns a pointer to the struct value v, copying it if v is
// not addressable (such as a struct stored by value in a map).
func structPointer(v reflect.Value) any {
	if v.CanAddr() {
		return v.Addr().Interface()
	}
	cp := reflect.New(v.Type())
	cp.Elem().Set(v)

	return cp.Interface()
}

// directEmbeds returns the direct anonymous embedded struct (or pointer to
// struct) fields of t that dot.Fields traverses.
func directEmbeds(t reflect.Type) []reflect.StructField {
	var embeds []reflect.StructField
	for i := range t.NumField() {
		f := t.Field(i)
		if name, ok := dot.Name(f); ok && name == "" {
			embeds = append(embeds, f)
		}
	}

	return embeds
}

// ownedFieldNames returns the JSON field names of t that come from the direct
// embedded field at embedIndex (not hidden by outer or sibling fields),
// intersected with allowed when allowed is non-nil.
func ownedFieldNames(named []dot.Field, embedIndex int, allowed map[string]bool) map[string]bool {
	owned := map[string]bool{}
	for _, field := range named {
		if len(field.Index) > 1 && field.Index[0] == embedIndex {
			if allowed == nil || allowed[field.Name] {
				owned[field.Name] = true
			}
		}
	}

	return owned
}

// crossesPointer reports whether following index from struct type t passes
// through an embedded struct pointer.
func crossesPointer(t reflect.Type, index []int) bool {
	cur := t
	for _, i := range index[:len(index)-1] {
		if cur.Kind() == reflect.Pointer {
			return true
		}
		cur = cur.Field(i).Type
	}

	return cur.Kind() == reflect.Pointer
}

// definesOwnMethod reports whether struct type t declares method name directly
// (on either T or *T) rather than inheriting it through an embedded struct.
func definesOwnMethod(t reflect.Type, name string) bool {
	if m, ok := t.MethodByName(name); ok && !isAutogenerated(m) {
		return true
	}
	if m, ok := reflect.PointerTo(t).MethodByName(name); ok && !isAutogenerated(m) {
		return true
	}

	return false
}

func isAutogenerated(m reflect.Method) bool {
	fn := runtime.FuncForPC(m.Func.Pointer())
	if fn == nil {
		return false
	}
	file, _ := fn.FileLine(m.Func.Pointer())

	return file == "<autogenerated>"
}

func embeddedHasMethod(t reflect.Type, name string, seen map[reflect.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	for _, ef := range directEmbeds(t) {
		et := ef.Type
		if et.Kind() == reflect.Pointer {
			et = et.Elem()
		}
		if _, ok := reflect.PointerTo(et).MethodByName(name); ok {
			return true
		}
		if embeddedHasMethod(et, name, seen) {
			return true
		}
	}

	return false
}

// addRules adds the rules, labels, and invalid messages from rs at base. When
// allowed is non-nil, only entries whose top-level segment appears in allowed
// are added (filtering out fields shadowed by an enclosing struct).
func (r *run) addRules(base []string, bound bool, optional []int, rs Rules, allowed map[string]bool) {
	for _, key := range slices.Sorted(maps.Keys(rs.fields)) {
		if allowed != nil {
			top, _, _ := strings.Cut(key, ".")
			if !allowed[top] {
				continue
			}
		}
		r.groups = append(r.groups, ruleGroupEntry{
			base:     slices.Clone(base),
			bound:    bound,
			optional: slices.Clone(optional),
			pattern:  key,
			rules:    rs.fields[key],
		})
	}
	for _, key := range slices.Sorted(maps.Keys(rs.labels)) {
		if allowed != nil {
			top, _, _ := strings.Cut(key, ".")
			if !allowed[top] {
				continue
			}
		}
		r.labels = append(r.labels, scopedText{
			base:    slices.Clone(base),
			bound:   bound,
			pattern: key,
			text:    rs.labels[key],
		})
	}
	for _, key := range slices.Sorted(maps.Keys(rs.invalid)) {
		if allowed != nil {
			top, _, _ := strings.Cut(key, ".")
			if !allowed[top] {
				continue
			}
		}
		r.invalidMsgs = append(r.invalidMsgs, scopedText{
			base:    slices.Clone(base),
			bound:   bound,
			pattern: key,
			text:    rs.invalid[key],
		})
	}
}

// sendsSegments reports whether the input holds a value other than null at any
// field matching base (where "*" is a wildcard segment).
func (r *run) sendsSegments(base []string) bool {
	return slices.ContainsFunc(expandScoped(r.data, base, false, ""), func(found match) bool { return found.value != nil })
}
