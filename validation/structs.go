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
	// base holds the exact concrete path segments to the struct instance whose
	// Rules method produced these rules (for example, ["items", "2"] or
	// ["tracks", "a.b"]).
	base []string
	// optional holds the depths of pointer, slice, or map segments on the way
	// to base when DefaultsFromTarget is active, so omitted default-bearing
	// nested structs skip implicit presence rules while still running
	// non-implicit rules against their defaults.
	optional []int
	// pattern is the dot-separated rule key relative to base, such as "street"
	// or "tags.*".
	pattern string
	rules   []Rule
}

type scopedText struct {
	base    []string
	pattern string
	text    string
}

var rulesType = reflect.TypeFor[interface{ Rules() Rules }]()

// gatherValue walks a bound struct value and gathers Rules from every embedded
// and nested struct instance (including non-nil pointers, present Sometimes
// values, slice/array elements, and map values) so Rules methods can inspect
// bound values with rule.When. When DefaultsFromTarget is active, pointer,
// slice, and map ancestors are recorded in optional so omitted default-bearing
// nested structs skip implicit presence rules while still running non-implicit
// rules against their defaults.
func (r *run) gatherValue(v reflect.Value, base []string, optional []int, seen map[uintptr]bool) error {
	depth := len(base)
	crossedPtr := false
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
			crossedPtr = true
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
	if crossedPtr && depth > 0 && r.defaultsFromTarget {
		optional = append(slices.Clip(optional), depth)
	}

	if len(base) > 0 {
		if _, invalid := r.invalidInputs[pointerOf(base)]; invalid {
			return nil
		}
	}

	switch v.Kind() {
	case reflect.Slice:
		elemOpt := optional
		if depth > 0 && r.defaultsFromTarget && !slices.Contains(elemOpt, depth) {
			elemOpt = append(slices.Clip(elemOpt), depth)
		}
		var keys []string
		if r.hasData {
			node, _ := lookupSegments(r.data, base)
			keys = keysOf(node)
		}
		for i := range v.Len() {
			key := strconv.Itoa(i)
			if len(keys) == v.Len() {
				key = keys[i]
			}
			if err := r.gatherValue(v.Index(i), append(slices.Clip(base), key), elemOpt, seen); err != nil {
				return err
			}
		}
	case reflect.Array:
		elemOpt := optional
		if depth > 0 && r.defaultsFromTarget && !slices.Contains(elemOpt, depth) {
			elemOpt = append(slices.Clip(elemOpt), depth)
		}
		var keys []string
		if r.hasData {
			node, _ := lookupSegments(r.data, base)
			keys = arrayKeys(keysOf(node), v.Len())
		} else {
			keys = arrayKeys(nil, v.Len())
		}
		for i := range v.Len() {
			if err := r.gatherValue(v.Index(i), append(slices.Clip(base), keys[i]), elemOpt, seen); err != nil {
				return err
			}
		}
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String || v.IsNil() {
			return nil
		}
		elemOpt := optional
		if depth > 0 && r.defaultsFromTarget && !slices.Contains(elemOpt, depth) {
			elemOpt = append(slices.Clip(elemOpt), depth)
		}
		keys := make([]string, 0, v.Len())
		for _, k := range v.MapKeys() {
			keys = append(keys, k.String())
		}
		slices.Sort(keys)
		for _, key := range keys {
			mv := v.MapIndex(reflect.ValueOf(key).Convert(v.Type().Key()))
			if err := r.gatherValue(mv, append(slices.Clip(base), key), elemOpt, seen); err != nil {
				return err
			}
		}
	case reflect.Struct:
		t := v.Type()
		if len(base) > 0 && !isPlainStruct(t) {
			return nil
		}
		if len(base) > 0 && definesOwnMethod(t, "Rules") {
			rs, ok, err := r.rulesOf(structPointer(v), t)
			if err != nil {
				return err
			}
			if ok {
				r.addRules(base, optional, rs, nil)
			}
		}
		if err := r.gatherEmbeddedValue(v, base, optional, nil, seen); err != nil {
			return err
		}
		for _, field := range dot.Fields(t) {
			fv, err := v.FieldByIndexErr(field.Index)
			if err != nil {
				fieldOpt := optional
				if len(base) > 0 && !slices.Contains(fieldOpt, len(base)) {
					fieldOpt = append(slices.Clip(fieldOpt), len(base))
				}
				if err := r.gatherValue(reflect.New(field.Type).Elem(), append(slices.Clip(base), field.Name), fieldOpt, seen); err != nil {
					return err
				}
				continue
			}
			if err := r.gatherValue(fv, append(slices.Clip(base), field.Name), optional, seen); err != nil {
				return err
			}
		}
	}

	return nil
}

// gatherEmbeddedValue walks anonymous embedded structs and interfaces of v at
// base, running each embedded struct's own Rules method on its non-shadowed
// fields and each embedded interface's Rules method when non-nil.
func (r *run) gatherEmbeddedValue(v reflect.Value, base []string, optional []int, allowed map[string]bool, seen map[uintptr]bool) error {
	t := v.Type()
	embeds := directEmbeds(t)
	ifaces := directRuleInterfaces(t)
	if len(embeds) == 0 && len(ifaces) == 0 {
		return nil
	}

	for _, ef := range ifaces {
		ev := v.Field(ef.Index[0])
		if ev.IsNil() {
			panic(fmt.Sprintf("validation: embedded interface %s on %s defines Rules, which cannot run on a nil interface; initialize it before ValidateInto or define Rules on %s", ef.Type, t, t))
		}
		rs, ok, err := r.rulesOfInterface(ev.Interface(), ef.Type)
		if err != nil {
			return err
		}
		if ok {
			r.addRules(base, optional, rs, nil)
		}
	}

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
				embedOpt := optional
				if len(base) > 0 && !slices.Contains(embedOpt, len(base)) {
					embedOpt = append(slices.Clip(embedOpt), len(base))
				}
				embedAllowed := ownedFieldNames(named, ef.Index[0], allowed)
				if err := r.gatherNilEmbeddedStruct(t, embedType.Elem(), base, embedOpt, embedAllowed, map[reflect.Type]bool{t: true}); err != nil {
					return err
				}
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
				r.addRules(base, optional, rs, embedAllowed)
			}
		}
		if err == nil {
			err = r.gatherEmbeddedValue(ev, base, optional, embedAllowed, seen)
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

// gatherNilEmbeddedStruct handles a nil embedded pointer struct on a bound
// Target: panicking when it transitively embeds a Rules interface, and
// otherwise gathering its concrete Rules (and its own embedded structs' Rules)
// so neither root nor present nested structs silently skip embedded validation
// rules.
func (r *run) gatherNilEmbeddedStruct(parent, embedType reflect.Type, base []string, optional []int, allowed map[string]bool, embedSeen map[reflect.Type]bool) error {
	if iface, owner, ok := firstRuleInterface(embedType, map[reflect.Type]bool{}); ok {
		panic(fmt.Sprintf("validation: embedded pointer struct *%s on %s embeds interface %s on %s defining Rules, which cannot run on a nil pointer; embed by value or initialize it before ValidateInto", embedType, parent, iface.Type, owner))
	}
	if embedSeen[embedType] {
		return nil
	}
	embedSeen[embedType] = true
	defer delete(embedSeen, embedType)

	if definesOwnMethod(embedType, "Rules") {
		rs, ok, err := r.rulesOf(reflect.New(embedType).Interface(), embedType)
		if err != nil {
			return err
		}
		if ok {
			r.addRules(base, optional, rs, allowed)
		}
	}

	named := dot.Fields(embedType)
	for _, ef := range directEmbeds(embedType) {
		nestedType := ef.Type
		nestedOpt := optional
		if nestedType.Kind() == reflect.Pointer {
			nestedType = nestedType.Elem()
			if len(base) > 0 && !slices.Contains(nestedOpt, len(base)) {
				nestedOpt = append(slices.Clip(nestedOpt), len(base))
			}
		}
		nestedAllowed := ownedFieldNames(named, ef.Index[0], allowed)
		if err := r.gatherNilEmbeddedStruct(embedType, nestedType, base, nestedOpt, nestedAllowed, embedSeen); err != nil {
			return err
		}
	}

	return nil
}

func firstRuleInterface(t reflect.Type, seen map[reflect.Type]bool) (reflect.StructField, reflect.Type, bool) {
	if seen[t] {
		return reflect.StructField{}, nil, false
	}
	seen[t] = true
	if ifaces := directRuleInterfaces(t); len(ifaces) > 0 {
		return ifaces[0], t, true
	}
	for _, ef := range directEmbeds(t) {
		et := ef.Type
		if et.Kind() == reflect.Pointer {
			et = et.Elem()
		}
		if iface, owner, ok := firstRuleInterface(et, seen); ok {
			return iface, owner, true
		}
	}

	return reflect.StructField{}, nil, false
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

func (r *run) rulesOfInterface(val any, iface reflect.Type) (Rules, bool, error) {
	if iface.Implements(rulesType) {
		return val.(interface{ Rules() Rules }).Rules(), true, nil
	}
	if r.resolver != nil && r.resolver.SupportsRules(iface) {
		rs, err := r.resolver.ResolveRules(val)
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

// directRuleInterfaces returns the exported anonymous embedded interface fields
// of t that declare a Rules method.
func directRuleInterfaces(t reflect.Type) []reflect.StructField {
	var ifaces []reflect.StructField
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous && f.IsExported() && f.Type.Kind() == reflect.Interface {
			if _, ok := f.Type.MethodByName("Rules"); ok {
				ifaces = append(ifaces, f)
			}
		}
	}

	return ifaces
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
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous && f.IsExported() && f.Type.Kind() == reflect.Interface {
			if _, ok := f.Type.MethodByName(name); ok {
				return true
			}
		}
	}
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

func typeHasMethod(t reflect.Type, name string) bool {
	if t.Kind() == reflect.Interface {
		_, ok := t.MethodByName(name)
		return ok
	}
	_, ok := reflect.PointerTo(t).MethodByName(name)

	return ok
}

func structOrEmbedHasMethod(t reflect.Type, name string, seen map[reflect.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	if _, ok := reflect.PointerTo(t).MethodByName(name); ok {
		return true
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.Anonymous {
			continue
		}
		et := f.Type
		if et.Kind() == reflect.Pointer {
			et = et.Elem()
		}
		if et.Kind() == reflect.Interface {
			if _, ok := et.MethodByName(name); ok {
				return true
			}
			continue
		}
		if et.Kind() == reflect.Struct {
			if structOrEmbedHasMethod(et, name, seen) {
				return true
			}
			continue
		}
		if typeHasMethod(et, name) {
			return true
		}
	}

	return false
}

// addRules adds the rules, labels, and invalid messages from rs at base. When
// allowed is non-nil, only entries whose top-level segment appears in allowed
// are added (filtering out fields shadowed by an enclosing struct).
func (r *run) addRules(base []string, optional []int, rs Rules, allowed map[string]bool) {
	for _, key := range slices.Sorted(maps.Keys(rs.fields)) {
		if allowed != nil {
			top, _, _ := strings.Cut(key, ".")
			if !allowed[top] {
				continue
			}
		}
		r.groups = append(r.groups, ruleGroupEntry{
			base:     slices.Clone(base),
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
			pattern: key,
			text:    rs.invalid[key],
		})
	}
}
