package validation

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"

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

var (
	rulesType   = reflect.TypeFor[interface{ Rules() Rules }]()
	rulesOfType = reflect.TypeFor[Rules]()
)

// gatherValue walks a bound struct value and gathers Rules from every nested
// struct instance (including non-nil pointers, present Sometimes values, slice
// elements, and map values) so nested Rules methods can inspect bound values
// with rule.When.
func (r *run) gatherValue(v reflect.Value, base []string, seen map[uintptr]bool) {
	for {
		if !v.IsValid() {
			return
		}
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return
			}
			ptr := v.Pointer()
			if seen[ptr] {
				return
			}
			seen[ptr] = true
			defer delete(seen, ptr)
			v = v.Elem()
			continue
		}
		if dot.Sometimes(v.Type()) {
			if !v.Field(1).Bool() {
				return
			}
			v = v.Field(0)
			continue
		}
		break
	}

	if len(base) > 0 {
		if _, invalid := r.invalidInputs[pointerOf(base)]; invalid {
			return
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
			r.gatherValue(v.Index(i), append(slices.Clip(base), key), seen)
		}
	case reflect.Array:
		for i := range v.Len() {
			r.gatherValue(v.Index(i), append(slices.Clip(base), strconv.Itoa(i)), seen)
		}
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String || v.IsNil() {
			return
		}
		keys := make([]string, 0, v.Len())
		for _, k := range v.MapKeys() {
			keys = append(keys, k.String())
		}
		slices.Sort(keys)
		for _, key := range keys {
			mv := v.MapIndex(reflect.ValueOf(key).Convert(v.Type().Key()))
			r.gatherValue(mv, append(slices.Clip(base), key), seen)
		}
	case reflect.Struct:
		t := v.Type()
		checkMethods(t)
		if len(base) > 0 && reflect.PointerTo(t).Implements(rulesType) {
			var form any
			if v.CanAddr() {
				form = v.Addr().Interface()
			} else {
				cp := reflect.New(t)
				cp.Elem().Set(v)
				form = cp.Interface()
			}
			r.addRules(base, true, nil, form.(interface{ Rules() Rules }).Rules())
		}
		for _, field := range dot.Fields(t) {
			fv, err := v.FieldByIndexErr(field.Index)
			if err != nil {
				continue
			}
			r.gatherValue(fv, append(slices.Clip(base), field.Name), seen)
		}
	}
}

// gatherType walks a reflect.Type when Validate runs without a bound Target.
func (r *run) gatherType(t reflect.Type, base []string, optional []int, seen map[reflect.Type]int) {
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
		r.gatherType(t.Elem(), append(slices.Clip(base), "*"), optional, seen)
	case reflect.Map:
		if t.Key().Kind() == reflect.String {
			r.gatherType(t.Elem(), append(slices.Clip(base), "*"), optional, seen)
		}
	case reflect.Struct:
		if seen[t] > 0 && !r.sendsSegments(base) {
			return
		}
		seen[t]++
		defer func() { seen[t]-- }()
		checkMethods(t)

		if len(base) > 0 && reflect.PointerTo(t).Implements(rulesType) {
			form := reflect.New(t).Interface()
			r.addRules(base, false, optional, form.(interface{ Rules() Rules }).Rules())
		}
		for _, field := range dot.Fields(t) {
			r.gatherType(field.Type, append(slices.Clip(base), field.Name), optional, seen)
		}
	}
}

// checkMethods panics when the struct t has a Rules method that returns a plain
// map instead of validation.Rules, because Validate would ignore it without a
// word.
func checkMethods(t reflect.Type) {
	method, ok := reflect.PointerTo(t).MethodByName("Rules")
	if !ok || method.Type.NumIn() != 1 || method.Type.NumOut() != 1 {
		return
	}
	if out := method.Type.Out(0); out.Kind() == reflect.Map && out != rulesOfType {
		panic(fmt.Sprintf("validation: the Rules method of %s returns %s, so Laravel would ignore it: declare it as func (*%s) Rules() validation.Rules", t, out, t))
	}
}

// addRules adds the rules, labels, and invalid messages from rs at base.
func (r *run) addRules(base []string, bound bool, optional []int, rs Rules) {
	for _, key := range slices.Sorted(maps.Keys(rs.fields)) {
		r.groups = append(r.groups, ruleGroupEntry{
			base:     slices.Clone(base),
			bound:    bound,
			optional: slices.Clone(optional),
			pattern:  key,
			rules:    rs.fields[key],
		})
	}
	for _, key := range slices.Sorted(maps.Keys(rs.labels)) {
		r.labels = append(r.labels, scopedText{
			base:    slices.Clone(base),
			bound:   bound,
			pattern: key,
			text:    rs.labels[key],
		})
	}
	for _, key := range slices.Sorted(maps.Keys(rs.invalid)) {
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
